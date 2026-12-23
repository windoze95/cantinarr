// requests_admin.go — the admin request surfaces (srv-requests §3,
// app-requests §10–§11): the pending approval queue, approve/deny (gap-plan
// §4.3), global request settings, and per-user request-settings overrides.
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

func registerRequestsAdmin(r chi.Router) {
	r.With(requireAdmin).Get("/admin/requests", reqAdminQueueHandler)
	// Static segment, so it wins over /admin/requests/{id}/… in chi's router.
	r.With(requireAdmin).Get("/admin/requests/waiting", reqAdminWaitingHandler)
	r.With(requireAdmin).Get("/admin/requests/history", reqAdminHistoryHandler)
	r.With(requireAdmin).Post("/admin/requests/{id}/tags/retry", reqTagRetryHandler)
	r.With(requireAdmin).Post("/admin/requests/{id}/approve", reqAdminApproveHandler)
	r.With(requireAdmin).Get("/admin/requests/{id}/destinations", reqAdminReviewFoldersHandler)
	r.With(requireAdmin).Post("/admin/requests/{id}/deny", reqAdminDenyHandler)
	// "Try again" on a demoted author-import book request: resume the watch
	// instead of deciding it.
	r.With(requireAdmin).Post("/admin/requests/{id}/wait", reqAdminWaitHandler)
	r.With(requireAdmin).Get("/admin/request-settings", reqAdminSettingsGetHandler)
	r.With(requireAdmin).Put("/admin/request-settings", reqAdminSettingsPutHandler)
	r.With(requireAdmin).Get("/admin/users/{userID}/request-settings", reqAdminUserSettingsGetHandler)
	r.With(requireAdmin).Put("/admin/users/{userID}/request-settings", reqAdminUserSettingsPutHandler)
	admin := r.With(requireAdmin)
	for _, route := range []string{
		"/admin/request-settings/{service}/{instanceID}/destinations",
		"/admin/users/{userID}/request-settings/{service}/{instanceID}/destinations",
	} {
		admin.Get(route, reqFolderSettingsHandler)
		admin.Put(route, reqFolderSettingsHandler)
	}
	admin.Get("/admin/users/{userID}/request-settings/{service}/{instanceID}/profiles", reqProfileSettingsHandler)
	admin.Put("/admin/users/{userID}/request-settings/{service}/{instanceID}/profiles", reqProfileSettingsHandler)
}

// ─── GET /api/admin/requests (+ /waiting) ───────────────

// reqAdminPendingEntry is one snapshot of a pending row plus its waiter count.
type reqAdminPendingEntry struct {
	row         reqLogRow
	waiterCount int
}

// reqAdminScanPending snapshots one side of the pending set, oldest first.
// parked selects the server-owned author-import rows (the waiting list)
// instead of the human-decision rows; the two filters are exact complements,
// so every pending row lands in exactly one of them.
func reqAdminScanPending(parked bool) []reqAdminPendingEntry {
	entries := []reqAdminPendingEntry{}
	reqMu.Lock()
	for _, row := range reqLog {
		if row.Status != statusPending {
			continue
		}
		if (row.ParkReason != "") != parked {
			continue
		}
		entries = append(entries, reqAdminPendingEntry{row: *row, waiterCount: len(row.Waiters)})
	}
	reqMu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].row.RequestedAt.Equal(entries[j].row.RequestedAt) {
			return entries[i].row.ID < entries[j].row.ID
		}
		return entries[i].row.RequestedAt.Before(entries[j].row.RequestedAt)
	})
	return entries
}

