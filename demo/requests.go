// requests.go — the user-facing request lifecycle (srv-requests §2,
// app-requests §2–§5): POST /api/requests (movie/tv/book), the user's own
// history, request options, the per-title TMDB status endpoint, and the
// download-progress simulation (gap-plan §4.2/§4.3).
//
// See contract.md §7 (D2) for the request and simulation hooks.
package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const reqParkedBookMessage = "This book couldn't be matched in the library, so it was saved as a request for an admin instead of being added automatically."

func registerRequests(r chi.Router) {
	r.Post("/requests", reqCreateHandler)
	r.Post("/requests/{requestID}/follow/stop", demoStopFollow)
	r.Get("/requests", reqHistoryHandler)
	r.Get("/requests/options", reqOptionsHandler)
	r.Get("/requests/tv-library", tvLibraryGetHandler)
	r.Post("/requests/tv-library", tvLibraryCreateHandler)
	r.Get("/requests/{tmdb_id}/status", reqTmdbStatusHandler)
}

// ─── Effective policy resolution ────────────────────────

// reqPolicy is the effective request policy for one user: global settings →
// per-user overrides (non-nil wins; quality overrides of 0 ignored) → admin
// bypass (never requires approval, may always choose season/quality).
type reqPolicy struct {
	RequireApproval    bool
	AllowSeasonChoice  bool
	AllowQualityChoice bool
	DefaultSeasonScope string
	QualityRadarr      int
	QualitySonarr      int
}

func reqEffectivePolicy(u *DemoUser) reqPolicy {
	reqMu.Lock()
	p := reqPolicy{
		RequireApproval:    reqGlobal.RequireApproval,
		AllowSeasonChoice:  reqGlobal.AllowSeasonChoice,
		AllowQualityChoice: reqGlobal.AllowQualityChoice,
		DefaultSeasonScope: reqGlobal.DefaultSeasonScope,
		QualityRadarr:      reqGlobal.DefaultQualityRadarr,
		QualitySonarr:      reqGlobal.DefaultQualitySonarr,
	}
	if u != nil {
		if ov := reqUserOverrides[u.ID]; ov != nil {
			if ov.AllowSeasonChoice != nil {
				p.AllowSeasonChoice = *ov.AllowSeasonChoice
			}
			if ov.SeasonScope != nil && *ov.SeasonScope != "" {
				p.DefaultSeasonScope = *ov.SeasonScope
			}
			if ov.AllowQualityChoice != nil {
				p.AllowQualityChoice = *ov.AllowQualityChoice
			}
			if ov.QualityProfileRadarr != nil && *ov.QualityProfileRadarr != 0 {
				p.QualityRadarr = *ov.QualityProfileRadarr
			}
			if ov.QualityProfileSonarr != nil && *ov.QualityProfileSonarr != 0 {
				p.QualitySonarr = *ov.QualityProfileSonarr
			}
		}
	}
	reqMu.Unlock()
	if u != nil {
		if u.RequireApproval != nil {
			p.RequireApproval = *u.RequireApproval
		}
		if u.Role == roleAdmin {
			p.RequireApproval = false
			p.AllowSeasonChoice = true
			p.AllowQualityChoice = true
		}
	}
	if !reqValidCoarseScope(p.DefaultSeasonScope) {
		p.DefaultSeasonScope = "all"
	}
	return p
}

// ─── POST /api/requests ─────────────────────────────────

type reqCreateBody struct {
	reqFolderSelection
	TmdbID           int             `json:"tmdb_id"`
	MediaType        string          `json:"media_type"`
	Title            string          `json:"title"`
	TvdbID           int             `json:"tvdb_id"`
	ForeignID        string          `json:"foreign_id"`
	BookFormat       string          `json:"book_format"`
	BookEdition      json.RawMessage `json:"book_edition"`
	ChoiceKey        json.RawMessage `json:"key"`
	SearchTerm       string          `json:"search_term"`
	InstanceID       string          `json:"instance_id"`
	SeasonScope      string          `json:"season_scope"`
	QualityProfileID int             `json:"quality_profile_id"`
	Seasons          []int           `json:"seasons"`
	RequestMode      string          `json:"request_mode"`
	nativeSeriesID   int
	nativePilot      bool
	matchRevision    string
	preview          bool
}

func reqCreateHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var body reqCreateBody
	if !reqDecodeRouting(http.MaxBytesReader(w, r.Body, 64<<10), &body, "intake", false) {
		reqInvalidFolder.write(w)
		return
	}
	if body.MediaType == mediaTypeBook && (body.BookEdition != nil || body.ChoiceKey != nil) {
		writeErr(w, http.StatusBadRequest, "Choose a recording through /api/requests/book-narrations.")
		return
	}
	// Request allowances are charged before the request is accepted
	// (requestquotas.go). Admins are exempt; a spent allowance answers 429
	// with the envelope the app recognises, and nothing is written.
	if body.MediaType != mediaTypeMovie && body.MediaType != mediaTypeTV {
		if body.reqFolderSelection != (reqFolderSelection{}) {
			reqInvalidFolder.write(w)
			return
		}
		if !reqChargeAllowance(w, u, &body) {
			return
		}
	}
	switch body.MediaType {
	case "":
		writeErr(w, http.StatusBadRequest, "media_type required")
	case mediaTypeBook:
		reqCreateBook(w, u, &body)
	case mediaTypeMusic:
		reqCreateMusic(w, u, &body)
	case mediaTypeMovie, mediaTypeTV:
		if body.TmdbID == 0 {
			writeErr(w, http.StatusBadRequest, "tmdb_id required")
			return
		}
		reqCreateMovieTV(w, u, &body)
	default:
		if body.TmdbID == 0 {
			writeErr(w, http.StatusBadRequest, "tmdb_id required")
			return
		}
		writeErr(w, http.StatusInternalServerError, "unsupported media type: "+body.MediaType)
	}
}

func reqCreateMovieTV(w http.ResponseWriter, u *DemoUser, body *reqCreateBody) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	reqCreateMovieTVLocked(w, u, body)
}

