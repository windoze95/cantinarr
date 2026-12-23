package main

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
)

type demoEpisodeIdentity struct {
	ID      int    `json:"tmdb_id"`
	Season  int    `json:"season_number"`
	Episode int    `json:"episode_number"`
	AirDate string `json:"air_date"`
}

type demoRequestScope struct {
	Missing   []demoEpisodeIdentity `json:"missing_episodes"`
	Satisfied []demoEpisodeIdentity `json:"initially_satisfied_episodes"`
}

const demoUnknownAvailability = "Media-server availability could not be verified. Retry, or explicitly request a copy for this library."

func demoEpisodeSelection(id int, seasons []int, pilot bool, now time.Time) []demoEpisodeIdentity {
	out := []demoEpisodeIdentity{}
	show, ok := findShow(id)
	if !ok {
		return out
	}
	for _, season := range show.Seasons {
		if !slices.Contains(seasons, season.SeasonNumber) {
			continue
		}
		for _, ep := range season.Episodes {
			if (!pilot || ep.EpisodeNumber == 1) && demoEpisodeAired(ep, now) {
				out = append(out, demoEpisodeIdentity{ep.ID, season.SeasonNumber, ep.EpisodeNumber, ep.AirDate})
			}
		}
	}
	return out
}

func demoNativeEpisodeFiles(id int, instanceID string) map[int]bool {
	out := map[int]bool{}
	arrMu.Lock()
	defer arrMu.Unlock()
	if series := arrRequestSeriesLocked(id, instanceID); series != nil {
		for id := range series.Files {
			out[id] = true
		}
	}
	return out
}

func demoEvidenceSources(coverage demoMediaCoverage) []string {
	out := []string{}
	for _, source := range coverage.Sources {
		out = append(out, source.InstanceID+"|"+source.AccessMode+"|"+source.libraryID)
	}
	slices.Sort(out)
	return out
}

// Call under reqRoutingMu, shared by preview, intake and scope changes.
func demoPrepareRequest(w http.ResponseWriter, u *DemoUser, row *reqLogRow, seasons []int, explicitMissing bool) (bool, bool) {
	if row.RequestMode != "missing" {
		return true, false
	}
	coverage := demoCoverage(u, row.MediaType, row.TmdbID)
	if !explicitMissing && !row.Pilot && len(coverage.Sources) == 0 {
		// No configured coverage for this requester: keep ordinary arr routing.
		return true, false
	}
	if !coverage.Known && !coverage.Movie {
		writeErr(w, http.StatusServiceUnavailable, demoUnknownAvailability)
		return false, false
	}
	row.EvidenceSources = demoEvidenceSources(coverage)
	if row.MediaType == mediaTypeMovie {
		return true, coverage.Movie
	}
	if !demoVerifiedTVMatch(row.TmdbID, seasons) {
		writeErr(w, http.StatusConflict, "the selected seasons need a verified TV match")
		return false, false
	}
	files := demoNativeEpisodeFiles(row.TmdbID, row.InstanceID)
	row.EpisodeScope = &demoRequestScope{Missing: []demoEpisodeIdentity{}, Satisfied: []demoEpisodeIdentity{}}
	for _, ep := range demoEpisodeSelection(row.TmdbID, seasons, row.Pilot, time.Now()) {
		if coverage.Episodes[ep.ID] || files[ep.ID] {
			row.EpisodeScope.Satisfied = append(row.EpisodeScope.Satisfied, ep)
		} else {
			row.EpisodeScope.Missing = append(row.EpisodeScope.Missing, ep)
		}
	}
	if explicitMissing && !row.Pilot {
		row.Follow = "active"
	}
	if row.Follow != "" || len(row.EpisodeScope.Missing) != 0 {
		return true, false
	}
	// The receipt covers aired episodes only. A mapped season still in
	// progress is not fully available just because its aired subset is.
	expected := 1
	if !row.Pilot {
		expected = 0
		show, _ := findShow(row.TmdbID) // verified above
		for _, season := range show.Seasons {
			if slices.Contains(seasons, season.SeasonNumber) {
				expected += season.EpisodeCount
			}
		}
	}
	return true, expected > 0 && len(row.EpisodeScope.Satisfied) == expected
}