// reqAdminPendingRowJSON renders one PendingRequest row (shared by the
// approval queue and the waiting list, which differ only in the wait fields).
func reqAdminPendingRowJSON(e reqAdminPendingEntry, admin *DemoUser) map[string]any {
	row := e.row
	username := ""
	if u := userByID(row.UserID); u != nil {
		username = u.Username
	}
	posterPath := ""
	tvdbID := row.TvdbID
	switch row.MediaType {
	case mediaTypeMovie:
		if m, ok := findMovie(row.TmdbID); ok {
			posterPath = m.PosterPath
		}
	case mediaTypeTV:
		if s, ok := findShow(row.TmdbID); ok {
			posterPath = s.PosterPath
			if tvdbID == 0 {
				tvdbID = s.TvdbID
			}
		}
	}
	m := map[string]any{
		"id":                 row.ID,
		"user_id":            row.UserID,
		"username":           username,
		"tmdb_id":            row.TmdbID,
		"tvdb_id":            tvdbID,
		"media_type":         row.MediaType,
		"title":              row.Title,
		"requester_count":    1 + e.waiterCount,
		"season_scope":       row.SeasonScope,
		"quality_profile_id": row.QualityProfileID,
		"requested_at":       row.RequestedAt,
	}
	// book_format rides only on book rows (the app reads it as "" elsewhere).
	if row.MediaType == mediaTypeBook {
		m["book_format"] = reqNormalizeBookFormat(row.BookFormat)
	}
	if row.ForeignID != "" {
		m["foreign_id"] = row.ForeignID
	}
	if posterPath != "" {
		m["poster_path"] = posterPath
	}
	if row.InstanceID != "" {
		m["instance_id"] = row.InstanceID
		if inst := instanceByID(row.InstanceID); inst != nil {
			m["instance_name"] = inst.Name
		}
	}
	reqAdminFolderFields(m, row)
	if row.MediaType == mediaTypeMovie || row.MediaType == mediaTypeTV {
		reqRoutingMu.Lock()
		restricted := len(reqAllowedProfiles[reqLibraryUser{row.UserID, reqRowInstance(&row)}]) > 0
		reqRoutingMu.Unlock()
		if restricted {
			m[row.MediaType+"_profile_restricted"] = true
		}
	}
	if row.ParkReason != "" {
		m["wait_reason"] = row.ParkReason
		if last := reqParkLastAttempt(row.RequestedAt); row.ParkReason == reqParkReasonAuthorImport && last != nil {
			m["last_attempt_at"] = *last
		}
		// Saved delivery progress is visible on the waiting card. The receipt
		// comes from the request row, while library availability stays live.
		m["delivery"] = []map[string]any{dlvStateView(&row, admin)}
	}
	if row.AddFailureReason != "" && row.MediaType != mediaTypeMusic {
		m["add_failure_reason"] = row.AddFailureReason
	}
	return m
}

func reqAdminQueueHandler(w http.ResponseWriter, r *http.Request) {
	entries := reqAdminScanPending(false)
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, reqAdminPendingRowJSON(e, userFrom(r)))
	}
	writeJSON(w, http.StatusOK, out)
}

// reqAdminWaitingHandler serves the mirror image of the approval queue: the
// pending rows the server owns and retries itself. Informational only — these
// rows carry no decision, which is why they are served apart from the queue
// (and excluded from the badge/pending_count) rather than mixed into it.
func reqAdminWaitingHandler(w http.ResponseWriter, r *http.Request) {
	entries := reqAdminScanPending(true)
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, reqAdminPendingRowJSON(e, userFrom(r)))
	}
	writeJSON(w, http.StatusOK, out)
}

// ─── POST /api/admin/requests/{id}/approve ──────────────

// reqDecisionOverride is the optional approve body (empty body tolerated).
type reqDecisionOverride struct {
	reqFolderSelection
	SeasonScope      string `json:"season_scope"`
	Seasons          []int  `json:"seasons"`
	QualityProfileID int    `json:"quality_profile_id"`
	BookFormat       string `json:"book_format"`
}