func reqCreateMovieTVLocked(w http.ResponseWriter, u *DemoUser, body *reqCreateBody) {
	u = userByID(u.ID)
	if u == nil {
		writeErr(w, http.StatusForbidden, "requester is no longer available")
		return
	}
	mt := body.MediaType
	// Kids accounts: a title outside the account's content limits cannot be
	// requested, and the refusal comes before any library or settings
	// lookup, where the real CreateMediaRequest checks the policy.
	if !cpAllowsTmdb(u, mt, body.TmdbID) {
		writeErr(w, http.StatusNotFound, "that title is not available for this account")
		return
	}
	pol := reqEffectivePolicy(u)

	instanceID, errStatus, errMsg := reqResolveArrInstance(u, mt, body.InstanceID)
	if errMsg != "" {
		writeErr(w, errStatus, errMsg)
		return
	}

	if body.RequestMode != "" && body.RequestMode != "library_copy" && body.RequestMode != "missing" {
		writeErr(w, http.StatusBadRequest, "invalid request mode")
		return
	}
	instance := instanceByID(instanceID)
	if instance == nil {
		reqFolderChanged.write(w)
		return
	}
	nativeID, nativeProfile := arrRequestTitle(body.TmdbID, mt, instanceID)
	canonicalTitle, tvdbID, matchRevision := "", 0, ""
	if mt == mediaTypeMovie {
		if m, ok := findMovie(body.TmdbID); ok {
			canonicalTitle = m.Title
		}
	} else {
		if s, ok := findShow(body.TmdbID); ok {
			canonicalTitle = s.Name
			tvdbID = s.TvdbID
			matchRevision = reqTVMatchRevision(s.TmdbID)
		}
	}
	if canonicalTitle == "" {
		writeErr(w, http.StatusNotFound, "title not available")
		return
	}
	if body.nativeSeriesID != 0 && (body.nativeSeriesID != nativeID || body.matchRevision != matchRevision) {
		reqFolderChanged.write(w)
		return
	}
	if mt == mediaTypeTV && body.TvdbID != 0 && body.TvdbID != tvdbID {
		writeErr(w, http.StatusConflict, "the TV identity changed; refresh and retry")
		return
	}

	// Season + quality choices are honored only when the policy allows them.
	scope := pol.DefaultSeasonScope
	var seasons []int
	if mt == mediaTypeTV && (pol.AllowSeasonChoice || body.nativeSeriesID != 0) {
		if len(body.Seasons) > 0 {
			seasons = slices.Clone(body.Seasons)
			slices.Sort(seasons)
			seasons = slices.Compact(seasons)
			for _, season := range seasons {
				if !slices.Contains(reqSeasonsForScope(body.TmdbID, "all"), season) {
					writeErr(w, http.StatusBadRequest, "invalid TV season")
					return
				}
			}
		} else if reqValidCoarseScope(body.SeasonScope) {
			scope = body.SeasonScope
		}
	}
	profiles := reqAllowedProfiles[reqLibraryUser{u.ID, instanceID}]
	preferred := pol.QualityRadarr
	if mt == mediaTypeTV {
		preferred = pol.QualitySonarr
	}
	qualityID := body.QualityProfileID
	if !pol.AllowQualityChoice {
		if qualityID != 0 && len(profiles) > 0 {
			reqProfileDenied.write(w)
			return
		}
		qualityID = 0
	}
	profileAllowed := func(id int) bool {
		return reqProfileExists(instance.ServiceType, id) && (len(profiles) == 0 || slices.Contains(profiles, id))
	}
	if qualityID != 0 && !profileAllowed(qualityID) {
		reqProfileDenied.write(w)
		return
	}
	if nativeID != 0 {
		if len(profiles) > 0 && (!profileAllowed(nativeProfile) || (qualityID != 0 && qualityID != nativeProfile)) {
			reqProfileDenied.write(w)
			return
		}
		qualityID = nativeProfile
	} else if qualityID == 0 {
		qualityID = preferred
		if !profileAllowed(qualityID) {
			for _, profile := range reqProfiles(instance.ServiceType) {
				if profileAllowed(profile.ID) {
					qualityID = profile.ID
					break
				}
			}
		}
		if !profileAllowed(qualityID) {
			reqProfileDenied.write(w)
			return
		}
	}
	folder, folderErr := reqLoadFolders(instance, u.ID).selectFolder(body.reqFolderSelection, body.TmdbID, nativeID, matchRevision)
	if folderErr != nil {
		folderErr.write(w)
		return
	}
	scopeStr := ""
	pilot := mt == mediaTypeTV && len(seasons) == 0 && scope == "pilot"
	if body.nativeSeriesID != 0 {
		pilot = body.nativePilot
	}
	if mt == mediaTypeTV {
		if len(seasons) == 0 {
			seasons = reqSeasonsForScope(body.TmdbID, scope)
		}
		b, _ := json.Marshal(seasons)
		scopeStr = string(b)
	}

	mode := body.RequestMode
	if mode == "" {
		// Native season requests omit the mode. Apply coverage without
		// turning that omission into an explicit season follow.
		mode = "missing"
	}
	row := reqLogRow{UserID: u.ID, TmdbID: body.TmdbID, TvdbID: tvdbID, MediaType: mt,
		Title: canonicalTitle, InstanceID: instanceID, SeasonScope: scopeStr, QualityProfileID: qualityID,
		Folder: folder, NativeRequest: body.nativeSeriesID != 0, RequestMode: mode, Pilot: pilot,
		RequestedAt: time.Now(), Waiters: map[int]string{}}
	ok, noWork := demoPrepareRequest(w, u, &row, seasons, body.RequestMode == "missing")
	if !ok {
		return
	}
	if body.preview {
		demoWritePreview(w, u, row, seasons, noWork)
		return
	}
	if noWork {
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "status": statusAvailable,
			"title": canonicalTitle, "instance_id": instanceID})
		return
	}
	if pol.RequireApproval {
		reqMu.Lock()
		for _, prior := range reqLog {
			if prior.UserID == u.ID && prior.TmdbID == body.TmdbID && prior.MediaType == mt &&
				(prior.Status == statusPending || (prior.Follow == "active" && prior.Status != statusDenied)) &&
				prior.InstanceID == instanceID && prior.SeasonScope == scopeStr && prior.RequestMode == mode &&
				demoSameReceipt(*prior, row) {
				previous := prior.Folder
				priorStatus := prior.Status
				reqMu.Unlock()
				if previous.Original != folder.Original || previous.NativeID != folder.NativeID ||
					previous.Generation != folder.Generation || previous.MatchRevision != folder.MatchRevision {
					reqFolderChanged.write(w)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"success": true, "status": priorStatus, "title": canonicalTitle, "instance_id": instanceID})
				return
			}
		}
		reqMu.Unlock()
	}
	if !reqChargeAllowance(w, u, &reqCreateBody{MediaType: mt, Seasons: seasons}) {
		return
	}
	row.Status = statusPending
	if !pol.RequireApproval {
		row.Status = statusRequested
	}
	reqMu.Lock()
	row.ID = reqNextID
	reqNextID++
	reqLog = append(reqLog, &row)
	pendingCount := reqLockedPendingCount()
	reqMu.Unlock()
	status := statusPending
	if pol.RequireApproval {
		wsToAdmins(evtRequestPending, map[string]any{
			"tmdb_id": body.TmdbID, "media_type": mt, "title": canonicalTitle, "pending_count": pendingCount,
		})
	} else {
		status = reqKickTitle(row, seasons)
	}
	reply := map[string]any{"success": true, "status": status, "title": canonicalTitle, "instance_id": instanceID}
	demoRequestIntent(reply, row)
	if !pol.RequireApproval {
		demoWriteFollowing(reply, []reqLogRow{row})
	}
	writeJSON(w, http.StatusOK, reply)
}

