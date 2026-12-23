package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
)

const demoPlayableShow = 90005 // Tales from the Public Domain
const demoPlayableMovie = 3085 // His Girl Friday
const demoEmbyShows = "emby-lib-shows"

// The Watch lookup and the selected-library scan read the same inventory.
type demoVideoItem struct {
	tmdbID   int
	episodes []int // Empty for a movie.
}

var demoVideoInventory = map[string]map[string][]demoVideoItem{
	instJellyfin: {"jf-lib-movies": {{tmdbID: 961}}}, // The General
	instEmby: {
		"emby-lib-movies": {{tmdbID: demoPlayableMovie}},
		demoEmbyShows:     {{tmdbID: demoPlayableShow, episodes: []int{90005101, 90005103}}},
	},
}

type demoScanConfig struct {
	Enabled    bool     `json:"enabled"`
	LibraryIDs []string `json:"library_ids"`
}

type demoScanStatus struct {
	InstanceID string     `json:"instance_id"`
	State      string     `json:"state"`
	Success    *time.Time `json:"last_success_at,omitempty"`
	Attempt    *time.Time `json:"last_attempt_at,omitempty"`
	ItemCount  int        `json:"item_count"`
}

// Scans use reqRoutingMu, as do scope changes and request intake/approval.
var demoScans = map[string]demoScanStatus{}

// Household grants share the account lock so recording a link can retire its
// corresponding grant atomically. No account or instance grant is written.
var demoHouseholds = map[int]map[string][]string{
	2: {instEmby: {demoEmbyShows}},
}

func demoVideoProvider(kind string) bool {
	return kind == servicePlex || kind == serviceJellyfin || kind == serviceEmby
}

func demoVideoLibraries(kind string) []plexLibrary {
	if kind == servicePlex {
		return plexDemoLibraries
	}
	prefix := "jf"
	if kind == serviceEmby {
		prefix = "emby"
	}
	return []plexLibrary{
		{ID: prefix + "-lib-movies", Name: "Movies", Type: "movies"},
		{ID: prefix + "-lib-shows", Name: "Shows", Type: "tvshows"},
	}
}

func demoValidLibraries(kind string, ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || !slices.ContainsFunc(demoVideoLibraries(kind), func(lib plexLibrary) bool { return lib.ID == id }) {
			return false
		}
		seen[id] = true
	}
	return true
}

func demoScanSelection(inst *DemoInstance) []string {
	if inst.MediaServerConfig != nil && inst.MediaServerConfig.AvailabilityScan != nil && inst.MediaServerConfig.AvailabilityScan.Enabled {
		return inst.MediaServerConfig.AvailabilityScan.LibraryIDs
	}
	return nil
}

func demoAvailabilityConfigChanged(old, next *DemoInstance) {
	if next == nil || !slices.Equal(demoScanSelection(old), demoScanSelection(next)) ||
		old.URL != next.URL || (old.MediaServerConfig != nil && next.MediaServerConfig != nil &&
		old.MediaServerConfig.MachineIdentifier != next.MediaServerConfig.MachineIdentifier) {
		delete(demoScans, old.ID)
	}
	demoAvailabilityChanged()
}

func demoAvailabilityChanged() {
	wsBroadcast("media_availability_changed", map[string]any{})
}

func demoCompletedScan(inst *DemoInstance, now time.Time) demoScanStatus {
	count := 0
	for _, libraryID := range demoScanSelection(inst) {
		for _, item := range demoVideoInventory[inst.ID][libraryID] {
			count += max(1, len(item.episodes))
		}
	}
	return demoScanStatus{InstanceID: inst.ID, State: "idle", Success: &now, Attempt: &now, ItemCount: count}
}

func registerDemoAvailability(r chi.Router) {
	admin := r.With(requireAdmin)
	admin.Get("/admin/media-availability/{instanceID}/libraries", demoScanHandler(true))
	admin.Get("/admin/media-availability/{instanceID}/status", demoScanHandler(false))
	admin.Post("/admin/media-availability/{instanceID}/scan", demoScanHandler(false))
	admin.Get("/admin/users/{userID}/media-availability", demoHouseholdsHandler)
	admin.Put("/admin/users/{userID}/media-availability", demoHouseholdsHandler)
}

