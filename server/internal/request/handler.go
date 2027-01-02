package request

import (
	"encoding/json"
	"errors"
	"github.com/windoze95/cantinarr-server/internal/bookdiscovery"
	"github.com/windoze95/cantinarr-server/internal/musicdiscovery"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/auth"
)

type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var req struct {
		CreateRequest
		BookEdition json.RawMessage `json:"book_edition"`
		ChoiceKey   json.RawMessage `json:"key"`
	}
	if err := DecodeMediaRequestBody(http.MaxBytesReader(w, r.Body, 64<<10), &req); err != nil {
		if writeDestinationError(w, err) {
			return
		}
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
		} else {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		return
	}

	if req.MediaType == "book" && req.CatalogRef != nil {
		bookdiscovery.WriteRetired(w)
		return
	}
	if req.MediaType == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "media_type required"})
		return
	}
	// Books are keyed by the Readarr foreignBookId and music by the MusicBrainz
	// release-group id (no tmdb_id); everything else is keyed by tmdb_id.
	if req.MediaType == "book" {
		// This route only saves format-wide intent. An explicit selection
		// sent here must not turn into an ordinary audiobook or ebook.
		if req.BookEdition != nil || req.ChoiceKey != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a recording through /api/requests/book-narrations."})
			return
		}
		req.ForeignID = strings.TrimSpace(req.ForeignID)
		req.Title = strings.TrimSpace(req.Title)
		req.SearchTerm = strings.TrimSpace(req.SearchTerm)
		if req.ForeignID == "" && req.CatalogRef == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required for book requests"})
			return
		}
		if req.Title == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title required for book requests"})
			return
		}
		if req.BookFormat != "" && !validBookFormat(req.BookFormat) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "book_format must be ebook, audiobook, or both"})
			return
		}
	} else if req.MediaType == "music" {
		req.ForeignID = strings.TrimSpace(req.ForeignID)
		req.Title = strings.TrimSpace(req.Title)
		req.SearchTerm = strings.TrimSpace(req.SearchTerm)
		if req.ForeignID == "" && req.CatalogRef == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required for music requests"})
			return
		}
		if req.Title == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title required for music requests"})
			return
		}
		if req.BookFormat != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "music requests carry no book_format"})
			return
		}
	} else if req.TmdbID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tmdb_id required"})
		return
	}

	resp, err := h.service.CreateMediaRequest(claims.UserID, &req.CreateRequest)
	if err != nil {
		if writeQuotaError(w, err) || writeDestinationError(w, err) {
			return
		}
		// Service errors are host-free by construction, so the one line that
		// makes a failed create diagnosable from the container log is safe.
		log.Printf("request: create %s request failed: %v", req.MediaType, err)
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) GetStatus(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	tmdbIDStr := chi.URLParam(r, "tmdb_id")
	tmdbID, err := strconv.Atoi(tmdbIDStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tmdb_id"})
		return
	}

	mediaType := r.URL.Query().Get("media_type")
	if mediaType == "" {
		mediaType = "movie" // default
	}

	includeInstances := true
	if raw := r.URL.Query().Get("include_instance_statuses"); raw != "" {
		includeInstances, err = strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid include_instance_statuses"})
			return
		}
	}
	// Opt-in because answering costs a Sonarr read per whole show: catalog
	// cards ask while the admin's 4K badges switch is on, and the server
	// checks the switch itself. Movies need no server help: the Radarr list
	// the app already reads carries each file's measurement.
	include4K := false
	if raw := r.URL.Query().Get("include_4k"); raw != "" {
		include4K, err = strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid include_4k"})
			return
		}
	}
	instanceID := r.URL.Query().Get("instance_id")
	resp, err := h.service.getUserStatus(claims.UserID, tmdbID, mediaType, instanceID, includeInstances)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	if include4K && mediaType == "tv" {
		h.service.markTV4K(claims.UserID, instanceID, resp)
		if resp.Is4K && resp.Availability != nil {
			resp.Availability.Is4K = true
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// GetBookStatus reports the current user's request state for a book, keyed by
// the Readarr foreignBookId (books have no tmdb_id).
func (h *Handler) GetBookStatus(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	foreignID := strings.TrimSpace(r.URL.Query().Get("foreign_id"))
	if foreignID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required"})
		return
	}
	resp, err := h.service.GetUserBookStatusForInstance(claims.UserID, foreignID, r.URL.Query().Get("instance_id"), r.URL.Query().Get("title"), r.URL.Query().Get("q"))
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// GetBookLibrary returns the current user's reduced, cached Chaptarr library
// digest (one entry per title with per-format ownership), so the app can mark
// search results as already-owned. A user with no Chaptarr access gets an empty
// digest, not an error.
func (h *Handler) GetBookLibrary(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	digest, err := h.service.GetBookLibraryDigestForInstance(claims.UserID, r.URL.Query().Get("instance_id"))
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetBookRecent returns the newest book-file imports for the Chaptarr instance
// this user may see, so the Books tab can show what recently landed.
//
// A user with no Chaptarr access gets an empty list, not an error: the row is
// simply absent for them.
func (h *Handler) GetBookRecent(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	limit := recentBooksDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > recentBooksMaxItems {
		limit = recentBooksMaxItems
	}
	digest, err := h.service.GetRecentBooksForInstance(claims.UserID, r.URL.Query().Get("instance_id"), limit)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetBookAuthors returns the authors of the Chaptarr library this user may
// see, so the Books tab can offer an authors browse row.
//
// The optional sort selects the row's order (books, name, added); an unknown
// value falls back to the default rather than erroring, so a newer client never
// breaks the row here. The order is applied server-side because the row is
// capped: sorting a capped list would silently drop the authors the chosen
// order was meant to surface.
//
// A user with no Chaptarr access gets an empty list, not an error: the row is
// simply absent for them.
func (h *Handler) GetBookAuthors(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	digest, err := h.service.GetLibraryAuthorsForInstance(
		claims.UserID,
		r.URL.Query().Get("instance_id"),
		r.URL.Query().Get("sort"),
	)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetBookAuthor returns one author of the Chaptarr library plus every title of
// theirs it tracks, with the per-format ownership the requester-facing author
// page renders.
func (h *Handler) GetBookAuthor(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	foreignID := strings.TrimSpace(r.URL.Query().Get("foreign_id"))
	if foreignID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required"})
		return
	}
	detail, err := h.service.GetLibraryAuthorDetailForInstance(claims.UserID, foreignID, r.URL.Query().Get("instance_id"))
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// GetBookSeries returns the series this user's Chaptarr library holds books
// of, for the Books tab's series browse row.
//
// The optional sort selects the row's order (books, name); like the authors
// row it is applied server-side, before the cap. A user with no Chaptarr access
// gets an empty list, not an error.
func (h *Handler) GetBookSeries(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	digest, err := h.service.GetLibrarySeriesForInstance(
		claims.UserID,
		r.URL.Query().Get("instance_id"),
		r.URL.Query().Get("sort"),
	)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetBookSeriesDetail returns one series and every title of it the library
// tracks, in reading order, with the per-format ownership the page renders.
func (h *Handler) GetBookSeriesDetail(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	detail, err := h.service.GetLibrarySeriesDetailForInstance(
		claims.UserID, name, r.URL.Query().Get("instance_id"))
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// GetMusicStatus reports the current user's request state for an album, keyed
// by the MusicBrainz release-group id (music has no tmdb_id).
func (h *Handler) GetMusicStatus(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	foreignID := strings.TrimSpace(r.URL.Query().Get("foreign_id"))
	if foreignID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required"})
		return
	}
	resp, err := h.service.GetUserMusicStatusForInstance(claims.UserID, foreignID, r.URL.Query().Get("instance_id"), r.URL.Query().Get("include_saved") != "false")
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// GetMusicLibrary returns the current user's reduced, cached Lidarr library
// digest (one entry per album with ownership), so the app can mark search
// results as already-owned. A user with no Lidarr access gets an empty digest,
// not an error.
func (h *Handler) GetMusicLibrary(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	digest, err := h.service.GetMusicLibraryDigestForInstance(claims.UserID, r.URL.Query().Get("instance_id"), r.Context())
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetMusicRecent returns the newest music imports for the Lidarr instance this
// user may see, so the Music tab can show what recently landed. A user with no
// Lidarr access gets an empty list, not an error.
func (h *Handler) GetMusicRecent(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	limit := recentAlbumsDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > recentAlbumsMaxItems {
		limit = recentAlbumsMaxItems
	}
	digest, err := h.service.GetRecentAlbumsForInstance(claims.UserID, r.URL.Query().Get("instance_id"), limit)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetMusicArtists returns the artists of the Lidarr library this user may see,
// so the Music tab can offer an artists browse row. The optional sort selects
// the row's order (albums, name, added); an unknown value falls back to the
// default rather than erroring. A user with no Lidarr access gets an empty
// list, not an error.
func (h *Handler) GetMusicArtists(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	digest, err := h.service.GetLibraryArtistsForInstance(
		claims.UserID,
		r.URL.Query().Get("instance_id"),
		r.URL.Query().Get("sort"),
	)
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, digest)
}

// GetMusicArtist returns one artist of the Lidarr library plus every album of
// theirs it tracks, with the ownership the requester-facing artist page
// renders.
func (h *Handler) GetMusicArtist(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	foreignID := strings.TrimSpace(r.URL.Query().Get("foreign_id"))
	if foreignID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "foreign_id required"})
		return
	}
	detail, err := h.service.GetLibraryArtistDetailForInstance(claims.UserID, foreignID, r.URL.Query().Get("instance_id"))
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func requestErrorStatus(err error) int {
	var dest *destinationError
	if errors.As(err, &dest) {
		return dest.status
	}
	var tvError *tvMatchError
	if errors.As(err, &tvError) {
		if tvError.code == "tv_metadata_unavailable" {
			return http.StatusServiceUnavailable
		}
		return http.StatusConflict
	}
	switch {
	case errors.Is(err, ErrTVMatchAdmin):
		return http.StatusForbidden
	case errors.Is(err, ErrTVMatchStale):
		return http.StatusConflict
	case errors.Is(err, errProfileNotAllowed), errors.Is(err, errProfilePolicyChanged):
		return http.StatusConflict
	case errors.Is(err, errProfilesUnreadable):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrChaptarrInstanceForbidden), errors.Is(err, ErrLidarrInstanceForbidden), errors.Is(err, ErrArrInstanceForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrChaptarrInstanceInvalid), errors.Is(err, ErrLidarrInstanceInvalid), errors.Is(err, ErrArrInstanceInvalid):
		return http.StatusBadRequest
	case errors.Is(err, ErrBookFormatUnresolved), errors.Is(err, errBookQuotaCostChanged):
		return http.StatusConflict
	case errors.Is(err, ErrBookAuthorNotFound), errors.Is(err, ErrBookSeriesNotFound), errors.Is(err, ErrMusicArtistNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrTitleNotAvailable):
		// The same answer the detail route gives a kids account for the same
		// title, so the app keeps one "not available" branch. A 403 here
		// means "library not granted", a different thing.
		return http.StatusNotFound
	case errors.Is(err, ErrContentPolicyUnavailable), errors.Is(err, ErrMediaAvailabilityUnknown):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	requests, err := h.service.GetRequests(claims.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to fetch requests"})
		return
	}

	if requests == nil {
		requests = []RequestLog{}
	}

	writeJSON(w, http.StatusOK, requests)
}

// Options reports the option set the current user may choose for a request.
func (h *Handler) Options(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	mediaType := r.URL.Query().Get("media_type")
	if mediaType == "" {
		mediaType = "movie"
	}

	isAdmin := auth.HasPermission(claims.Role, auth.PermissionAdmin)
	var titleID int
	if raw := r.URL.Query().Get("tmdb_id"); raw != "" {
		var err error
		titleID, err = strconv.Atoi(raw)
		if err != nil || titleID < 1 {
			writeDestinationError(w, errInvalidDestination)
			return
		}
	}
	opts, err := h.service.GetRequestOptions(claims.UserID, isAdmin, mediaType, r.URL.Query().Get("instance_id"), titleID)
	if err != nil {
		if writeDestinationError(w, err) {
			return
		}
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, opts)
}

// ListPending returns the admin approval queue.
func (h *Handler) ListPending(w http.ResponseWriter, r *http.Request) {
	pending, err := h.service.ListPending()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to fetch pending requests"})
		return
	}
	if pending == nil {
		pending = []PendingRequest{}
	}
	writeJSON(w, http.StatusOK, pending)
}

// ListWaiting returns the requests the server owns and is retrying itself.
// Informational only: these rows carry no decision, which is exactly why they
// are served apart from the approval queue rather than mixed into it.
func (h *Handler) ListWaiting(w http.ResponseWriter, r *http.Request) {
	waiting, err := h.service.ListWaiting()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to fetch waiting requests"})
		return
	}
	if waiting == nil {
		waiting = []PendingRequest{}
	}
	writeJSON(w, http.StatusOK, waiting)
}

// Approve fulfills a pending request, optionally overriding its options.
func (h *Handler) Approve(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request id"})
		return
	}
	var override DecisionOverride
	if err := DecodeDestinationBody(http.MaxBytesReader(w, r.Body, 64<<10), &override, true, true); err != nil {
		if writeDestinationError(w, err) {
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	resp, err := h.service.ApproveRequest(claims.UserID, id, &override)
	if err != nil {
		if writeQuotaError(w, err) || writeDestinationError(w, err) {
			return
		}
		if errors.Is(err, bookdiscovery.ErrRetired) {
			bookdiscovery.WriteRetired(w)
			return
		}
		log.Printf("request: approve request %d failed: %v", id, err)
		status := http.StatusBadRequest
		if errors.Is(err, ErrArrInstanceForbidden) || errors.Is(err, ErrTVMatchAdmin) || errors.Is(err, ErrTitleNotAvailable) || errors.Is(err, ErrContentPolicyUnavailable) {
			status = requestErrorStatus(err)
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Wait resumes the watch on a demoted author-import book request: the admin's
// "try again", the opposite verb to closing it. The service replays the add
// once and either completes the request (the author landed), re-parks it for
// the sweep to watch, or surfaces the real failure.
func (h *Handler) Wait(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request id"})
		return
	}
	resp, err := h.service.ExtendBookWait(claims.UserID, id)
	if err != nil {
		log.Printf("request: resume wait on request %d failed: %v", id, err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Deny rejects a pending request with an optional reason.
func (h *Handler) Deny(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request id"})
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeOptional(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := h.service.DenyRequest(claims.UserID, id, body.Reason); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// GetSettings returns the global request defaults + arr quality profiles.
func (h *Handler) GetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.service.GetAdminSettings())
}

// UpdateSettings persists the global request defaults.
func (h *Handler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	var settings GlobalSettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := h.service.SetGlobalSettings(settings); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, h.service.GetAdminSettings())
}

// GetUserSettings returns one user's per-user request overrides.
func (h *Handler) GetUserSettings(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "userID"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
		return
	}
	dto, err := h.service.GetUserSettingsDTO(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		UserSettingsDTO
		RadarrProfileRestrictions bool `json:"radarr_profile_restrictions"`
		SonarrProfileRestrictions bool `json:"sonarr_profile_restrictions"`
		RadarrRequestDestinations bool `json:"radarr_request_destinations"`
		SonarrRequestDestinations bool `json:"sonarr_request_destinations"`
	}{dto, true, true, true, true})
}

func (h *Handler) GetMovieProfileSettings(w http.ResponseWriter, r *http.Request) {
	h.profileSettings(w, r, "radarr", radarrProfilePolicies, false)
}

func (h *Handler) UpdateMovieProfileSettings(w http.ResponseWriter, r *http.Request) {
	h.profileSettings(w, r, "radarr", radarrProfilePolicies, true)
}

func (h *Handler) GetTVProfileSettings(w http.ResponseWriter, r *http.Request) {
	h.profileSettings(w, r, "sonarr", sonarrProfilePolicies, false)
}

func (h *Handler) UpdateTVProfileSettings(w http.ResponseWriter, r *http.Request) {
	h.profileSettings(w, r, "sonarr", sonarrProfilePolicies, true)
}

func (h *Handler) profileSettings(w http.ResponseWriter, r *http.Request, serviceType string, table profilePolicyTable, update bool) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	userID, err := strconv.ParseInt(chi.URLParam(r, "userID"), 10, 64)
	if err != nil || userID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
		return
	}
	instanceID := chi.URLParam(r, "instanceID")
	var view *qualityProfileSettings
	if update {
		var body struct {
			AllowedProfileIDs *[]int `json:"allowed_profile_ids"`
		}
		if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil || body.AllowedProfileIDs == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "allowed_profile_ids must be an array"})
			return
		}
		err = h.service.setProfileSettings(claims.UserID, userID, instanceID, serviceType, table, *body.AllowedProfileIDs)
	} else {
		view, err = h.service.getProfileSettings(claims.UserID, userID, instanceID, serviceType, table)
	}
	if err != nil {
		status := requestErrorStatus(err)
		message := err.Error()
		if status == http.StatusInternalServerError {
			message = "could not load or save request quality settings"
		}
		writeJSON(w, status, map[string]string{"error": message})
		return
	}
	if update {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// UpdateUserSettings persists one user's per-user request overrides.
func (h *Handler) UpdateUserSettings(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "userID"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
		return
	}
	var dto UserSettingsDTO
	if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := h.service.SetUserSettings(id, dto); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

// decodeOptional decodes a JSON body, tolerating an empty body.
func decodeOptional(r *http.Request, v interface{}) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) MusicCatalog() musicdiscovery.Catalog {
	if h == nil {
		return nil
	}
	return h.service.MusicCatalog
}

func (h *Handler) GetDelivery(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	if raw := q.Get("request_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			writeJSON(w, 400, map[string]string{"error": "invalid request id"})
			return
		}
		out, err := h.service.DeliveryByID(claims.UserID, id, q.Get("include_live") != "false")
		if err != nil {
			writeJSON(w, 403, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, out)
		return
	}
	var ref *CatalogRef
	if q.Get("catalog_provider") != "" {
		ref = &CatalogRef{Provider: q.Get("catalog_provider"), ID: q.Get("catalog_id")}
	}
	out, err := h.service.DeliveryStatus(claims.UserID, q.Get("media_type"), q.Get("foreign_id"), q.Get("instance_id"), ref, q.Get("include_live") != "false")
	if err != nil {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (h *Handler) UpdateDelivery(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid request id"})
		return
	}
	var body struct {
		Action    string `json:"action"`
		Format    string `json:"book_format"`
		ForeignID string `json:"foreign_id"`
	}
	if err := DecodeDestinationBody(http.MaxBytesReader(w, r.Body, 64<<10), &body, false, false); err != nil {
		if writeDestinationError(w, err) {
			return
		}
		writeJSON(w, 400, map[string]string{"error": "invalid delivery action"})
		return
	}
	out, err := h.service.DeliveryAction(r.Context(), claims.UserID, id, body.Action, body.ForeignID, body.Format)
	if errors.Is(err, bookdiscovery.ErrRetired) {
		bookdiscovery.WriteRetired(w)
		return
	}
	if err != nil {
		if writeDestinationError(w, err) {
			return
		}
		if errors.Is(err, ErrArrInstanceForbidden) || errors.Is(err, ErrTVMatchAdmin) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}