func reqCreateBook(w http.ResponseWriter, u *DemoUser, body *reqCreateBody) {
	foreignID := strings.TrimSpace(body.ForeignID)
	title := strings.TrimSpace(body.Title)
	searchTerm := strings.TrimSpace(body.SearchTerm)
	if foreignID == "" {
		writeErr(w, http.StatusBadRequest, "foreign_id required for book requests")
		return
	}
	if title == "" {
		writeErr(w, http.StatusBadRequest, "title required for book requests")
		return
	}
	format := body.BookFormat
	if format == "" {
		format = bookFormatBoth
	}
	if format != bookFormatEbook && format != bookFormatAudiobook && format != bookFormatBoth {
		writeErr(w, http.StatusBadRequest, "book_format must be ebook, audiobook, or both")
		return
	}
	inst, errStatus, errMsg := bookResolveInstance(u, strings.TrimSpace(body.InstanceID))
	if inst == nil {
		writeErr(w, errStatus, errMsg)
		return
	}
	if !userAssignedInstance(u, inst.ID) {
		writeErr(w, http.StatusForbidden, "chaptarr instance is not available to you")
		return
	}
	if inst.ID != instChaptarr {
		writeErr(w, http.StatusBadRequest, "This demo library has no book catalog.")
		return
	}
	requested := bookConcreteFormats(format)
	pol := reqEffectivePolicy(u)
	book, found := bookByForeignID(foreignID)
	if found {
		foreignID = book.ForeignID
	}

	if !found {
		// Metadata record can't be found: PARK as pending for an admin. The
		// add already ran and failed, which the queue card says out loud.
		reqBookPark(w, u, nil, foreignID, title, requested, inst.ID, searchTerm,
			reqParkedBookMessage, "", reqAddFailureMetadataUnresolved)
		return
	}
	if pol.RequireApproval {
		hasEdition := false
		for _, f := range requested {
			hasEdition = hasEdition || book.Formats[f] != nil
		}
		if !hasEdition {
			writeErr(w, http.StatusBadRequest, "No "+format+" edition is available for this book.")
			return
		}
		reqBookPark(w, u, book, foreignID, book.Title, requested, inst.ID, searchTerm, "", "", "")
		return
	}
	if bookAuthorImportPending(foreignID) {
		// The library's metadata service still owes this book's author an
		// import, so the add is refused. Only an auto-approved create can
		// reach this refusal, and it parks SERVER-OWNED: no admin is paged,
		// the sweep watches it, and the requester reads "requested" plus the
		// wait that says why.
		reqBookPark(w, u, book, foreignID, book.Title, requested, inst.ID, searchTerm,
			reqBookAuthorImportingMessage, reqParkReasonAuthorImport, "")
		return
	}

	// Direct per-format execution with a live idempotency preflight.
	results := map[string]string{}
	missing := 0
	for _, f := range requested {
		rec := book.Formats[f]
		if rec == nil {
			results[f] = statusUnavailable
			missing++
			continue
		}
		if rec.Downloaded {
			results[f] = statusAvailable
			continue
		}
		if bookIsDownloading(foreignID, f) {
			results[f] = statusDownloading
			continue
		}
		chaptarrOnBookRequested(foreignID, f)
		bookStartFormatSimulation(foreignID, f, inst.ID)
		results[f] = statusRequested
	}
	if missing == len(requested) {
		msg := "no ebook edition is available for this book"
		if format == bookFormatAudiobook {
			msg = "no audiobook edition is available for this book"
		}
		writeErr(w, http.StatusInternalServerError, msg)
		return
	}
	collapsed := bookCollapse(results)
	reqUpsertBookRow(u.ID, foreignID, inst.ID, book.Title, format, searchTerm, collapsed)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "status": collapsed, "title": book.Title,
		"book_formats": results,
	})
}

