// delivery.go — saved request intent and its delivery states. Intent is
// independent of library availability: a saved book or album keeps its
// receipt even while Chaptarr or Lidarr is stalled, so a reader is never told
// their request vanished because the arr went quiet.
//
// Saved dispatch and live library availability are separate projections.
//
// Prefix: dlv…
package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

var (
	dlvMu sync.Mutex

	// dlvCancelled records request ids a requester withdrew this session, so
	// the saved receipt reports `cancelled` instead of reappearing.
	dlvCancelled = map[int64]bool{}
)

func registerDelivery(r chi.Router) {
	r.Get("/requests/delivery-status", dlvStatusHandler)
	r.Post("/requests/{id}/delivery", dlvActionHandler)
	r.Get("/requests/music-saved", dlvSavedMusicHandler)
}

// ─── Views ──────────────────────────────────────────────

// dlvState is the delivery state one saved row is in, derived from the
// request's own status. Nothing here consults the arr: that is the point.
func dlvState(row *reqLogRow) string {
	if dlvCancelled[row.ID] {
		return "cancelled"
	}
	switch row.Status {
	case statusDenied:
		return "cancelled"
	case statusAvailable:
		return "complete"
	case statusPending:
		if row.ParkReason == reqParkReasonAuthorImport {
			return "waiting_library"
		}
		if row.ParkReason == reqParkReasonDelivery || row.AddFailureReason != "" {
			return "attention"
		}
		if row.MediaType == mediaTypeMusic || row.Narration != nil {
			return "approval"
		}
		return "queued"
	case statusDownloading, statusPartial:
		if row.MediaType == mediaTypeMusic {
			return "complete"
		}
		return "working"
	}
	if row.MediaType == mediaTypeMusic || row.Narration != nil {
		return "complete"
	}
	return "queued"
}

// dlvMessage explains the state in the requester's vocabulary — never arr
// jargon, and never silence where an explanation exists.
func dlvMessage(row *reqLogRow, state string) string {
	if state == "cancelled" {
		if row.Status == statusDenied && row.DenyReason != "" && row.DenyReason != "Cancelled" {
			return row.DenyReason
		}
		return "This request was withdrawn."
	}
	switch row.DeliveryCode {
	case "narration_search_accepted":
		return "The library selected this recording and accepted its search."
	case "narration_file_verified":
		return "The library already had a file for this recording when it checked your request."
	case "narration_changed":
		return "The library could not confirm this recording. Check the choices again; no substitute was requested."
	case "access_unavailable":
		return "Access to the selected library changed. Your request is saved."
	case reqAddFailureMetadataUnresolved:
		if row.MediaType == mediaTypeMusic {
			return "Lidarr couldn’t match this album. Retry to check for the same album again."
		}
	}
	switch state {
	case "approval":
		return "Waiting for approval. Your request is saved."
	case "waiting_library":
		return reqBookAuthorImportingMessage
	case "complete":
		return "The library accepted this request."
	case "attention":
		return "This needs an admin to look at it before it can continue."
	case "working":
		return "Downloading now."
	}
	return "Waiting to be picked up."
}

// dlvStateView is one DeliveryState. `can_manage` gates the retry affordance
// and `can_cancel` the withdraw one, so a finished row offers neither.
func dlvStateView(row *reqLogRow) map[string]any {
	state := dlvState(row)
	open := state != "complete" && state != "cancelled"
	out := map[string]any{
		"request_id": row.ID,
		"state":      state,
		"attempts":   1,
		"message":    dlvMessage(row, state),
		"can_manage": state == "retry" || state == "attention",
		"can_cancel": open,
	}
	if row.MediaType == mediaTypeBook {
		out["format"] = reqNormalizeBookFormat(row.BookFormat)
	}
	if state == "waiting_library" {
		out["code"] = reqParkReasonAuthorImport
		if last := reqParkLastAttempt(row.RequestedAt); last != nil {
			out["last_attempt_at"] = *last
		}
	} else if state == "approval" {
		out["attempts"] = 0
	} else if !row.RequestedAt.IsZero() {
		out["last_attempt_at"] = row.RequestedAt.UTC().Format(time.RFC3339)
	}
	if row.AddFailureReason != "" {
		out["code"] = row.AddFailureReason
	}
	if row.DeliveryCode != "" && state != "cancelled" {
		out["code"] = row.DeliveryCode
	} else if state == "complete" && row.MediaType == mediaTypeMusic {
		out["code"] = statusRequested
	}
	return out
}