// reqDecodeOptionalBody decodes an optional JSON body; an empty body yields
// the zero value. Reports false (after writing 400) on malformed JSON.
func reqDecodeOptionalBody(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return true
	}
	if err := json.Unmarshal(data, v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func reqAdminApproveHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	var override reqDecisionOverride
	if !reqDecodeRouting(http.MaxBytesReader(w, r.Body, 64<<10), &override, "approval", true) {
		reqInvalidFolder.write(w)
		return
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	var target *reqLogRow
	var snapshot reqLogRow
	reqMu.Lock()
	for _, row := range reqLog {
		if row.ID == id {
			target = row
			break
		}
	}
	if target != nil {
		snapshot = *target
	}
	reqMu.Unlock()
	if target == nil {
		writeErr(w, http.StatusBadRequest, "request not found")
		return
	}
	if snapshot.Status != statusPending {
		if snapshot.MediaType == mediaTypeMovie || snapshot.MediaType == mediaTypeTV {
			reqFolderChanged.write(w)
			return
		}
		writeErr(w, http.StatusBadRequest, "request is not pending")
		return
	}
	if snapshot.ParkReason == reqParkReasonDelivery {
		writeErr(w, http.StatusBadRequest, "This request is already saved for delivery.")
		return
	}
	if (snapshot.MediaType == mediaTypeBook || snapshot.MediaType == mediaTypeMusic) && override.reqFolderSelection != (reqFolderSelection{}) {
		reqInvalidFolder.write(w)
		return
	}
	if snapshot.MediaType == mediaTypeMusic {
		musicDispatch(snapshot)
		writeJSON(w, http.StatusOK, dlvReceipt(dlvRowByID(id), true, userFrom(r)))
		return
	}
	if snapshot.MediaType == mediaTypeBook {
		if override.BookFormat != "" &&
			override.BookFormat != reqNormalizeBookFormat(snapshot.BookFormat) {
			writeErr(w, http.StatusBadRequest, "book format cannot be changed during approval")
			return
		}
		if snapshot.Narration != nil {
			demoDispatchNarration(snapshot)
			writeJSON(w, http.StatusOK, dlvReceipt(dlvRowByID(id), true, userFrom(r)))
			return
		}
		reqAdminApproveBook(w, target, &snapshot)
		return
	}
	reqAdminApproveTitle(w, target, &snapshot, &override)
}

func reqAdminApproveTitle(w http.ResponseWriter, target *reqLogRow, snapshot *reqLogRow, override *reqDecisionOverride) {
	cfg, nativeID, nativeProfile, match, ok := reqAdminTitleTarget(w, *snapshot)
	if !ok {
		return
	}
	view := cfg.review(*snapshot, nativeID, match)
	saved := snapshot.Folder
	if saved != (reqSavedFolder{}) && (saved.NativeID != nativeID || saved.Generation != cfg.inst.RequestGeneration || saved.MatchRevision != match) {
		reqFolderChanged.write(w)
		return
	}
	if override.DestinationKey != "" || override.DestinationRevision != "" {
		if override.DestinationKey == "" || override.DestinationRevision == "" {
			reqInvalidFolder.write(w)
			return
		}
		if !view.Applicable {
			reqFolderExisting.write(w)
			return
		}
		if override.DestinationRevision != view.Revision {
			reqFolderChanged.write(w)
			return
		}
		folder := cfg.candidate(override.DestinationKey, cfg.eligible())
		if folder == "" || !view.Choose {
			reqFolderMissing.write(w)
			return
		}
		if saved.Original == "" {
			original, err := cfg.selectFolder(reqFolderSelection{}, snapshot.TmdbID, nativeID, match)
			if err != nil {
				err.write(w)
				return
			}
			saved = original
		}
		saved.Effective = folder
	} else if view.Blocker != "" {
		reqFolderMissing.write(w)
		return
	} else if saved == (reqSavedFolder{}) {
		var err *reqRoutingError
		saved, err = cfg.selectFolder(reqFolderSelection{}, snapshot.TmdbID, nativeID, match)
		if err != nil {
			err.write(w)
			return
		}
	}
	profiles := reqAllowedProfiles[reqLibraryUser{snapshot.UserID, cfg.inst.ID}]
	profile := snapshot.QualityProfileID
	if profile == 0 && saved.NativeID != 0 {
		profile = nativeProfile
	} else if profile == 0 {
		profile = arrDefaultQualityProfileID
	}
	allowed := func(id int) bool {
		return reqProfileExists(cfg.inst.ServiceType, id) && (len(profiles) == 0 || slices.Contains(profiles, id))
	}
	if !allowed(profile) || (nativeID != 0 && len(profiles) > 0 && nativeProfile != profile) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": reqProfileDenied.text, "code": snapshot.MediaType + "_profile_unavailable",
		})
		return
	}
	if override.QualityProfileID != 0 {
		if !allowed(override.QualityProfileID) || (nativeID != 0 && override.QualityProfileID != nativeProfile) {
			reqProfileDenied.write(w)
			return
		}
		profile = override.QualityProfileID
	}
	// Resolve the seasons to execute: an override coarse scope replaces any
	// stored explicit list; otherwise the stored scope/list applies.
	scope := ""
	var explicit []int
	if override.SeasonScope != "" {
		if !reqValidCoarseScope(override.SeasonScope) {
			writeErr(w, http.StatusBadRequest, "invalid season scope: "+override.SeasonScope)
			return
		}
		scope = override.SeasonScope
		if snapshot.Pilot && scope == "pilot" {
			// A native pilot can map to a later catalog season.
			explicit = reqRowSeasons(snapshot)
		}
	} else if strings.HasPrefix(snapshot.SeasonScope, "[") {
		_ = json.Unmarshal([]byte(snapshot.SeasonScope), &explicit)
	} else if reqValidCoarseScope(snapshot.SeasonScope) {
		scope = snapshot.SeasonScope
	} else {
		scope = "all"
	}
	var seasons []int
	if snapshot.MediaType == mediaTypeTV {
		if len(explicit) > 0 {
			seasons = explicit
		} else {
			seasons = reqSeasonsForScope(snapshot.TmdbID, scope)
		}
	}
	if len(override.Seasons) > 0 {
		if snapshot.MediaType != mediaTypeTV {
			writeErr(w, http.StatusBadRequest, "seasons apply only to TV")
			return
		}
		seasons = slices.Clone(override.Seasons)
		slices.Sort(seasons)
		seasons = slices.Compact(seasons)
		for _, season := range seasons {
			if !slices.Contains(reqSeasonsForScope(snapshot.TmdbID, "all"), season) {
				writeErr(w, http.StatusBadRequest, "invalid TV season")
				return
			}
		}
	}
	if snapshot.NativeRequest && (len(override.Seasons) > 0 || override.SeasonScope != "") && !slices.Equal(seasons, reqRowSeasons(snapshot)) {
		writeErr(w, http.StatusConflict, "the selected library seasons cannot be changed during approval")
		return
	}
	if (snapshot.Pilot || snapshot.RequestMode == "missing") &&
		(!slices.Equal(seasons, reqRowSeasons(snapshot)) || (override.SeasonScope != "" && (override.SeasonScope == "pilot") != snapshot.Pilot)) {
		writeErr(w, http.StatusConflict, "the accepted episode scope cannot be changed during approval")
		return
	}
	ok, alreadyAvailable := demoReviewCoverage(w, *snapshot)
	if !ok {
		return
	}
	if !userAssignedInstance(userByID(snapshot.UserID), cfg.inst.ID) {
		writeErr(w, http.StatusForbidden, "library is no longer assigned to this requester")
		return
	}
	reqMu.Lock()
	if target.Status != statusPending {
		reqMu.Unlock()
		reqFolderChanged.write(w)
		return
	}
	target.Status = statusRequested
	if alreadyAvailable {
		target.Status = statusAvailable
	}
	target.InstanceID = cfg.inst.ID
	target.Folder = saved
	target.QualityProfileID = profile
	if snapshot.MediaType == mediaTypeTV {
		data, _ := json.Marshal(seasons)
		target.SeasonScope = string(data)
		target.Pilot = snapshot.Pilot || scope == "pilot"
	}
	*snapshot = *target
	reqMu.Unlock()
	status := statusAvailable
	if !alreadyAvailable {
		status = reqKickTitle(*snapshot, seasons)
	}
	wsToUser(snapshot.UserID, evtRequestDecision, map[string]any{
		"decision":    "approved",
		"tmdb_id":     snapshot.TmdbID,
		"media_type":  snapshot.MediaType,
		"title":       snapshot.Title,
		"status":      status,
		"instance_id": snapshot.InstanceID,
	})
	reply := map[string]any{"success": true, "status": status, "title": snapshot.Title}
	reqAdminFolderFields(reply, *snapshot)
	demoWriteFollowing(reply, []reqLogRow{*snapshot})
	writeJSON(w, http.StatusOK, reply)
}