// reqBookPark parks a book request in the approval queue: pending rows dedupe
// per foreign_id + instance across ALL users — overlapping formats subscribe
// the caller as a waiter; only the missing formats insert a new row.
//
// parkReason == reqParkReasonAuthorImport makes the park SERVER-OWNED: the
// insert skips the admin page/badge, and the response narrates the wait —
// pending formats read "requested" with a book_format_waits explanation
// alongside (the real create's author-import lane). addFailure records an add
// that already ran and failed (the metadata_unresolved lane).
func reqBookPark(w http.ResponseWriter, u *DemoUser, book *DemoBook, foreignID, title string, requested []string, instanceID, searchTerm, message, parkReason, addFailure string) {
	requestedSet := map[string]bool{}
	for _, f := range requested {
		if book == nil || (book.Formats[f] != nil && bookLiveFormatStatus(book, foreignID, f) == "") {
			requestedSet[f] = true
		}
	}
	var inserted *reqLogRow
	insertedAt := time.Now().UTC().Truncate(time.Second)
	pendingCount := 0
	reqMu.Lock()
	covered := map[string]bool{}
	for _, row := range reqLog {
		if row.Status != statusPending || row.MediaType != mediaTypeBook || row.Narration != nil {
			continue
		}
		if row.ForeignID != foreignID || row.InstanceID != instanceID {
			continue
		}
		overlap := []string{}
		for _, f := range bookConcreteFormats(reqNormalizeBookFormat(row.BookFormat)) {
			covered[f] = true
			if requestedSet[f] {
				overlap = append(overlap, f)
			}
		}
		if len(overlap) > 0 && row.UserID != u.ID {
			if row.Waiters == nil {
				row.Waiters = map[int]string{}
			}
			row.Waiters[u.ID] = bookFormatFromSlice(
				bookMergeFormats(row.Waiters[u.ID], overlap))
		} else if row.UserID == u.ID && row.OwnerBookFormat != "" {
			row.OwnerBookFormat = bookFormatFromSlice(bookMergeFormats(row.OwnerBookFormat, overlap))
		}
	}
	newFormats := []string{}
	for _, f := range requested {
		if requestedSet[f] && !covered[f] {
			newFormats = append(newFormats, f)
		}
	}
	if len(newFormats) > 0 {
		inserted = &reqLogRow{
			ID: reqNextID, UserID: u.ID, ForeignID: foreignID,
			BookFormat: bookFormatFromSlice(newFormats), InstanceID: instanceID,
			MediaType: mediaTypeBook, Title: title, Status: statusPending,
			SearchTerm: searchTerm, ParkReason: parkReason,
			AddFailureReason: addFailure,
			RequestedAt:      insertedAt,
			Waiters:          map[int]string{},
		}
		reqLog = append(reqLog, inserted)
		reqNextID++
		pendingCount = reqLockedPendingCount()
	}
	reqMu.Unlock()
	// A server-owned park is not an admin work item — nothing pages until the
	// watch ends and the row is demoted to a real approval.
	if inserted != nil && parkReason == "" {
		wsToAdmins(evtRequestPending, map[string]any{
			"tmdb_id":       0,
			"media_type":    mediaTypeBook,
			"title":         title,
			"pending_count": pendingCount,
			"foreign_id":    foreignID,
			"book_format":   inserted.BookFormat,
			"instance_id":   instanceID,
		})
	}
	formats := map[string]string{}
	for _, f := range requested {
		live := ""
		if book != nil {
			live = bookLiveFormatStatus(book, foreignID, f)
		}
		if live != "" {
			formats[f] = live
		} else if requestedSet[f] {
			formats[f] = statusPending
		} else {
			formats[f] = statusUnavailable
		}
	}
	resp := map[string]any{
		"success": true, "title": title,
		"book_formats": formats,
	}
	if parkReason == reqParkReasonAuthorImport {
		// Neither stored word is the truth here: "pending" narrates an
		// approval that is not happening, so the pending formats read
		// "requested" and the wait alongside carries what that leaves out.
		waits := map[string]any{}
		for f, status := range formats {
			if status == statusPending {
				formats[f] = statusRequested
				waits[f] = reqBookWaitJSON(insertedAt)
			}
		}
		if len(waits) > 0 {
			resp["book_format_waits"] = waits
		}
	}
	resp["status"] = bookCollapse(formats)
	if message != "" {
		resp["message"] = message
	}
	writeJSON(w, http.StatusOK, resp)
}

// ─── Execution helpers ──────────────────────────────────

// reqKickTitle commits the simulated queue at the pinned library before
// returning, so the very next refresh can see the accepted seasons.
// Call with reqRoutingMu held.
func reqKickTitle(row reqLogRow, seasons []int) string {
	var episodes map[int]bool
	exact := row.MediaType == mediaTypeTV && (row.Pilot || row.EpisodeScope != nil)
	if row.MediaType == mediaTypeTV {
		episodes = map[int]bool{}
		chosen := demoEpisodeSelection(row.TmdbID, seasons, row.Pilot, time.Now())
		if row.EpisodeScope != nil {
			chosen = row.EpisodeScope.Missing
		}
		files := demoNativeEpisodeFiles(row.TmdbID, row.InstanceID)
		coverage := demoMediaCoverage{}
		if row.EpisodeScope != nil {
			coverage = demoCoverage(userByID(row.UserID), row.MediaType, row.TmdbID)
		}
		for _, ep := range chosen {
			if !files[ep.ID] && !coverage.Episodes[ep.ID] {
				episodes[ep.ID] = true
			}
		}
		if len(episodes) == 0 && exact {
			return statusRequested
		}
	}
	return reqKickEpisodes(row, seasons, episodes, exact)
}

// reqActiveEpisodes is protected by reqMu. Each running title imports the
// union of accepted exact IDs, so overlapping requests cannot widen work.
var reqActiveEpisodes = map[string]map[int]bool{}

func reqKickEpisodes(row reqLogRow, seasons []int, episodes map[int]bool, exact bool) string {
	tmdbID, mediaType, instanceID := row.TmdbID, row.MediaType, row.InstanceID
	key := reqTitleKey(mediaType, tmdbID, instanceID)
	initial := arrRequestLive(tmdbID, mediaType, instanceID)
	reqMu.Lock()
	st := reqTitleStates[key]
	if (st != nil && st.Status == statusAvailable) || (st == nil && initial.Status == statusAvailable) {
		for _, saved := range reqLog {
			if saved.ID == row.ID {
				saved.Status = statusAvailable
				break
			}
		}
		reqMu.Unlock()
		return statusAvailable
	}
	if st == nil {
		st = &initial
		reqTitleStates[key] = st
	}
	activeSeasons, active := reqActiveSims[key]
	if !active {
		st.Status, st.Progress = statusRequested, 0
	}
	for _, season := range seasons {
		if !exact {
			st.MonitoredSeasons[season] = true
		}
		if !slices.Contains(activeSeasons, season) {
			activeSeasons = append(activeSeasons, season)
		}
	}
	reqActiveSims[key] = activeSeasons
	if episodes != nil {
		if reqActiveEpisodes[key] == nil {
			reqActiveEpisodes[key] = map[int]bool{}
		}
		maps.Copy(reqActiveEpisodes[key], episodes)
	}
	reqMu.Unlock()
	if mediaType == mediaTypeTV {
		arrStartSeriesWork(tmdbID, instanceID, row.Folder.Effective, row.QualityProfileID, seasons, episodes, exact)
	} else {
		arrStartMovieDownload(tmdbID, instanceID, row.Folder.Effective, row.QualityProfileID)
	}
	reqTitleEvent(row, evtArrQueueChanged, map[string]any{"instance_id": instanceID, "service_type": reqService(mediaType)})
	if !active {
		go reqRunDownloadSim(row, st)
	}
	return statusRequested
}