// dlvResponse is the CreateResponse shape every delivery surface answers in.
func dlvResponse(rows []*reqLogRow, title, instanceID string) map[string]any {
	delivery := []map[string]any{}
	status := statusUnavailable
	var requestID int64
	for _, row := range rows {
		if row.MediaType == mediaTypeBook {
			for _, format := range bookConcreteFormats(reqNormalizeBookFormat(row.BookFormat)) {
				entry := dlvStateView(row)
				entry["format"] = format
				delivery = append(delivery, entry)
			}
		} else {
			delivery = append(delivery, dlvStateView(row))
		}
		if requestID == 0 {
			requestID = row.ID
			status = row.Status
			if row.ParkReason != "" && status == statusPending {
				status = statusRequested
			}
			if title == "" {
				title = row.Title
			}
			if instanceID == "" {
				instanceID = row.InstanceID
			}
		}
		if dlvCancelled[row.ID] {
			status = statusUnavailable
		}
	}
	out := map[string]any{
		"success":  len(rows) > 0,
		"status":   status,
		"title":    title,
		"delivery": delivery,
	}
	if requestID != 0 {
		out["request_id"] = requestID
		if state := delivery[0]["state"]; state != "complete" && state != "cancelled" {
			out["message"] = delivery[0]["message"]
		}
	}
	if instanceID != "" {
		out["instance_id"] = instanceID
	}
	return out
}

func dlvReceipt(row *reqLogRow, includeLive bool) map[string]any {
	dlvMu.Lock()
	out := dlvResponse([]*reqLogRow{row}, "", "")
	dlvMu.Unlock()
	if row.Narration != nil {
		out["has_narration_requests"] = true
		status := row.Status
		if status == statusPending && row.ParkReason != "" {
			status = statusRequested
		}
		inst := instMgmtResolve(row.InstanceID)
		if includeLive && status == statusRequested && inst != nil &&
			row.Narration.Edition.key(inst) == row.Narration.Key && demoNarrationLive(row.Narration.Edition) == statusAvailable {
			status = statusAvailable
		}
		out["status"] = status
		out["book_formats"] = map[string]string{bookFormatAudiobook: status}
	}
	if includeLive && row.MediaType == mediaTypeMusic {
		dlvOverlayMusic(out, row)
	}
	if !includeLive {
		dlvMarkSaved(out)
	}
	if row.ParkReason == reqParkReasonAuthorImport {
		out["book_formats"] = map[string]string{row.BookFormat: statusRequested}
		out["book_format_waits"] = map[string]any{row.BookFormat: reqBookWaitJSON(row.RequestedAt)}
	}
	return out
}

func dlvOverlayMusic(out map[string]any, row *reqLogRow) {
	if row.InstanceID != instLidarr {
		return
	}
	canonical, aliased := lidCanonicalForeignID(row.ForeignID)
	if live := lidarrAlbumLiveStatus(canonical); live != "" {
		out["status"] = live
		if aliased {
			out["canonical_foreign_id"] = canonical
		}
	}
}

func dlvMarkSaved(out map[string]any) {
	out["status_known"] = false
	switch out["status"] {
	case statusAvailable, statusDownloading, statusPartial:
		out["status"] = statusRequested
	}
}

// ─── Reads ──────────────────────────────────────────────

// dlvRowsFor collects one user's saved rows for a title. A copy is taken
// under reqMu so nothing here holds the request lock while rendering.
func dlvRowsFor(userID int, mediaType, foreignID string, tmdbID int, instanceID string) []*reqLogRow {
	reqMu.Lock()
	defer reqMu.Unlock()
	out := []*reqLogRow{}
	for i := len(reqLog) - 1; i >= 0; i-- {
		row, visible := dlvPersonalRow(reqLog[i], userID)
		if !visible || row.MediaType != mediaType {
			continue
		}
		if foreignID != "" && row.ForeignID != foreignID {
			if mediaType != mediaTypeMusic {
				continue
			}
			want, _ := lidCanonicalForeignID(foreignID)
			got, _ := lidCanonicalForeignID(row.ForeignID)
			if want != got {
				continue
			}
		}
		if tmdbID != 0 && row.TmdbID != tmdbID {
			continue
		}
		if instanceID != "" && row.InstanceID != instanceID {
			continue
		}
		out = append(out, &row)
	}
	return out
}