func demoVerifiedTVMatch(id int, seasons []int) bool {
	show, ok := findShow(id)
	if !ok || len(seasons) == 0 {
		return false
	}
	tvmMu.Lock()
	defer tvmMu.Unlock()
	match := tvmResolve(id)
	if match == nil || match.State != "resolved" || match.TvdbID != show.TvdbID {
		return false
	}
	seen := map[int]bool{}
	for _, season := range seasons {
		native := match.SeasonMap[season]
		if native <= 0 || seen[native] {
			return false
		}
		seen[native] = true
	}
	return true
}

func demoSameReceipt(a, b reqLogRow) bool {
	if a.Pilot != b.Pilot || a.Follow != b.Follow || !slices.Equal(a.EvidenceSources, b.EvidenceSources) {
		return false
	}
	if a.EpisodeScope == nil || b.EpisodeScope == nil {
		return a.EpisodeScope == b.EpisodeScope
	}
	return slices.Equal(a.EpisodeScope.Missing, b.EpisodeScope.Missing) &&
		slices.Equal(a.EpisodeScope.Satisfied, b.EpisodeScope.Satisfied)
}

func demoReviewCoverage(w http.ResponseWriter, row reqLogRow) (ok, alreadyAvailable bool) {
	if row.RequestMode != "missing" {
		return true, false
	}
	coverage := demoCoverage(userByID(row.UserID), row.MediaType, row.TmdbID)
	if (!coverage.Known && !coverage.Movie) || !slices.Equal(row.EvidenceSources, demoEvidenceSources(coverage)) {
		writeErr(w, http.StatusServiceUnavailable, demoUnknownAvailability)
		return false, false
	}
	if row.EpisodeScope != nil {
		files := demoNativeEpisodeFiles(row.TmdbID, row.InstanceID)
		for _, ep := range row.EpisodeScope.Satisfied {
			if !coverage.Episodes[ep.ID] && !files[ep.ID] {
				writeErr(w, http.StatusConflict, "episode coverage changed; review a new request")
				return false, false
			}
		}
	}
	return true, coverage.Movie
}

func demoWritePreview(w http.ResponseWriter, u *DemoUser, row reqLogRow, seasons []int, noWork bool) {
	units := max(1, len(seasons))
	if noWork {
		units = 0
	}
	out := rqPreviewView(u, rqKey{MediaType: row.MediaType}, units, seasons)
	out["request_mode"] = row.RequestMode
	if row.EpisodeScope != nil {
		out["request_scope"] = row.EpisodeScope
	}
	writeJSON(w, http.StatusOK, out)
}

func demoFollowView(row reqLogRow) map[string]any {
	return map[string]any{
		"request_id": row.ID, "state": row.Follow, "source_seasons": reqRowSeasons(&row),
		"message": row.FollowMessage, "can_stop": row.Follow == "active" || row.Follow == "paused",
	}
}

func demoStopFollow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "requestID"), 10, 64)
	u := userFrom(r)
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	reqMu.Lock()
	for _, row := range reqLog {
		if row.ID != id || row.UserID != u.ID || row.Follow == "" || row.Status == statusPending ||
			row.Status == statusDenied || !cpAllowsTmdb(userByID(u.ID), mediaTypeTV, row.TmdbID) {
			continue
		}
		row.Follow = "stopped"
		row.FollowMessage = "Following stopped. Existing Sonarr work is unchanged."
		out := demoFollowView(*row)
		update := map[string]any{"request_id": id, "delivery_state": "follow_stopped", "media_type": mediaTypeTV,
			"instance_id": row.InstanceID, "tmdb_id": row.TmdbID, "title": row.Title}
		reqMu.Unlock()
		wsToUser(u.ID, "request_updated", update)
		wsToUser(u.ID, "media_availability_changed", map[string]any{})
		writeJSON(w, http.StatusOK, out)
		return
	}
	reqMu.Unlock()
	writeErr(w, http.StatusNotFound, "TV follow not found")
}