// reqResolveArrInstance resolves the library a movie/TV request names. An
// empty instance_id means the caller's effective default. A library the
// caller does not hold is refused rather than quietly swapped for theirs.
func reqResolveArrInstance(u *DemoUser, mediaType, requested string) (instanceID string, errStatus int, errMsg string) {
	serviceType := reqService(mediaType)
	requested = strings.TrimSpace(requested)
	if requested == "" {
		id := effectiveInstanceIDFor(u, serviceType)
		if id == "" {
			return "", http.StatusForbidden, serviceType + " instance is not available to you"
		}
		return id, 0, ""
	}
	inst := instanceByID(requested)
	if inst == nil || inst.ServiceType != serviceType {
		return "", http.StatusBadRequest, "invalid " + serviceType + " instance"
	}
	if !userAssignedInstance(u, requested) {
		return "", http.StatusForbidden, serviceType + " instance is not available to you"
	}
	return requested, 0, ""
}

// reqUpsertBookRow records a directly-executed book request.
func reqUpsertBookRow(userID int, foreignID, instanceID, title, format, searchTerm, status string) {
	now := time.Now()
	reqMu.Lock()
	defer reqMu.Unlock()
	for i := len(reqLog) - 1; i >= 0; i-- {
		row := reqLog[i]
		if row.UserID == userID && row.MediaType == mediaTypeBook && row.Narration == nil &&
			row.ForeignID == foreignID && row.InstanceID == instanceID &&
			row.Status != statusPending {
			if row.DenyReason == "Cancelled" || len(row.Waiters) > 0 {
				break // Preserve the previous subscribers' receipts.
			}
			row.Status = status
			row.DenyReason = ""
			row.BookFormat = format
			row.OwnerBookFormat, row.RetriedBookFormat = "", ""
			if searchTerm != "" {
				row.SearchTerm = searchTerm
			}
			row.RequestedAt = now
			return
		}
	}
	reqLog = append(reqLog, &reqLogRow{
		ID: reqNextID, UserID: userID, ForeignID: foreignID,
		BookFormat: format, InstanceID: instanceID, MediaType: mediaTypeBook,
		Title: title, Status: status, SearchTerm: searchTerm,
		RequestedAt: now, Waiters: map[int]string{},
	})
	reqNextID++
}

// reqUpsertMusicRow records a directly-executed music request (one row per
// user and album, like reqUpsertBookRow without formats).
func reqUpsertMusicRow(userID int, foreignID, instanceID, title, searchTerm, status string) *reqLogRow {
	now := time.Now()
	reqMu.Lock()
	defer reqMu.Unlock()
	for i := len(reqLog) - 1; i >= 0; i-- {
		row := reqLog[i]
		if row.UserID == userID && row.MediaType == mediaTypeMusic &&
			row.ForeignID == foreignID && row.InstanceID == instanceID &&
			row.Status != statusPending {
			if row.DenyReason == "Cancelled" {
				break
			}
			row.Status = status
			row.DenyReason = ""
			row.AddFailureReason = ""
			row.DeliveryCode = ""
			if searchTerm != "" {
				row.SearchTerm = searchTerm
			}
			row.RequestedAt = now
			copy := *row
			return &copy
		}
	}
	row := reqLogRow{
		ID: reqNextID, UserID: userID, ForeignID: foreignID,
		InstanceID: instanceID, MediaType: mediaTypeMusic,
		Title: title, Status: status, SearchTerm: searchTerm,
		RequestedAt: now, Waiters: map[int]string{},
	}
	copy := row
	reqLog = append(reqLog, &copy)
	reqNextID++
	return &row
}

// reqSeasonsForScope resolves a coarse scope to concrete season numbers
// (real season_numbers from the catalog; never season 0).
func reqSeasonsForScope(tmdbID int, scope string) []int {
	show, ok := findShow(tmdbID)
	if !ok || len(show.Seasons) == 0 {
		return nil
	}
	nums := make([]int, 0, len(show.Seasons))
	for _, se := range show.Seasons {
		nums = append(nums, se.SeasonNumber)
	}
	switch scope {
	case "first", "pilot":
		return nums[:1]
	case "latest":
		return nums[len(nums)-1:]
	}
	return nums
}

// ─── Contract hooks (contract.md §7, D2) ────────────────

// requestStatusForTmdb returns the live availability of a movie/TV title in
// REST spellings, progress 0..1. Other domains (the arr fakes) derive
// hasFile/episode stats from it.
func requestStatusForTmdb(tmdbID int, mediaType string) (status string, progress float64) {
	return reqLibraryLiveStatus(tmdbID, mediaType, "")
}

func reqLibraryLiveStatus(tmdbID int, mediaType, instanceID string) (status string, progress float64) {
	reqMu.Lock()
	defer reqMu.Unlock()
	st := reqTitleStates[reqTitleKey(mediaType, tmdbID, instanceID)]
	if st == nil || st.Status == "" {
		return statusUnavailable, 0
	}
	return st.Status, st.Progress
}

func reqTitleEvent(row reqLogRow, event string, data map[string]any) {
	for _, u := range allUsers() {
		if userCanSeeInstance(u, row.InstanceID) && cpAllowsTmdb(u, row.MediaType, row.TmdbID) {
			wsToUser(u.ID, event, data)
		}
	}
}

func reqRunDownloadSim(row reqLogRow, st *reqTitleState) {
	tmdbID, mediaType, instanceID := row.TmdbID, row.MediaType, row.InstanceID
	time.Sleep(10 * time.Second)

	// Phase 2 — downloading: 20 steps, 1.5 s apart, progress 0..1 fraction.
	reqMu.Lock()
	st.Status = statusDownloading
	st.Progress = 0
	reqMu.Unlock()
	for i := 1; i <= 20; i++ {
		time.Sleep(1500 * time.Millisecond)
		p := float64(i) / 20.0
		reqMu.Lock()
		st.Progress = p
		reqMu.Unlock()
		arrRequestProgress(row, p)
		reqTitleEvent(row, evtDownloadProgress, map[string]any{
			"tmdb_id":     tmdbID,
			"media_type":  mediaType,
			"progress":    p,
			"status":      statusDownloading,
			"instance_id": instanceID,
		})
		if i%5 == 0 {
			reqTitleEvent(row, evtArrQueueChanged, map[string]any{
				"instance_id": instanceID, "service_type": reqService(mediaType),
			})
		}
	}

	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	reqFinishTitle(row, st)
}