func dlvRowByID(id int64) *reqLogRow {
	reqMu.Lock()
	defer reqMu.Unlock()
	for _, row := range reqLog {
		if row.ID == id {
			copied := *row
			copied.Waiters = map[int]string{}
			for uid, format := range row.Waiters {
				copied.Waiters[uid] = format
			}
			return &copied
		}
	}
	return nil
}

func dlvPersonalRow(row *reqLogRow, userID int) (reqLogRow, bool) {
	copy := *row
	if row.UserID == userID {
		return copy, true
	}
	if format, subscribed := row.Waiters[userID]; subscribed && row.MediaType == mediaTypeBook && row.Narration == nil {
		copy.BookFormat = format
		return copy, true
	}
	return copy, false
}

// A saved-only read never consults the simulated library for file status.
func dlvStatusHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	q := r.URL.Query()
	includeLive := q.Get("include_live") != "false"

	if raw := q.Get("request_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			writeErr(w, http.StatusBadRequest, "invalid request id")
			return
		}
		row := dlvRowByID(id)
		if row == nil {
			writeErr(w, http.StatusForbidden, "request is not available to you")
			return
		}
		if u.Role != roleAdmin {
			view, eligible := dlvPersonalRow(row, u.ID)
			if !eligible || !userAssignedInstance(u, reqRowInstance(row)) ||
				((row.MediaType == mediaTypeMovie || row.MediaType == mediaTypeTV) && !cpAllowsTmdb(u, row.MediaType, row.TmdbID)) {
				writeErr(w, http.StatusForbidden, "request is not available to you")
				return
			}
			row = &view
		}
		canReadLive := includeLive
		if row.MediaType == mediaTypeBook || row.MediaType == mediaTypeMusic {
			canReadLive = includeLive && userAssignedInstance(u, row.InstanceID)
		}
		out := dlvReceipt(row, canReadLive)
		if row.UserID != u.ID && u.Role != roleAdmin {
			for _, receipt := range out["delivery"].([]map[string]any) {
				receipt["can_manage"] = false
				receipt["can_cancel"] = false
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	mediaType := q.Get("media_type")
	switch mediaType {
	case mediaTypeBook, mediaTypeMusic, mediaTypeMovie, mediaTypeTV:
	default:
		writeErr(w, http.StatusBadRequest, "unknown media type")
		return
	}
	instanceID := strings.TrimSpace(q.Get("instance_id"))
	foreignID := strings.TrimSpace(q.Get("foreign_id"))
	if mediaType == mediaTypeBook || mediaType == mediaTypeMusic {
		var inst *DemoInstance
		var status int
		var message string
		if mediaType == mediaTypeBook {
			inst, status, message = bookResolveInstance(u, instanceID)
			if book, found := bookByForeignID(foreignID); found {
				foreignID = book.ForeignID
			}
		} else {
			inst, status, message = musicResolveInstance(u, instanceID)
		}
		if inst == nil {
			writeErr(w, status, message)
			return
		}
		if !userAssignedInstance(u, inst.ID) {
			writeErr(w, http.StatusForbidden, "request library is not available to you")
			return
		}
		instanceID = inst.ID
	}
	tmdbID := 0
	if mediaType == mediaTypeMovie || mediaType == mediaTypeTV {
		tmdbID = queryInt(r, "foreign_id", 0)
		foreignID = ""
	}

	rows := dlvRowsFor(u.ID, mediaType, foreignID, tmdbID, instanceID)
	hasNarrations := false
	if mediaType == mediaTypeBook {
		ordinary := rows[:0]
		for _, row := range rows {
			if row.Narration == nil {
				ordinary = append(ordinary, row)
			} else {
				hasNarrations = true
			}
		}
		rows = ordinary
	}
	dlvMu.Lock()
	defer dlvMu.Unlock()
	out := dlvResponse(rows, "", instanceID)
	if hasNarrations {
		out["has_narration_requests"] = true
		out["success"] = true
	}
	if mediaType == mediaTypeMusic && len(rows) > 0 {
		if canonical, aliased := lidCanonicalForeignID(rows[0].ForeignID); aliased {
			out["canonical_foreign_id"] = canonical
		}
		if includeLive {
			dlvOverlayMusic(out, rows[0])
		}
	}
	if !includeLive {
		dlvMarkSaved(out)
	}
	if provider := q.Get("catalog_provider"); provider != "" {
		out["catalog_ref"] = map[string]any{"provider": provider, "id": q.Get("catalog_id")}
	}
	writeJSON(w, http.StatusOK, out)
}

// dlvSavedMusicHandler lists every album this user saved on one Lidarr,
// newest first. Saved intent, not library truth: a delivered album still
// appears with its receipt.
func dlvSavedMusicHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	inst, errStatus, errMsg := musicResolveInstance(u, strings.TrimSpace(r.URL.Query().Get("instance_id")))
	if errStatus != 0 {
		writeErr(w, errStatus, errMsg)
		return
	}
	if !userAssignedInstance(u, inst.ID) {
		writeErr(w, http.StatusForbidden, "request library is not available to you")
		return
	}
	rows := dlvRowsFor(u.ID, mediaTypeMusic, "", 0, inst.ID)
	dlvMu.Lock()
	defer dlvMu.Unlock()
	out := []map[string]any{}
	for _, row := range rows {
		entry := map[string]any{
			"request_id": row.ID,
			"foreign_id": row.ForeignID,
			"status":     row.Status,
			"delivery":   []map[string]any{dlvStateView(row)},
		}
		if row.ParkReason != "" || row.Status == statusAvailable || row.Status == statusDownloading || row.Status == statusPartial {
			entry["status"] = statusRequested
		}
		if dlvCancelled[row.ID] {
			entry["status"] = statusUnavailable
		}
		if canonical, aliased := lidCanonicalForeignID(row.ForeignID); aliased {
			entry["canonical_foreign_id"] = canonical
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": out})
}

// ─── Actions ────────────────────────────────────────────

// dlvActionHandler performs one delivery action on the caller's own request.
// `cancel` withdraws it; `retry` puts a stuck row back in the queue.
func dlvActionHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	var body struct {
		Action     string `json:"action"`
		BookFormat string `json:"book_format"`
		ForeignID  string `json:"foreign_id"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid delivery action")
		return
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	row := dlvRowByID(id)
	if row == nil || row.UserID != u.ID {
		writeErr(w, http.StatusForbidden, "that request is not yours")
		return
	}
	if row.MediaType == mediaTypeMusic || row.Narration != nil {
		if !userAssignedInstance(u, row.InstanceID) {
			writeErr(w, http.StatusForbidden, "request library is not available to you")
			return
		}
		if row.Status != statusPending ||
			(body.BookFormat != "" && (row.Narration == nil || body.BookFormat != bookFormatAudiobook)) {
			writeErr(w, http.StatusBadRequest, "This request can no longer be changed.")
			return
		}
		switch body.Action {
		case "cancel":
			reqMu.Lock()
			for _, target := range reqLog {
				if target.ID == id {
					target.Status, target.DenyReason = statusDenied, "Cancelled"
					target.ParkReason, target.DeliveryCode = "", ""
					break
				}
			}
			reqMu.Unlock()
		case "retry":
			if row.ParkReason != reqParkReasonDelivery {
				writeErr(w, http.StatusBadRequest, "This request is waiting for an approval decision.")
				return
			}
			if row.Narration != nil {
				demoDispatchNarration(*row)
			} else {
				musicDispatch(*row)
			}
		default:
			writeErr(w, http.StatusBadRequest, "unknown delivery action")
			return
		}
		writeJSON(w, http.StatusOK, dlvReceipt(dlvRowByID(id), true))
		return
	}

	dlvMu.Lock()
	defer dlvMu.Unlock()
	switch body.Action {
	case "cancel":
		dlvCancelled[id] = true
	case "retry":
		delete(dlvCancelled, id)
		dlvClearFailure(id)
		row = dlvRowByID(id)
	default:
		writeErr(w, http.StatusBadRequest, "unknown delivery action")
		return
	}
	writeJSON(w, http.StatusOK, dlvResponse([]*reqLogRow{row}, "", ""))
}

// dlvClearFailure puts a row that needed attention back in the queue.
func dlvClearFailure(id int64) {
	reqMu.Lock()
	defer reqMu.Unlock()
	for _, row := range reqLog {
		if row.ID == id {
			row.AddFailureReason = ""
			row.RequestedAt = time.Now()
			return
		}
	}
}
