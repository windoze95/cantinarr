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
	"time"

	"github.com/go-chi/chi/v5"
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
	switch row.Status {
	case statusDenied:
		return "cancelled"
	case statusAvailable:
		return "complete"
	case statusPending:
		if row.ParkReason == reqParkReasonAuthorImport {
			return "waiting_library"
		}
		if row.RetriedBookFormat != "" && (row.RetriedBookFormat == bookFormatBoth || row.BookFormat == row.RetriedBookFormat) {
			return "approval"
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
func dlvMessage(row *reqLogRow, state string, canRetry bool) string {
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
		return "Access to the selected library changed. The request is saved."
	case reqAddFailureMetadataUnresolved:
		if row.MediaType == mediaTypeMusic {
			if !canRetry {
				return "Lidarr couldn’t match this album."
			}
			return "Lidarr couldn’t match this album. Retry to check for the same album again."
		}
	}
	switch state {
	case "approval":
		return "Waiting for approval."
	case "waiting_library":
		return "The library is importing this author. Delivery resumes automatically when the import finishes."
	case "complete":
		return "The library accepted this request."
	case "attention":
		return "This needs an admin to look at it before it can continue."
	case "working":
		return "Downloading now."
	}
	return "Waiting to be picked up."
}

// These flags also gate Flutter's controls on title and ID reads. Compute
// them alongside the message so read-only viewers get progress, not prompts.
func dlvStateView(row *reqLogRow, u *DemoUser) map[string]any {
	state := dlvState(row)
	canCancel := dlvPending(row) && (row.UserID == u.ID || u.Role == roleAdmin)
	canRetry := canCancel && dlvRetryable(row) && dlvRetryLibrary(row)
	out := map[string]any{
		"request_id": row.ID,
		"state":      state,
		"attempts":   1,
		"message":    dlvMessage(row, state, canRetry),
		"can_manage": canRetry,
		"can_cancel": canCancel,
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
	if row.AddFailureReason != "" && state == "attention" {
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
func dlvResponse(rows []*reqLogRow, title, instanceID string, u *DemoUser) map[string]any {
	delivery := []map[string]any{}
	status := statusUnavailable
	var requestID int64
	for _, row := range rows {
		if row.MediaType == mediaTypeBook {
			for _, format := range bookConcreteFormats(reqNormalizeBookFormat(row.BookFormat)) {
				slice := *row
				slice.BookFormat = format
				entry := dlvStateView(&slice, u)
				delivery = append(delivery, entry)
			}
		} else {
			delivery = append(delivery, dlvStateView(row, u))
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

func dlvReceipt(row *reqLogRow, includeLive bool, u *DemoUser) map[string]any {
	out := dlvResponse([]*reqLogRow{row}, "", "", u)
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
		formats := map[string]string{}
		waits := map[string]any{}
		for _, format := range bookConcreteFormats(row.BookFormat) {
			formats[format] = statusRequested
			waits[format] = reqBookWaitJSON(row.RequestedAt)
		}
		out["book_formats"], out["book_format_waits"] = formats, waits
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
		copy.BookFormat = row.ownerFormat()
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
		out := dlvReceipt(row, canReadLive, u)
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
	out := dlvResponse(rows, "", instanceID, u)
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
	out := []map[string]any{}
	for _, row := range rows {
		entry := map[string]any{
			"request_id": row.ID,
			"foreign_id": row.ForeignID,
			"status":     row.Status,
			"delivery":   []map[string]any{dlvStateView(row, u)},
		}
		if row.ParkReason != "" || row.Status == statusAvailable || row.Status == statusDownloading || row.Status == statusPartial {
			entry["status"] = statusRequested
		}
		if canonical, aliased := lidCanonicalForeignID(row.ForeignID); aliased {
			entry["canonical_foreign_id"] = canonical
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": out})
}

// ─── Actions ────────────────────────────────────────────

func dlvPending(row *reqLogRow) bool {
	if row.Status != statusPending {
		return false
	}
	switch row.MediaType {
	case mediaTypeBook, mediaTypeMusic:
		return row.ForeignID != "" && row.InstanceID != ""
	case mediaTypeMovie, mediaTypeTV:
		return row.TmdbID > 0
	}
	return false
}

func dlvRetryable(row *reqLogRow) bool {
	if dlvState(row) != "attention" {
		return false
	}
	if row.MediaType == mediaTypeMusic || row.Narration != nil {
		// Only a parked delivery has passed approval.
		return row.ParkReason == reqParkReasonDelivery
	}
	// Ordinary book failures requeue for review, never dispatch on retry.
	return row.MediaType == mediaTypeBook && row.AddFailureReason != "" && row.ParkReason == ""
}

// Retry submits work to the pinned library as the original requester.
// An admin can manage that instance without making it a personal default.
func dlvRetryLibrary(row *reqLogRow) bool {
	inst := instMgmtResolve(row.InstanceID)
	if inst == nil || !userAssignedInstance(userByID(row.UserID), inst.ID) {
		return false
	}
	switch row.MediaType {
	case mediaTypeBook:
		return inst.ServiceType == serviceChaptarr && inst.ID == instChaptarr
	case mediaTypeMusic:
		return inst.ServiceType == serviceLidarr && inst.ID == instLidarr
	}
	return false
}

func dlvActionHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	var body struct {
		Action     string `json:"action"`
		BookFormat string `json:"book_format"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body) != nil {
		writeErr(w, http.StatusBadRequest, "invalid delivery action")
		return
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	u := userByID(userFrom(r).ID)
	row := dlvRowByID(id)
	if row == nil || u == nil || (row.UserID != u.ID && u.Role != roleAdmin) {
		writeErr(w, http.StatusForbidden, "request is not available to you")
		return
	}
	if !dlvPending(row) {
		writeErr(w, http.StatusBadRequest, "This request is no longer waiting for delivery.")
		return
	}
	// A personal book receipt may cover fewer formats than the shared job.
	scope := row.BookFormat
	if u.Role != roleAdmin {
		scope = row.ownerFormat()
	}
	if format := body.BookFormat; format != "" && (row.MediaType != mediaTypeBook ||
		(format != bookFormatEbook && format != bookFormatAudiobook) ||
		(reqNormalizeBookFormat(scope) != bookFormatBoth && format != scope)) {
		writeErr(w, http.StatusBadRequest, "Choose a requested book format.")
		return
	}
	switch body.Action {
	case "cancel":
		if body.BookFormat != "" {
			writeErr(w, http.StatusBadRequest, "Cancel applies to the saved request.")
			return
		}
		id = dlvCancel(id, u.Role == roleAdmin)
	case "retry":
		if body.BookFormat != "" {
			scope = body.BookFormat
		}
		if row.MediaType == mediaTypeBook {
			scope = reqNormalizeBookFormat(scope)
		}
		row.BookFormat = scope
		if !dlvRetryable(row) {
			writeErr(w, http.StatusBadRequest, "This delivery is not waiting for a retry.")
			return
		}
		if !dlvRetryLibrary(row) {
			writeErr(w, http.StatusForbidden, "The saved request library is not available.")
			return
		}
		switch {
		case row.Narration != nil:
			demoDispatchNarration(*row)
		case row.MediaType == mediaTypeMusic:
			musicDispatch(*row)
		default:
			dlvClearFailure(id, scope)
		}
	default:
		writeErr(w, http.StatusBadRequest, "unknown delivery action")
		return
	}
	row = dlvRowByID(id)
	if row == nil {
		writeErr(w, http.StatusNotFound, "request not found")
		return
	}
	if u.Role != roleAdmin {
		personal, _ := dlvPersonalRow(row, u.ID)
		row = &personal
	}
	writeJSON(w, http.StatusOK, dlvReceipt(row, false, u))
}

// The routing lock serializes the pending check, cancellation, and dispatch.
// Keep the original job and ID for remaining subscribers, and give a departing
// owner a personal cancellation receipt, as on the server.
func dlvCancel(id int64, admin bool) int64 {
	reqMu.Lock()
	defer reqMu.Unlock()
	for _, row := range reqLog {
		if row.ID != id {
			continue
		}
		if !admin && len(row.Waiters) > 0 {
			departed, _ := dlvPersonalRow(row, row.UserID)
			departed.ID, departed.Waiters, departed.OwnerBookFormat = reqNextID, nil, ""
			reqNextID++
			reqLog = append(reqLog, &departed)
			next := 0
			var formats []string
			for uid, format := range row.Waiters {
				if next == 0 || uid < next {
					next = uid
				}
				formats = append(formats, bookConcreteFormats(format)...)
			}
			row.UserID, row.OwnerBookFormat = next, row.Waiters[next]
			row.BookFormat = bookFormatFromSlice(formats)
			if row.BookFormat == row.RetriedBookFormat {
				row.AddFailureReason = ""
			}
			delete(row.Waiters, next)
			row = &departed
		}
		row.Status, row.DenyReason = statusDenied, "Cancelled"
		row.ParkReason, row.AddFailureReason, row.DeliveryCode, row.RetriedBookFormat = "", "", "", ""
		return row.ID
	}
	return id
}

func dlvClearFailure(id int64, format string) {
	reqMu.Lock()
	defer reqMu.Unlock()
	for _, row := range reqLog {
		if row.ID == id {
			row.RetriedBookFormat = bookFormatFromSlice(bookMergeFormats(row.RetriedBookFormat, bookConcreteFormats(format)))
			if row.RetriedBookFormat == bookFormatBoth || row.RetriedBookFormat == reqNormalizeBookFormat(row.BookFormat) {
				row.AddFailureReason = ""
			}
			row.RequestedAt = time.Now()
			return
		}
	}
}