func reqAdminTitleTarget(w http.ResponseWriter, row reqLogRow) (reqFolderConfig, int, int, string, bool) {
	u := userByID(row.UserID)
	instanceID := reqRowInstance(&row)
	inst := instanceByID(instanceID)
	if inst == nil || inst.ServiceType != reqService(row.MediaType) {
		reqFolderChanged.write(w)
		return reqFolderConfig{}, 0, 0, "", false
	}
	if row.Folder == (reqSavedFolder{}) && inst.RequestGeneration != 0 {
		reqFolderChanged.write(w)
		return reqFolderConfig{}, 0, 0, "", false
	}
	if !userAssignedInstance(u, instanceID) {
		writeErr(w, http.StatusForbidden, "library is no longer assigned to this requester")
		return reqFolderConfig{}, 0, 0, "", false
	}
	if !cpAllowsTmdb(u, row.MediaType, row.TmdbID) {
		writeErr(w, http.StatusNotFound, "title not available")
		return reqFolderConfig{}, 0, 0, "", false
	}
	nativeID, profile := arrRequestTitle(row.TmdbID, row.MediaType, instanceID)
	match := ""
	if row.MediaType == mediaTypeTV {
		match = reqTVMatchRevision(row.TmdbID)
	}
	return reqLoadFolders(inst, u.ID), nativeID, profile, match, true
}

func reqAdminReviewFoldersHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		reqInvalidFolder.write(w)
		return
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	var row reqLogRow
	reqMu.Lock()
	for _, pending := range reqLog {
		if pending.ID == id {
			row = *pending
			break
		}
	}
	reqMu.Unlock()
	if row.ID == 0 {
		writeErr(w, http.StatusNotFound, "request not found")
		return
	}
	if row.Status != statusPending || (row.MediaType != mediaTypeMovie && row.MediaType != mediaTypeTV) {
		reqFolderChanged.write(w)
		return
	}
	cfg, nativeID, _, match, ok := reqAdminTitleTarget(w, row)
	if ok {
		if row.Folder != (reqSavedFolder{}) &&
			(row.Folder.NativeID != nativeID || row.Folder.Generation != cfg.inst.RequestGeneration || row.Folder.MatchRevision != match) {
			reqFolderChanged.write(w)
			return
		}
		writeJSON(w, http.StatusOK, cfg.review(row, nativeID, match))
	}
}

func reqAdminApproveBook(w http.ResponseWriter, target *reqLogRow, snapshot *reqLogRow) {
	if snapshot.InstanceID == "" {
		writeErr(w, http.StatusBadRequest, "pending book request has no pinned Chaptarr instance")
		return
	}
	if snapshot.InstanceID != instChaptarr || !userAssignedInstance(userByID(snapshot.UserID), snapshot.InstanceID) {
		writeErr(w, http.StatusForbidden, "chaptarr instance is not available to the requester")
		return
	}
	book, found := bookByForeignID(snapshot.ForeignID)
	if !found {
		// Leaves the row pending for retry (or deny + re-request).
		writeErr(w, http.StatusBadRequest, "book not found for foreign id — add this book in the library first, then approve")
		return
	}
	if bookAuthorImportPending(snapshot.ForeignID) {
		// The add is refused while the library still owes the author an
		// import. Who watches next depends on whether the sweep still owns
		// the row, so the error names the honest plan for each.
		if snapshot.ParkReason == reqParkReasonAuthorImport {
			writeErr(w, http.StatusBadRequest, reqErrAuthorPendingImport+
				" — the request stays queued and completes automatically once the import lands")
		} else {
			writeErr(w, http.StatusBadRequest, reqErrAuthorPendingImport+
				" — the wait on this request ended; choose Try again to resume watching it, or close the request")
		}
		return
	}
	formats := bookConcreteFormats(reqNormalizeBookFormat(snapshot.BookFormat))
	results := map[string]string{}
	executed := 0
	for _, f := range formats {
		rec := book.Formats[f]
		if rec == nil {
			results[f] = statusUnavailable
			continue
		}
		executed++
		if rec.Downloaded {
			results[f] = statusAvailable
			continue
		}
		if bookIsDownloading(snapshot.ForeignID, f) {
			results[f] = statusDownloading
			continue
		}
		chaptarrOnBookRequested(snapshot.ForeignID, f)
		bookStartFormatSimulation(snapshot.ForeignID, f, snapshot.InstanceID)
		results[f] = statusRequested
	}
	if executed == 0 {
		msg := "no ebook edition is available for this book"
		if reqNormalizeBookFormat(snapshot.BookFormat) == bookFormatAudiobook {
			msg = "no audiobook edition is available for this book"
		}
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	collapsed := bookCollapse(results)
	var waiters map[int]string
	reqMu.Lock()
	target.Status = collapsed
	target.Title = book.Title
	waiters = map[int]string{}
	for uid, slice := range target.Waiters {
		waiters[uid] = slice
	}
	reqMu.Unlock()

	// Notify the owner and every subscribed waiter with their own slice.
	notify := map[int]string{snapshot.UserID: reqNormalizeBookFormat(snapshot.ownerFormat())}
	for uid, slice := range waiters {
		notify[uid] = reqNormalizeBookFormat(slice)
	}
	for uid, slice := range notify {
		sub := map[string]string{}
		for _, f := range bookConcreteFormats(slice) {
			if s, ok := results[f]; ok {
				sub[f] = s
			}
		}
		if len(sub) == 0 {
			continue
		}
		wsToUser(uid, evtRequestDecision, map[string]any{
			"decision":     "approved",
			"tmdb_id":      0,
			"media_type":   mediaTypeBook,
			"title":        book.Title,
			"status":       bookCollapse(sub),
			"foreign_id":   snapshot.ForeignID,
			"book_format":  slice,
			"book_formats": sub,
			"instance_id":  snapshot.InstanceID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "status": collapsed, "title": book.Title,
		"book_formats": results,
	})
}

// ─── POST /api/admin/requests/{id}/wait ─────────────────

// reqAdminWaitHandler is the admin's "try again" on a demoted author-import
// row — the opposite verb to closing it. It replays the add once: the replay
// either completes the request on the spot because the author landed since
// the demotion, or — on the still-importing refusal — re-parks the row so the
// watch covers it again (a declared-failed import is also asked to reopen,
// which in the demo simply resumes).
func reqAdminWaitHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	var target *reqLogRow
	var snapshot reqLogRow
	reqMu.Lock()
	for _, row := range reqLog {
		if row.ID == id {
			target = row
			break
		}
	}
	if target != nil {
		snapshot = *target
	}
	reqMu.Unlock()
	if target == nil {
		writeErr(w, http.StatusBadRequest, "request not found")
		return
	}
	if snapshot.MediaType == mediaTypeMusic {
		writeErr(w, http.StatusBadRequest, "Use the album’s saved delivery receipt to retry.")
		return
	}
	if snapshot.MediaType != mediaTypeBook || snapshot.Status != statusPending {
		writeErr(w, http.StatusBadRequest, "only a pending book request can keep waiting")
		return
	}
	if snapshot.ParkReason != "" {
		writeErr(w, http.StatusBadRequest, "this request is already being watched")
		return
	}
	if !reqIsImportAddFailure(snapshot.AddFailureReason) {
		writeErr(w, http.StatusBadRequest, "this request is not waiting on an author import")
		return
	}
	if !bookAuthorImportPending(snapshot.ForeignID) {
		// The author landed since the demotion; the replayed add completes
		// the request outright — the same execution an approval runs.
		reqAdminApproveBook(w, target, &snapshot)
		return
	}
	// Still-importing refusal: back under the server's own watch.
	reqMu.Lock()
	if target.Status != statusPending || target.ParkReason != "" {
		reqMu.Unlock()
		writeErr(w, http.StatusBadRequest, "request was decided concurrently")
		return
	}
	target.ParkReason = reqParkReasonAuthorImport
	target.AddFailureReason = ""
	target.RetriedBookFormat = ""
	reqMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "status": statusRequested, "title": "",
		"message": reqBookWaitExtendedMessage,
	})
}