// reqFinishTitle imports only the accepted, aired episodes and refreshes the
// same library's status/history. Call with reqRoutingMu held.
func reqFinishTitle(row reqLogRow, st *reqTitleState) {
	tmdbID, mediaType, instanceID := row.TmdbID, row.MediaType, row.InstanceID
	key := reqTitleKey(mediaType, tmdbID, instanceID)
	reqMu.Lock()
	seasons := reqActiveSims[key]
	episodes := reqActiveEpisodes[key]
	reqMu.Unlock()
	restStatus, wsStatus, progress := statusAvailable, statusAvailable, 1.0
	var seasonFiles map[int]int
	if mediaType == mediaTypeTV {
		seasonFiles = arrCompleteSeries(tmdbID, instanceID, seasons, episodes)
		if show, ok := findShow(tmdbID); ok {
			total, files := 0, 0
			for _, se := range show.Seasons {
				total += se.EpisodeCount
				files += seasonFiles[se.SeasonNumber]
			}
			if total > 0 && files < total {
				restStatus = statusPartial
				wsStatus = wsStatusPartiallyAvailable
				progress = float64(files) / float64(total)
			}
		}
	} else {
		arrCompleteMovie(tmdbID, instanceID)
	}
	reqMu.Lock()
	st.Status = restStatus
	st.Progress = progress
	if seasonFiles != nil {
		st.SeasonFiles = seasonFiles
	}
	for _, row := range reqLog {
		if row.TmdbID == tmdbID && row.MediaType == mediaType && reqRowInstance(row) == instanceID &&
			(row.Status == statusRequested || row.Status == statusDownloading) {
			row.Status = restStatus
			if mediaType == mediaTypeTV && restStatus == statusPartial {
				show, ok := findShow(tmdbID)
				selected := reqRowSeasons(row)
				if ok && len(selected) > 0 && !slices.ContainsFunc(show.Seasons, func(season DemoSeason) bool {
					return slices.Contains(selected, season.SeasonNumber) && seasonFiles[season.SeasonNumber] < season.EpisodeCount
				}) {
					row.Status = statusAvailable
				}
			}
		}
	}
	delete(reqActiveSims, key)
	delete(reqActiveEpisodes, key)
	reqMu.Unlock()

	reqTitleEvent(row, evtRequestStatusChanged, map[string]any{
		"tmdb_id":     tmdbID,
		"media_type":  mediaType,
		"status":      wsStatus,
		"instance_id": instanceID,
	})
	reqTitleEvent(row, evtArrQueueChanged, map[string]any{
		"instance_id": instanceID, "service_type": reqService(mediaType),
	})
}

// ─── GET /api/requests ──────────────────────────────────

func reqHistoryHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	type histEntry struct {
		row          reqLogRow
		formatSlice  string // the format slice this user sees (waiter rows)
		isWaiterView bool
	}
	entries := []histEntry{}
	reqMu.Lock()
	for _, row := range reqLog {
		if row.UserID == u.ID {
			entries = append(entries, histEntry{row: *row, formatSlice: row.ownerFormat()})
			continue
		}
		if row.Status == statusPending && row.MediaType == mediaTypeBook {
			if slice, ok := row.Waiters[u.ID]; ok {
				entries = append(entries, histEntry{row: *row, formatSlice: slice, isWaiterView: true})
			}
		}
	}
	reqMu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].row.RequestedAt.Equal(entries[j].row.RequestedAt) {
			return entries[i].row.ID > entries[j].row.ID
		}
		return entries[i].row.RequestedAt.After(entries[j].row.RequestedAt)
	})
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := e.row
		// Kids accounts: a movie or show outside the account's limits (a
		// request made before the limits were set, say) is left out of its
		// own history. Book and music rows carry no rating and stay.
		if row.MediaType == mediaTypeMovie || row.MediaType == mediaTypeTV {
			if !cpAllowsTmdb(u, row.MediaType, row.TmdbID) || !userCanSeeInstance(u, reqRowInstance(&row)) {
				continue
			}
		}
		status := reqOverlayRowStatus(&row, e.formatSlice)
		bookFormat := reqNormalizeBookFormat(row.BookFormat)
		if row.MediaType == mediaTypeBook && e.formatSlice != "" {
			bookFormat = reqNormalizeBookFormat(e.formatSlice)
		}
		m := map[string]any{
			"tmdb_id":      row.TmdbID,
			"media_type":   row.MediaType,
			"title":        row.Title,
			"status":       status,
			"status_known": true,
			"requested_at": row.RequestedAt,
		}
		// book_format rides only on book rows; the app reads it as "" elsewhere.
		if row.MediaType == mediaTypeBook {
			m["book_format"] = bookFormat
		}
		// A server-owned author-import park reads as requested — same mapping
		// as the detail status endpoint — and carries the same wait, so the
		// history says why instead of showing a request that looks finished.
		if status == statusPending && row.ParkReason == reqParkReasonAuthorImport {
			m["status"] = statusRequested
			m["book_format_wait"] = reqBookWaitJSON(row.RequestedAt)
		}
		if row.ForeignID != "" {
			m["foreign_id"] = row.ForeignID
		}
		if row.InstanceID != "" {
			m["instance_id"] = row.InstanceID
		}
		demoRequestIntent(m, row)
		demoWriteFollowing(m, []reqLogRow{row})
		if status == statusDenied && row.DenyReason != "" {
			m["deny_reason"] = row.DenyReason
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

// reqOverlayRowStatus applies the live-status overlay to one history row:
// pending as-is; movies/tv from the live title state; books collapsed over
// the row's format slice; denied preserved unless live truth is
// non-unavailable.
func reqOverlayRowStatus(row *reqLogRow, formatSlice string) string {
	if row.Narration != nil {
		if row.Status == statusPending && row.ParkReason == reqParkReasonDelivery {
			return statusRequested
		}
		if row.Status != statusRequested {
			return row.Status
		}
		if demoNarrationLive(row.Narration.Edition) == statusAvailable {
			return statusAvailable
		}
		return statusRequested
	}
	if row.MediaType == mediaTypeMusic && row.ParkReason == reqParkReasonDelivery && row.Status == statusPending {
		return statusRequested
	}
	if row.Status == statusPending {
		return statusPending
	}
	if row.MediaType == mediaTypeBook {
		slice := formatSlice
		if slice == "" {
			slice = row.BookFormat
		}
		book, found := bookByForeignID(row.ForeignID)
		statuses := map[string]string{}
		for _, f := range bookConcreteFormats(reqNormalizeBookFormat(slice)) {
			live := ""
			if found {
				live = bookLiveFormatStatus(book, row.ForeignID, f)
			}
			switch {
			case live != "":
				statuses[f] = live
			case row.Status == statusDenied:
				statuses[f] = statusDenied
			default:
				statuses[f] = statusUnavailable
			}
		}
		return bookCollapse(statuses)
	}
	if row.MediaType == mediaTypeMusic {
		return musicRowLiveStatus(row)
	}
	if row.Status == statusDenied {
		return statusDenied
	}
	if row.MediaType == mediaTypeTV && row.InstanceID != "" && row.Folder != (reqSavedFolder{}) {
		return row.Status
	}
	live, _ := reqLibraryLiveStatus(row.TmdbID, row.MediaType, row.InstanceID)
	// History rows never show "downloading" (the digest has no queue view).
	if live == statusDownloading {
		live = statusRequested
	}
	if live == statusUnavailable && row.Folder != (reqSavedFolder{}) {
		return row.Status
	}
	return live
}

// ─── GET /api/requests/options ──────────────────────────

func reqOptionsHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	mediaType := r.URL.Query().Get("media_type")
	if mediaType == "" {
		mediaType = mediaTypeMovie
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	pol := reqEffectivePolicy(u)
	out := struct {
		reqFolderView
		CanSeason    bool                `json:"can_choose_season"`
		CanQuality   bool                `json:"can_choose_quality"`
		Scope        string              `json:"default_season_scope"`
		Profiles     []reqQualityProfile `json:"quality_profiles"`
		TVRestricted bool                `json:"tv_profile_restricted"`
	}{CanSeason: pol.AllowSeasonChoice && mediaType == mediaTypeTV, Scope: pol.DefaultSeasonScope, Profiles: []reqQualityProfile{}}
	if mediaType == mediaTypeMovie || mediaType == mediaTypeTV {
		var tmdbID int
		if raw := r.URL.Query().Get("tmdb_id"); raw != "" {
			var err error
			tmdbID, err = strconv.Atoi(raw)
			if err != nil || tmdbID < 1 {
				reqInvalidFolder.write(w)
				return
			}
			if !cpAllowsTmdb(u, mediaType, tmdbID) {
				writeErr(w, http.StatusNotFound, "title not available")
				return
			}
		}
		instanceID, errStatus, errMsg := reqResolveArrInstance(u, mediaType, r.URL.Query().Get("instance_id"))
		if errMsg != "" {
			writeErr(w, errStatus, errMsg)
			return
		}
		inst := instanceByID(instanceID)
		if inst == nil {
			reqFolderChanged.write(w)
			return
		}
		allowed := reqAllowedProfiles[reqLibraryUser{u.ID, instanceID}]
		out.CanQuality = pol.AllowQualityChoice
		out.TVRestricted = mediaType == mediaTypeTV && len(allowed) > 0
		if out.CanQuality {
			for _, profile := range reqProfiles(inst.ServiceType) {
				if len(allowed) == 0 || slices.Contains(allowed, profile.ID) {
					out.Profiles = append(out.Profiles, profile)
				}
			}
		}
		nativeID, _ := arrRequestTitle(tmdbID, mediaType, instanceID)
		match := ""
		if mediaType == mediaTypeTV && tmdbID != 0 {
			match = reqTVMatchRevision(tmdbID)
		}
		out.reqFolderView = reqLoadFolders(inst, u.ID).titleView(tmdbID, nativeID, match)
	}
	writeJSON(w, http.StatusOK, out)
}

// ─── GET /api/requests/{tmdb_id}/status ─────────────────

func reqTmdbStatusHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	u := userByID(userFrom(r).ID)
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "requester is no longer available")
		return
	}
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "tmdb_id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid tmdb_id")
		return
	}
	mediaType := r.URL.Query().Get("media_type")
	if mediaType == "" {
		mediaType = mediaTypeMovie
	}
	if mediaType != mediaTypeMovie && mediaType != mediaTypeTV {
		writeJSON(w, http.StatusOK, map[string]any{"status": statusUnavailable, "progress": 0})
		return
	}
	if raw := r.URL.Query().Get("include_4k"); raw != "" {
		if _, err := strconv.ParseBool(raw); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid include_4k")
			return
		}
	}

	// A title a kids account may not see has no state to report: it reads
	// unavailable, the same as a title the library does not hold, and
	// carries nothing else (no seasons, releases, or sibling libraries).
	if !cpAllowsTmdb(u, mediaType, tmdbID) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": statusUnavailable, "progress": 0, "status_known": true,
		})
		return
	}
	serviceType := reqService(mediaType)
	requested := r.URL.Query().Get("instance_id")
	instanceID, errStatus, errMsg := reqResolveArrInstance(u, mediaType, requested)
	if errMsg != "" {
		writeErr(w, errStatus, errMsg)
		return
	}
	resp := reqLibraryStatus(u.ID, tmdbID, mediaType, instanceID)
	if coverage := demoCoverage(u, mediaType, tmdbID).view(mediaType, tmdbID); coverage != nil {
		resp["availability"] = coverage
	}
	demoWriteFollowing(resp, reqOwnTitleRows(u.ID, tmdbID, mediaType, instanceID))

	// Release dates let a title that reads "Requested" say it is simply not
	// out yet rather than looking like a stalled download. Movies only, and
	// only for one already in the library — an unadded title has no arr
	// record to read dates off.
	if mediaType == mediaTypeMovie && instanceID == instRadarr {
		if releases := reqMovieReleases(tmdbID); releases != nil {
			resp["releases"] = releases
		}
	}

	// Sibling libraries, present only when the user actually holds more than
	// one of this type. Digest grade: the headline status stays the selected
	// library's full live read, these are the chips beside it.
	visible := grantedInstanceIDs(u, serviceType)
	if len(visible) > 1 && r.URL.Query().Get("include_instance_statuses") != "false" {
		statuses := map[string]any{}
		for _, id := range visible {
			statuses[id] = map[string]any{
				"status": reqLibraryStatus(u.ID, tmdbID, mediaType, id)["status"],
			}
		}
		resp["instance_statuses"] = statuses
	}
	writeJSON(w, http.StatusOK, resp)
}

