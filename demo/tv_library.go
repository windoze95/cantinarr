package main

// Native TV-library navigation keeps Sonarr's series/season identity separate
// from TMDB identity. The seeded anthology demonstrates the split-season case:
// catalog season 2 is Sonarr season 3.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
)

func arrSNativeSeasonNumber(st *arrSonarrSeries, source int) int {
	if st != nil && st.TmdbID == 90005 && source == 2 {
		return 3
	}
	return source
}

func reqTVMatchRevision(tmdbID int) string {
	tvmMu.Lock()
	defer tvmMu.Unlock()
	match := tvmResolve(tmdbID)
	if match == nil {
		return ""
	}
	return reqRevision("tv-match", tvmRevision(match), match.State, match.SeriesID, match.SeasonMap)
}

func tvLibraryRevision(inst *DemoInstance, seriesID int, match *tvmMatch) string {
	return reqRevision("tv-library", inst.ID, inst.RequestGeneration, seriesID, tvmRevision(match), match.State, match.SeasonMap)
}

func tvLibraryGetHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	arrEnsureSeeded()
	instanceID := strings.TrimSpace(r.URL.Query().Get("instance_id"))
	seriesID, err := strconv.Atoi(r.URL.Query().Get("series_id"))
	if err != nil || seriesID <= 0 || instanceID == "" {
		writeErr(w, http.StatusBadRequest, "instance_id and a positive series_id are required")
		return
	}
	inst := instanceByID(instanceID)
	if inst == nil || inst.ServiceType != serviceSonarr {
		writeErr(w, http.StatusBadRequest, "invalid sonarr instance")
		return
	}
	if !userCanSeeInstance(u, instanceID) {
		writeErr(w, http.StatusForbidden, "sonarr instance is not available to you")
		return
	}
	arrMu.Lock()
	st := arrSSeriesByIDLocked(seriesID)
	var tmdbID int
	if st != nil && st.InstanceID == instanceID {
		tmdbID = st.TmdbID
	}
	arrMu.Unlock()
	if tmdbID == 0 {
		writeErr(w, http.StatusNotFound, "title not available")
		return
	}
	if !cpAllowsTmdb(u, mediaTypeTV, tmdbID) {
		writeErr(w, http.StatusNotFound, "title not available")
		return
	}

	tvmMu.Lock()
	match := tvmResolve(tmdbID)
	corrected := match != nil && match.Provenance != "default"
	if !corrected {
		tvmMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"instance_id": instanceID, "series_id": seriesID, "tmdb_id": tmdbID,
		})
		return
	}
	matchView := tvmMatchView(match)
	matchView["series_id"] = seriesID
	revision := tvLibraryRevision(inst, seriesID, match)
	seasonMap := map[int]int{}
	for source, target := range match.SeasonMap {
		seasonMap[source] = target
	}
	tvmMu.Unlock()

	show, ok := findShow(tmdbID)
	if !ok {
		writeErr(w, http.StatusNotFound, "title not available")
		return
	}
	seasonBySource := map[int]DemoSeason{}
	for _, season := range show.Seasons {
		seasonBySource[season.SeasonNumber] = season
	}
	targets := make([]int, 0, len(seasonMap))
	for _, target := range seasonMap {
		targets = append(targets, target)
	}
	sort.Ints(targets)
	seasons := make([]map[string]any, 0, len(targets))
	statuses := make([]map[string]any, 0, len(targets))
	bySource := map[int]map[string]any{}
	live := reqLibraryStatus(u.ID, tmdbID, mediaTypeTV, instanceID)
	for _, row := range live["seasons"].([]map[string]any) {
		bySource[row["season_number"].(int)] = row
	}
	for _, target := range targets {
		source := 0
		for candidate, mapped := range seasonMap {
			if mapped == target {
				source = candidate
				break
			}
		}
		season, found := seasonBySource[source]
		if !found {
			statuses = append(statuses, map[string]any{
				"season_number": target, "status": statusUnavailable, "progress": 0,
				"status_known": true, "request_blocked_reason": "tv_seasons_unmapped",
				"request_blocked_message": "This season needs a TV match before it can be requested.",
			})
			continue
		}
		seasons = append(seasons, map[string]any{
			"id": tmdbID*10 + target, "season_number": target,
			"name": "Season " + strconv.Itoa(target), "episode_count": season.EpisodeCount,
			"air_date": season.AirDate, "poster_path": season.PosterPath,
		})
		row := bySource[source]
		row["season_number"] = target
		statuses = append(statuses, row)
	}
	overall := statusUnavailable
	if len(statuses) > 0 {
		overall, _ = statuses[0]["status"].(string)
		for _, row := range statuses[1:] {
			if row["status"] != overall {
				overall = statusPartial
				break
			}
		}
	}
	detail := map[string]any{
		"id": 0, "name": show.Name, "tagline": show.Tagline, "overview": show.Overview,
		"poster_path": show.PosterPath, "backdrop_path": show.BackdropPath,
		"vote_average": show.VoteAverage, "first_air_date": show.FirstAirDate,
		"status": show.Status, "number_of_seasons": len(seasons), "seasons": seasons,
		"genres": discGenreObjs(show.Genres), "credits": map[string]any{"cast": []any{}, "crew": []any{}},
		"external_ids": map[string]any{"tvdb_id": show.TvdbID, "imdb_id": nil},
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance_id": instanceID, "series_id": seriesID, "detail": detail,
		"matches": []any{matchView}, "revision": revision,
		"status": map[string]any{"status": overall, "status_known": true, "seasons": statuses},
	})
}

func tvLibraryCreateHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	u := userFrom(r)
	arrEnsureSeeded()
	var body struct {
		InstanceID       string `json:"instance_id"`
		SeriesID         int    `json:"series_id"`
		Revision         string `json:"revision"`
		Seasons          []int  `json:"seasons"`
		SeasonScope      string `json:"season_scope"`
		QualityProfileID int    `json:"quality_profile_id"`
	}
	if !reqDecodeRouting(http.MaxBytesReader(w, r.Body, 64<<10), &body, "native", false) ||
		body.InstanceID == "" || body.SeriesID <= 0 || body.Revision == "" {
		writeErr(w, http.StatusBadRequest, "invalid TV library request")
		return
	}
	if _, status, message := reqResolveArrInstance(u, mediaTypeTV, body.InstanceID); message != "" {
		writeErr(w, status, message)
		return
	}
	inst := instanceByID(body.InstanceID)
	if inst == nil {
		reqFolderChanged.write(w)
		return
	}
	arrMu.Lock()
	st := arrSSeriesByIDLocked(body.SeriesID)
	tmdbID := 0
	if st != nil && st.InstanceID == body.InstanceID {
		tmdbID = st.TmdbID
	}
	arrMu.Unlock()
	if tmdbID == 0 || !cpAllowsTmdb(u, mediaTypeTV, tmdbID) {
		writeErr(w, http.StatusNotFound, "title not available")
		return
	}
	tvmMu.Lock()
	match := tvmResolve(tmdbID)
	wantRevision := ""
	matchRevision := ""
	seasonMap := map[int]int{}
	if match != nil && match.State == "resolved" {
		wantRevision = tvLibraryRevision(inst, body.SeriesID, match)
		matchRevision = reqRevision("tv-match", tvmRevision(match), match.State, match.SeriesID, match.SeasonMap)
		for source, target := range match.SeasonMap {
			seasonMap[source] = target
		}
	}
	tvmMu.Unlock()
	if wantRevision == "" || body.Revision != wantRevision || len(seasonMap) == 0 {
		writeErr(w, http.StatusConflict, "TV matching changed. Refresh this title and try again.")
		return
	}
	policy := reqEffectivePolicy(userByID(u.ID))
	scope := policy.DefaultSeasonScope
	var targets []int
	if policy.AllowSeasonChoice {
		targets = append([]int{}, body.Seasons...)
		if reqValidCoarseScope(body.SeasonScope) {
			scope = body.SeasonScope
		}
	}
	// Only a coarse pilot selection is episode-level. After mapping, both
	// that and an explicit first season carry the same source season list.
	pilot := len(targets) == 0 && scope == "pilot"
	if len(targets) == 0 {
		for _, target := range seasonMap {
			targets = append(targets, target)
		}
		sort.Ints(targets)
		if scope == "first" || scope == "pilot" {
			targets = targets[:1]
		} else if scope == "latest" {
			targets = targets[len(targets)-1:]
		}
	}
	slices.Sort(targets)
	targets = slices.Compact(targets)
	sources := make([]int, 0, len(targets))
	for _, target := range targets {
		found := false
		for source, mapped := range seasonMap {
			if mapped == target {
				sources = append(sources, source)
				found = true
				break
			}
		}
		if !found {
			writeErr(w, http.StatusBadRequest, "This season needs a TV match before it can be requested.")
			return
		}
	}
	request := reqCreateBody{TmdbID: tmdbID, MediaType: mediaTypeTV,
		InstanceID: body.InstanceID, Seasons: sources, nativePilot: pilot,
		QualityProfileID: body.QualityProfileID, nativeSeriesID: body.SeriesID, matchRevision: matchRevision}
	if pilot {
		request.RequestMode = "missing"
	}
	recorder := httptest.NewRecorder()
	reqCreateMovieTVLocked(recorder, u, &request)
	if recorder.Code < 200 || recorder.Code >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
		return
	}
	var created struct{ Status string }
	_ = json.Unmarshal(recorder.Body.Bytes(), &created)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "status": created.Status, "accepted_seasons": targets, "skipped_seasons": []int{},
	})
}