func demoScanHandler(libraries bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reqRoutingMu.Lock()
		defer reqRoutingMu.Unlock()
		inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
		if inst == nil || !demoVideoProvider(inst.ServiceType) {
			writeErr(w, http.StatusNotFound, "video server not found")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		switch {
		case r.Method == http.MethodPost:
			if len(demoScanSelection(inst)) == 0 {
				writeErr(w, http.StatusConflict, "availability scanning is disabled")
				return
			}
			status := demoCompletedScan(inst, time.Now().UTC())
			demoScans[inst.ID] = status
			status.State = "running"
			demoAvailabilityChanged()
			writeJSON(w, http.StatusAccepted, status)
		case libraries:
			writeJSON(w, http.StatusOK, map[string]any{"libraries": demoVideoLibraries(inst.ServiceType)})
		default:
			status := demoScans[inst.ID]
			status.InstanceID = inst.ID
			if len(demoScanSelection(inst)) == 0 {
				status.State = "disabled"
			} else if status.State == "" {
				status.State = "idle"
			}
			writeJSON(w, http.StatusOK, status)
		}
	}
}

type demoHouseholdAssociation struct {
	InstanceID string   `json:"instance_id"`
	LibraryIDs []string `json:"library_ids"`
}

func demoHouseholdsHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(chi.URLParam(r, "userID"))
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	u := userByID(id)
	if u == nil {
		writeErr(w, http.StatusNotFound, "user not found")
		return
	}
	instances := instMgmtAll()
	byID := map[string]*DemoInstance{}
	for _, inst := range instances {
		if demoVideoProvider(inst.ServiceType) {
			byID[inst.ID] = inst
		}
	}
	msvMu.Lock()
	defer msvMu.Unlock()
	if r.Method == http.MethodPut {
		var input struct {
			Associations *[]demoHouseholdAssociation `json:"associations"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input) != nil || input.Associations == nil {
			writeErr(w, http.StatusBadRequest, "associations required")
			return
		}
		next := map[string][]string{}
		for _, assoc := range *input.Associations {
			inst := byID[assoc.InstanceID]
			slices.Sort(assoc.LibraryIDs)
			old := demoHouseholds[id][assoc.InstanceID]
			if inst == nil || next[assoc.InstanceID] != nil || len(assoc.LibraryIDs) == 0 ||
				!demoValidLibraries(inst.ServiceType, assoc.LibraryIDs) ||
				(!slices.Equal(old, assoc.LibraryIDs) && !demoLibrarySubset(assoc.LibraryIDs, demoScanSelection(inst))) {
				writeErr(w, http.StatusBadRequest, "choose libraries selected for availability scanning")
				return
			}
			if msvAccounts[msvKey(id, inst.ID)] != nil {
				writeErr(w, http.StatusConflict, "a linked account takes precedence")
				return
			}
			next[inst.ID] = assoc.LibraryIDs
		}
		demoHouseholds[id] = next
		demoAvailabilityChanged()
	}
	associations := []demoHouseholdAssociation{}
	servers := []map[string]any{}
	for _, inst := range instances {
		if byID[inst.ID] == nil {
			continue
		}
		if ids := demoHouseholds[id][inst.ID]; len(ids) > 0 {
			associations = append(associations, demoHouseholdAssociation{inst.ID, ids})
		}
		selected := append([]string{}, demoScanSelection(inst)...)
		servers = append(servers, map[string]any{
			"instance_id": inst.ID, "name": inst.Name, "service_type": inst.ServiceType,
			"enabled": len(selected) > 0, "linked": msvAccounts[msvKey(id, inst.ID)] != nil,
			"library_ids": selected, "libraries": demoVideoLibraries(inst.ServiceType),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"associations": associations, "servers": servers})
}

func demoLibrarySubset(ids, selected []string) bool {
	for _, id := range ids {
		if !slices.Contains(selected, id) {
			return false
		}
	}
	return true
}

type demoMediaCoverage struct {
	Known    bool
	Movie    bool
	Episodes map[int]bool
	Sources  []demoAvailabilitySource
}

type demoAvailabilitySource struct {
	InstanceID  string `json:"instance_id"`
	Name        string `json:"name"`
	ServiceType string `json:"service_type"`
	AccessMode  string `json:"access_mode"`
	State       string `json:"state"`
	Is4K        bool   `json:"is_4k"`
	libraryID   string
}

// Caller holds reqRoutingMu. Absence is meaningful only for scanned,
// accessible libraries of the right type. An accessible but unscanned
// library is unknown even when a different source has positive coverage.
func demoCoverage(u *DemoUser, kind string, id int) demoMediaCoverage {
	out := demoMediaCoverage{Known: true, Episodes: map[int]bool{}, Sources: []demoAvailabilitySource{}}
	if u == nil || !cpAllowsTmdb(u, kind, id) {
		return out
	}
	for _, inst := range instMgmtAll() {
		selected := demoScanSelection(inst)
		if len(selected) == 0 {
			continue
		}
		msvMu.Lock()
		account := msvAccounts[msvKey(u.ID, inst.ID)]
		ids := demoHouseholds[u.ID][inst.ID]
		linked := account != nil
		usable := linked && !account.Disabled && !account.Pending
		msvMu.Unlock()
		mode := "household"
		if linked {
			if !usable || !userAssignedInstance(u, inst.ID) {
				continue
			}
			mode = "linked_account"
			ids = inst.MediaServerConfig.LibraryIDs
			if len(ids) == 0 {
				ids = selected
			}
		}
		for _, lib := range demoVideoLibraries(inst.ServiceType) {
			movie := lib.Type == "movie" || lib.Type == "movies"
			if movie != (kind == mediaTypeMovie) || !slices.Contains(selected, lib.ID) || !slices.Contains(ids, lib.ID) {
				continue
			}
			state := "not_found"
			if demoScans[inst.ID].Success == nil {
				out.Known = false
				state = "unknown"
			} else {
				for _, item := range demoVideoInventory[inst.ID][lib.ID] {
					if item.tmdbID != id {
						continue
					}
					if movie {
						out.Movie, state = true, "available"
					} else {
						for _, episode := range item.episodes {
							out.Episodes[episode] = true
						}
						state = "partial"
					}
				}
			}
			out.Sources = append(out.Sources, demoAvailabilitySource{InstanceID: inst.ID, Name: inst.Name,
				ServiceType: inst.ServiceType, AccessMode: mode, State: state, libraryID: lib.ID})
		}
	}
	return out
}

func (c demoMediaCoverage) view(kind string, id int) map[string]any {
	if len(c.Sources) == 0 {
		return nil
	}
	status, progress := statusUnavailable, 0.0
	var seasons []map[string]any
	if c.Movie {
		status, progress = statusAvailable, 1
	}
	if kind == mediaTypeTV {
		if show, ok := findShow(id); ok {
			files := map[int]int{}
			have, total := 0, 0
			for _, season := range show.Seasons {
				for _, ep := range season.Episodes {
					if c.Episodes[ep.ID] {
						files[season.SeasonNumber]++
						have++
					}
					if demoEpisodeAired(ep, time.Now()) || c.Episodes[ep.ID] {
						total++
					}
				}
			}
			seasons = reqSeasonRows(show, &reqTitleState{SeasonFiles: files}, nil)
			for _, season := range seasons {
				season["status_known"] = c.Known
			}
			if have > 0 {
				status, progress = statusPartial, float64(have)/float64(total)
				if have == total {
					status = statusAvailable
				}
			}
		}
	}
	out := map[string]any{"status": status, "progress": progress, "status_known": c.Known,
		"is_4k": false, "sources": c.Sources}
	if seasons != nil {
		out["seasons"] = seasons
	}
	if !c.Known {
		out["status_unknown_reason"] = "media_library_unavailable"
	}
	return out
}

func demoEpisodeAired(ep DemoEpisode, now time.Time) bool {
	air, err := time.Parse("2006-01-02", ep.AirDate)
	return err == nil && !now.Before(air.AddDate(0, 0, 1))
}