func reqRowInstance(row *reqLogRow) string {
	if row.InstanceID != "" {
		return row.InstanceID
	}
	return reqDefaultLibrary(row.MediaType)
}

func reqRowSeasons(row *reqLogRow) []int {
	var seasons []int
	if strings.HasPrefix(row.SeasonScope, "[") && json.Unmarshal([]byte(row.SeasonScope), &seasons) == nil {
		return seasons
	}
	return reqSeasonsForScope(row.TmdbID, row.SeasonScope)
}

func reqOwnTitleRows(userID, tmdbID int, mediaType, instanceID string) []reqLogRow {
	reqMu.Lock()
	defer reqMu.Unlock()
	rows := []reqLogRow{}
	for i := len(reqLog) - 1; i >= 0; i-- {
		row := reqLog[i]
		if row.UserID == userID && row.TmdbID == tmdbID && row.MediaType == mediaType && reqRowInstance(row) == instanceID {
			rows = append(rows, *row)
		}
	}
	return rows
}

func reqSeasonOverlay(rows []reqLogRow, season int, live string) string {
	for _, row := range rows {
		if season != 0 && !slices.Contains(reqRowSeasons(&row), season) {
			continue
		}
		if live != statusAvailable && (row.Status == statusPending ||
			(row.Status == statusDenied && (live == statusUnavailable || (season != 0 && live == statusPartial)))) {
			return row.Status
		}
		break
	}
	return live
}

func reqLibraryStatus(userID, tmdbID int, mediaType, instanceID string) map[string]any {
	rows := reqOwnTitleRows(userID, tmdbID, mediaType, instanceID)
	st := arrRequestLive(tmdbID, mediaType, instanceID)
	reqMu.Lock()
	key := reqTitleKey(mediaType, tmdbID, instanceID)
	active := slices.Clone(reqActiveSims[key])
	if live := reqTitleStates[key]; live != nil {
		st = *live
		st.SeasonFiles = maps.Clone(st.SeasonFiles)
		st.MonitoredSeasons = maps.Clone(st.MonitoredSeasons)
	}
	reqMu.Unlock()
	resp := map[string]any{"status": reqSeasonOverlay(rows, 0, st.Status), "progress": st.Progress, "status_known": true}
	if mediaType == mediaTypeTV {
		if show, ok := findShow(tmdbID); ok {
			seasons := reqSeasonRows(show, &st, active)
			pending, denied, clear := 0, 0, 0
			for _, season := range seasons {
				status := reqSeasonOverlay(rows, season["season_number"].(int), season["status"].(string))
				season["status"] = status
				switch status {
				case statusPending:
					pending++
				case statusDenied:
					denied++
				case statusUnavailable:
					clear++
				}
			}
			resp["seasons"] = seasons
			resp["status"] = st.Status
			switch {
			case pending > 0 && pending+denied+clear == len(seasons):
				resp["status"] = statusPending
			case denied > 0 && denied+clear == len(seasons):
				resp["status"] = statusDenied
			}
		}
	}
	return resp
}

// reqMovieReleases reports a movie's theatrical and digital dates as plain
// YYYY-MM-DD calendar dates — deliberately not timestamps, because a release
// date has no time of day and serialising one as an instant invites a client
// to localise it and land a day early. Nil when the library knows neither,
// so the key drops out entirely.
func reqMovieReleases(tmdbID int) map[string]string {
	inCinemas, digital := arrMovieReleaseDates(tmdbID)
	if inCinemas == "" && digital == "" {
		return nil
	}
	out := map[string]string{}
	if inCinemas != "" {
		out["in_cinemas"] = inCinemas
	}
	if digital != "" {
		out["digital"] = digital
	}
	return out
}

// reqSeasonRows builds the TV seasons array: real season_numbers (no season
// 0), statuses limited to available|partial|requested|unavailable.
func reqSeasonRows(show *DemoShow, st *reqTitleState, active []int) []map[string]any {
	out := make([]map[string]any, 0, len(show.Seasons))
	for _, se := range show.Seasons {
		files := st.SeasonFiles[se.SeasonNumber]
		if st.Status == statusAvailable {
			files = se.EpisodeCount
		}
		status := statusUnavailable
		progress := 0.0
		switch {
		case se.EpisodeCount > 0 && files >= se.EpisodeCount:
			status = statusAvailable
			progress = 1
		case st.Status == statusDownloading && slices.Contains(active, se.SeasonNumber):
			status = statusDownloading
			progress = st.Progress
		case files > 0:
			status = statusPartial
			progress = float64(files) / float64(se.EpisodeCount)
		case st.MonitoredSeasons[se.SeasonNumber] || st.Status == statusAvailable:
			status = statusRequested
		}
		out = append(out, map[string]any{
			"season_number":      se.SeasonNumber,
			"episode_file_count": files,
			"episode_count":      se.EpisodeCount,
			"status":             status,
			"progress":           progress,
			"status_known":       true,
		})
	}
	return out
}

// reqChargeAllowance charges this request against the caller's allowance and
// reports whether it may proceed. A book asking for both formats is charged
// as both, because that is what it asks the library for.
func reqChargeAllowance(w http.ResponseWriter, u *DemoUser, body *reqCreateBody) bool {
	units := 1
	formats := []string{""}
	switch body.MediaType {
	case mediaTypeBook:
		switch reqNormalizeBookFormat(body.BookFormat) {
		case bookFormatEbook:
			formats = []string{bookFormatEbook}
		case bookFormatAudiobook:
			formats = []string{bookFormatAudiobook}
		default:
			formats = []string{bookFormatEbook, bookFormatAudiobook}
		}
	case mediaTypeTV:
		// One unit per season actually asked for; a coarse scope ("all",
		// "latest", …) is one request and charges one.
		if len(body.Seasons) > 0 {
			units = len(body.Seasons)
		}
	case mediaTypeMovie, mediaTypeMusic:
	default:
		return true
	}
	for _, format := range formats {
		if !rqCharge(u, body.MediaType, format, units) {
			rqExceeded(w, u, rqKey{MediaType: body.MediaType, BookFormat: format})
			return false
		}
	}
	return true
}