func demoWriteFollowing(out map[string]any, rows []reqLogRow) {
	following := []map[string]any{}
	for _, row := range rows {
		if row.Follow != "" && row.Status != statusPending && row.Status != statusDenied {
			following = append(following, demoFollowView(row))
		}
	}
	if len(following) != 0 {
		out["following"] = following
	}
}

// Only newly aired catalog identities in saved seasons are eligible. State
// and dispatch share reqRoutingMu, so stopping cannot race a new submission.
func demoSweepFollows(now time.Time) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	reqMu.Lock()
	rows := []reqLogRow{}
	for _, row := range reqLog {
		if row.Follow == "active" && row.Status != statusPending && row.Status != statusDenied {
			rows = append(rows, *row)
		}
	}
	reqMu.Unlock()
	for _, row := range rows {
		u := userByID(row.UserID)
		inst := instMgmtResolve(row.InstanceID)
		if inst == nil || !userAssignedInstance(u, row.InstanceID) || !cpAllowsTmdb(u, mediaTypeTV, row.TmdbID) ||
			inst.RequestGeneration != row.Folder.Generation || reqTVMatchRevision(row.TmdbID) != row.Folder.MatchRevision {
			demoPauseFollow(row, "Library access or the TV match changed.")
			continue
		}
		profiles := reqAllowedProfiles[reqLibraryUser{row.UserID, row.InstanceID}]
		_, nativeProfile := arrRequestTitle(row.TmdbID, mediaTypeTV, row.InstanceID)
		if (nativeProfile != 0 && nativeProfile != row.QualityProfileID) ||
			(len(profiles) > 0 && !slices.Contains(profiles, row.QualityProfileID)) ||
			(row.Folder.Effective != "" && !slices.Contains(reqLoadFolders(inst, row.UserID).eligible(), row.Folder.Effective)) {
			demoPauseFollow(row, "The selected profile or folder is no longer available.")
			continue
		}
		coverage := demoCoverage(u, mediaTypeTV, row.TmdbID)
		if !slices.Equal(row.EvidenceSources, demoEvidenceSources(coverage)) {
			demoPauseFollow(row, "Media library access changed.")
			continue
		}
		if !coverage.Known {
			continue
		}
		seasons := reqRowSeasons(&row)
		files := demoNativeEpisodeFiles(row.TmdbID, row.InstanceID)
		episodes := map[int]bool{}
		seen := slices.Clone(row.FollowSeen)
		for _, ep := range demoEpisodeSelection(row.TmdbID, seasons, false, now) {
			// The immutable initial receipt is never replayed by a follow.
			if episodeInScope(ep.ID, row.EpisodeScope) || slices.Contains(row.FollowSeen, ep.ID) {
				continue
			}
			seen = append(seen, ep.ID)
			if !coverage.Episodes[ep.ID] && !files[ep.ID] {
				episodes[ep.ID] = true
			}
		}
		if len(seen) == len(row.FollowSeen) {
			continue
		}
		reqMu.Lock()
		for _, saved := range reqLog {
			if saved.ID == row.ID {
				saved.FollowSeen = seen
				break
			}
		}
		reqMu.Unlock()
		if len(episodes) > 0 {
			reqKickEpisodes(row, seasons, episodes, true)
		}
	}
}

func episodeInScope(id int, scope *demoRequestScope) bool {
	contains := func(ep demoEpisodeIdentity) bool { return ep.ID == id }
	return scope != nil && (slices.ContainsFunc(scope.Missing, contains) || slices.ContainsFunc(scope.Satisfied, contains))
}

func demoPauseFollow(row reqLogRow, message string) {
	reqMu.Lock()
	for _, saved := range reqLog {
		if saved.ID == row.ID {
			saved.Follow, saved.FollowMessage = "paused", message
			break
		}
	}
	reqMu.Unlock()
	wsToUser(row.UserID, "media_availability_changed", map[string]any{})
}