// ─── POST /api/admin/requests/{id}/deny ─────────────────

// reqAdminDenyHandler denies a pending row — including a parked or demoted
// author-import wait, whose queued arr import the real server also cancels
// (sibling-guarded, best-effort; the demo's fake import state has no visible
// queue to cancel, so the denial itself is the whole observable effect).
func reqAdminDenyHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request id")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !reqDecodeOptionalBody(w, r, &body) {
		return
	}
	var target *reqLogRow
	var snapshot reqLogRow
	waiters := map[int]string{}
	reqMu.Lock()
	for _, row := range reqLog {
		if row.ID == id {
			target = row
			break
		}
	}
	if target == nil {
		reqMu.Unlock()
		writeErr(w, http.StatusBadRequest, "request not found")
		return
	}
	if target.Status == statusDenied {
		// Concurrent double-decide is a silent success.
		reqMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
		return
	}
	if target.Status != statusPending {
		reqMu.Unlock()
		writeErr(w, http.StatusBadRequest, "request is not pending")
		return
	}
	target.Status = statusDenied
	target.DenyReason = body.Reason
	for uid, slice := range target.Waiters {
		waiters[uid] = slice
	}
	target.Waiters = map[int]string{}
	// Shared book requests materialize a personal denied row per waiter.
	for uid, slice := range waiters {
		reqLog = append(reqLog, &reqLogRow{
			ID: reqNextID, UserID: uid, ForeignID: target.ForeignID,
			BookFormat: reqNormalizeBookFormat(slice), InstanceID: target.InstanceID,
			MediaType: mediaTypeBook, Title: target.Title, Status: statusDenied,
			DenyReason: body.Reason, RequestedAt: target.RequestedAt,
			Waiters: map[int]string{},
		})
		reqNextID++
	}
	snapshot = *target
	reqMu.Unlock()

	recipients := map[int]string{snapshot.UserID: reqNormalizeBookFormat(snapshot.ownerFormat())}
	for uid, slice := range waiters {
		recipients[uid] = reqNormalizeBookFormat(slice)
	}
	for uid, slice := range recipients {
		data := map[string]any{
			"decision":   "denied",
			"tmdb_id":    snapshot.TmdbID,
			"media_type": snapshot.MediaType,
			"title":      snapshot.Title,
			"reason":     body.Reason,
			"status":     statusDenied,
		}
		switch snapshot.MediaType {
		case mediaTypeBook:
			data["foreign_id"] = snapshot.ForeignID
			data["book_format"] = slice
			data["instance_id"] = snapshot.InstanceID
		case mediaTypeMusic:
			data["foreign_id"] = snapshot.ForeignID
			data["instance_id"] = snapshot.InstanceID
		}
		wsToUser(uid, evtRequestDecision, data)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// ─── GET/PUT /api/admin/request-settings ────────────────

func reqAdminSettingsView() map[string]any {
	reqMu.Lock()
	settings := reqGlobal
	reqMu.Unlock()
	return map[string]any{
		"settings":                    settings,
		"radarr_profiles":             reqRadarrProfiles,
		"sonarr_profiles":             reqSonarrProfiles,
		"radarr_request_destinations": true,
		"sonarr_request_destinations": true,
	}
}

func reqAdminSettingsGetHandler(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, reqAdminSettingsView())
}

func reqAdminSettingsPutHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	var body reqGlobalSettingsT
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !reqValidCoarseScope(body.DefaultSeasonScope) {
		body.DefaultSeasonScope = "all"
	}
	reqMu.Lock()
	reqGlobal = body
	reqMu.Unlock()
	writeJSON(w, http.StatusOK, reqAdminSettingsView())
}

// ─── GET/PUT /api/admin/users/{userID}/request-settings ─

// reqUserSettingsDTO is the six-field per-user override document. Every field
// is nullable and ALWAYS serialized; null means "inherit the global default".
type reqUserSettingsDTO struct {
	RequireApproval      *bool   `json:"require_approval"`
	AllowSeasonChoice    *bool   `json:"allow_season_choice"`
	SeasonScope          *string `json:"season_scope"`
	AllowQualityChoice   *bool   `json:"allow_quality_choice"`
	QualityProfileRadarr *int    `json:"quality_profile_radarr"`
	QualityProfileSonarr *int    `json:"quality_profile_sonarr"`
}

func reqAdminUserSettingsGetHandler(w http.ResponseWriter, r *http.Request) {
	userID, err := strconv.Atoi(chi.URLParam(r, "userID"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var dto reqUserSettingsDTO
	if u := userByID(userID); u != nil && u.RequireApproval != nil {
		v := *u.RequireApproval
		dto.RequireApproval = &v
	}
	reqMu.Lock()
	if ov := reqUserOverrides[userID]; ov != nil {
		if ov.AllowSeasonChoice != nil {
			v := *ov.AllowSeasonChoice
			dto.AllowSeasonChoice = &v
		}
		if ov.SeasonScope != nil {
			v := *ov.SeasonScope
			dto.SeasonScope = &v
		}
		if ov.AllowQualityChoice != nil {
			v := *ov.AllowQualityChoice
			dto.AllowQualityChoice = &v
		}
		if ov.QualityProfileRadarr != nil {
			v := *ov.QualityProfileRadarr
			dto.QualityProfileRadarr = &v
		}
		if ov.QualityProfileSonarr != nil {
			v := *ov.QualityProfileSonarr
			dto.QualityProfileSonarr = &v
		}
	}
	reqMu.Unlock()
	writeJSON(w, http.StatusOK, struct {
		reqUserSettingsDTO
		RadarrProfiles bool `json:"radarr_profile_restrictions"`
		SonarrProfiles bool `json:"sonarr_profile_restrictions"`
		RadarrFolders  bool `json:"radarr_request_destinations"`
		SonarrFolders  bool `json:"sonarr_request_destinations"`
	}{dto, true, true, true, true})
}

func reqAdminUserSettingsPutHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	userID, err := strconv.Atoi(chi.URLParam(r, "userID"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var dto reqUserSettingsDTO
	if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if dto.SeasonScope != nil && *dto.SeasonScope != "" && !reqValidCoarseScope(*dto.SeasonScope) {
		writeErr(w, http.StatusBadRequest, "invalid season scope: "+*dto.SeasonScope)
		return
	}
	// require_approval lives on the shared DemoUser; explicit null CLEARS it.
	ok := withUser(userID, func(u *DemoUser) {
		if dto.RequireApproval == nil {
			u.RequireApproval = nil
		} else {
			v := *dto.RequireApproval
			u.RequireApproval = &v
		}
	})
	if !ok {
		writeErr(w, http.StatusBadRequest, "user not found")
		return
	}
	reqMu.Lock()
	if dto.AllowSeasonChoice == nil && dto.SeasonScope == nil &&
		dto.AllowQualityChoice == nil && dto.QualityProfileRadarr == nil &&
		dto.QualityProfileSonarr == nil {
		delete(reqUserOverrides, userID)
	} else {
		ov := &reqUserOverride{}
		if dto.AllowSeasonChoice != nil {
			v := *dto.AllowSeasonChoice
			ov.AllowSeasonChoice = &v
		}
		if dto.SeasonScope != nil {
			v := *dto.SeasonScope
			ov.SeasonScope = &v
		}
		if dto.AllowQualityChoice != nil {
			v := *dto.AllowQualityChoice
			ov.AllowQualityChoice = &v
		}
		if dto.QualityProfileRadarr != nil {
			v := *dto.QualityProfileRadarr
			ov.QualityProfileRadarr = &v
		}
		if dto.QualityProfileSonarr != nil {
			v := *dto.QualityProfileSonarr
			ov.QualityProfileSonarr = &v
		}
		reqUserOverrides[userID] = ov
	}
	reqMu.Unlock()
	// Echo the submitted DTO back verbatim.
	writeJSON(w, http.StatusOK, dto)
}
