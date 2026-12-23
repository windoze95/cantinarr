package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var reqTestHub sync.Once

func TestHouseholdRequestRouting(t *testing.T) {
	reqTestHub.Do(wsStartHub)
	reqRoutingTestState(t)
	router := buildRouter()
	token := func(id int) string {
		t.Helper()
		value, err := mintAccessToken(userByID(id), "")
		if err != nil {
			t.Fatal("could not create a local test session:", err)
		}
		return value
	}
	admin, household, kid := token(1), token(2), token(4)
	call := func(who, method, path string, body any, status int, out any) string {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		res := demoTestRequest(t, router, method, path, who, data)
		if res.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		if out != nil && json.Unmarshal(res.Body.Bytes(), out) != nil {
			t.Fatalf("%s %s returned invalid JSON", method, path)
		}
		return res.Body.String()
	}
	get := func(who, path string, out any) string { return call(who, "GET", path, nil, 200, out) }
	put := func(path string, body any) { call(admin, "PUT", path, body, 204, nil) }
	optionsPath := func(mediaType string, id int, instance string) string {
		return fmt.Sprintf("/api/requests/options?media_type=%s&tmdb_id=%d&instance_id=%s", mediaType, id, instance)
	}
	statusPath := func(mediaType string, id int, instance string) string {
		return fmt.Sprintf("/api/requests/%d/status?media_type=%s&instance_id=%s", id, mediaType, instance)
	}
	settingsPath := func(service, instance, suffix string) string {
		return "/api/admin/users/2/request-settings/" + service + "/" + instance + "/" + suffix
	}
	type options struct {
		reqFolderView
		CanSeason    bool                `json:"can_choose_season"`
		CanQuality   bool                `json:"can_choose_quality"`
		TVRestricted bool                `json:"tv_profile_restricted"`
		Profiles     []reqQualityProfile `json:"quality_profiles"`
	}
	type state struct {
		Status  string
		Seasons []struct {
			Number int `json:"season_number"`
			Status string
		}
	}
	expectSeasons := func(path string, expected map[int]string) {
		t.Helper()
		var response state
		get(household, path, &response)
		for _, season := range response.Seasons {
			if want, exists := expected[season.Number]; exists {
				if season.Status != want {
					t.Errorf("season %d on %s: got %s, want %s", season.Number, path, season.Status, want)
				}
				delete(expected, season.Number)
			}
		}
		if len(expected) != 0 {
			t.Fatalf("%s did not return seasons %v", path, expected)
		}
	}
	findKey := func(view reqFolderView, label string) string {
		t.Helper()
		for _, choice := range view.Choices {
			if choice.Label == label {
				return choice.Key
			}
		}
		t.Fatalf("folder %q missing in %v", label, view.Choices)
		return ""
	}
	pending := func(mediaType string, tmdbID int, instance, scope string) string {
		t.Helper()
		var rows []struct {
			ID           int
			TmdbID       int    `json:"tmdb_id"`
			MediaType    string `json:"media_type"`
			InstanceID   string `json:"instance_id"`
			SeasonScope  string `json:"season_scope"`
			TVRestricted bool   `json:"tv_profile_restricted"`
		}
		get(admin, "/api/admin/requests", &rows)
		for _, row := range rows {
			if row.TmdbID == tmdbID && row.MediaType == mediaType && row.InstanceID == instance && row.SeasonScope == scope {
				if instance == instSonarrAnime && !row.TVRestricted {
					t.Error("TV approval card omitted profile restriction")
				}
				return fmt.Sprintf("/api/admin/requests/%d", row.ID)
			}
		}
		t.Fatalf("pending %s %d %s %s is missing", mediaType, tmdbID, instance, scope)
		return ""
	}
	requireText := func(body string, values ...string) {
		t.Helper()
		for _, value := range values {
			if !strings.Contains(body, value) {
				t.Errorf("response lacks %q: %s", value, body)
			}
		}
	}
	type sonarrSeries struct {
		ID, TmdbID, QualityProfileID int
		Path                         string
	}
	type sonarrQueueRow struct {
		arrQueueItem
		Quality json.RawMessage
		Series  sonarrSeries
		Episode struct{ ID, SeriesID, SeasonNumber int }
	}
	sonarrQueue := func(instance string) map[int]sonarrQueueRow {
		t.Helper()
		var page struct {
			TotalRecords int
			Records      []sonarrQueueRow
		}
		get(admin, "/api/instances/"+instance+"/api/v3/queue?pageSize=100", &page)
		if page.Records == nil || page.TotalRecords != len(page.Records) {
			t.Fatalf("incomplete Sonarr queue read for %s: %d of %d rows", instance, len(page.Records), page.TotalRecords)
		}
		rows := make(map[int]sonarrQueueRow, len(page.Records))
		for _, row := range page.Records {
			if _, duplicate := rows[row.ID]; duplicate || row.ID <= 0 {
				t.Fatalf("invalid queue row ID %d on %s", row.ID, instance)
			}
			rows[row.ID] = row
		}
		return rows
	}

	config := get(household, "/api/config", nil)
	requireText(config, `"radarr_request_destinations":true`, `"sonarr_request_destinations":true`)
	requireText(get(household, "/api/search?query=Classic%20Science%20Theater", nil), `"id":90002`, `"name":"Classic Science Theater"`)
	var tv, defaultOnly options
	tvPath := optionsPath("tv", 90002, instSonarrAnime)
	get(household, tvPath, &tv)
	if !tv.Supported || !tv.Applicable || !tv.Choose || !tv.CanSeason || !tv.CanQuality || !tv.TVRestricted ||
		len(tv.Profiles) != 1 || tv.Profiles[0].ID != 2 || tv.InstanceID != instSonarrAnime ||
		!reqValidToken(tv.Revision) || len(tv.Choices) != 3 {
		t.Fatalf("household TV options do not match the picker contract: %+v", tv)
	}
	for _, choice := range tv.Choices {
		if choice.Path != "" {
			t.Errorf("requester option exposes the server path: %+v", choice)
		}
	}
	get(kid, optionsPath("movie", 961, instRadarr), &defaultOnly)
	if defaultOnly.Choose || defaultOnly.CanQuality || len(defaultOnly.Choices) != 0 || defaultOnly.ExistingRevision == "" {
		t.Fatalf("default-only options unexpectedly offer choices: %+v", defaultOnly)
	}
	call(kid, "GET", optionsPath("tv", 90001, instSonarrAnime), nil, 403, nil)
	call(kid, "GET", optionsPath("tv", 90002, instSonarr), nil, 404, nil)
	call(household, "GET", "/api/instances/"+instSonarrAnime+"/api/v3/rootfolder", nil, 403, nil)
	tvProfiles := settingsPath("sonarr", instSonarrAnime, "profiles")
	call(household, "GET", tvProfiles, nil, 403, nil)
	requireText(get(admin, tvProfiles, nil), `"allowed_profile_ids":[2]`)
	var global struct{ Settings reqGlobalSettingsT }
	get(admin, "/api/admin/request-settings", &global)
	changedGlobal := global.Settings
	changedGlobal.AllowSeasonChoice = false
	call(admin, "PUT", "/api/admin/request-settings", changedGlobal, 200, nil)
	var inherited options
	get(household, tvPath, &inherited)
	if inherited.CanSeason {
		t.Fatal("global season setting did not affect options")
	}
	userSettings := "/api/admin/users/2/request-settings"
	requireText(get(admin, userSettings, nil), `"sonarr_profile_restrictions":true`, `"radarr_profile_restrictions":true`)
	overrides := map[string]any{"require_approval": true, "allow_season_choice": true, "allow_quality_choice": true}
	call(admin, "PUT", userSettings, overrides, 200, nil)
	requireText(get(admin, userSettings, nil), `"allow_season_choice":true`, `"allow_quality_choice":true`)
	get(household, tvPath, &inherited)
	if !inherited.CanSeason {
		t.Fatal("per-user season setting did not override the global setting")
	}
	call(admin, "PUT", "/api/admin/request-settings", global.Settings, 200, nil)

	editorPath := settingsPath("sonarr", instSonarrAnime, "destinations")
	var editor reqFolderView
	get(admin, editorPath, &editor)
	chosen := findKey(editor, "tv-anthologies")
	replacement := findKey(editor, "tv-archive")
	defaultPath := "/api/admin/request-settings/sonarr/" + instSonarrAnime + "/destinations"
	var defaults reqFolderView
	get(admin, defaultPath, &defaults)
	setDefault := map[string]any{"policy_revision": defaults.Revision, "default_destination_key": replacement}
	put(defaultPath, setDefault)
	call(admin, "PUT", defaultPath, setDefault, 409, nil)
	requireText(get(admin, defaultPath, nil), `"configured_default"`, `"/tv-archive"`)

	defaultQueueBefore, animeQueueBefore := sonarrQueue(instSonarr), sonarrQueue(instSonarrAnime)
	blockedEpisodes := map[int]bool{}
	for _, row := range defaultQueueBefore {
		if row.DownloadID == arrSReviewedDownload {
			if row.Series.TmdbID != arrSReviewedShow || row.SeriesID != row.Series.ID ||
				row.SeasonNumber != 1 || row.TrackedDownloadState != "importBlocked" || blockedEpisodes[row.EpisodeID] {
				t.Fatalf("unexpected reviewed-import queue fixture: %+v", row)
			}
			blockedEpisodes[row.EpisodeID] = true
		}
	}
	wantBlocked := map[int]bool{}
	for _, id := range arrSReviewedEpisodes {
		wantBlocked[id] = true
	}
	if !maps.Equal(blockedEpisodes, wantBlocked) {
		t.Fatalf("reviewed seed episode IDs = %v, want %v", blockedEpisodes, wantBlocked)
	}
	checkDefaultQueue := func() {
		t.Helper()
		if got := sonarrQueue(instSonarr); !reflect.DeepEqual(got, defaultQueueBefore) {
			t.Fatalf("default Sonarr queue changed during alternate-library request: before=%+v after=%+v", defaultQueueBefore, got)
		}
	}

	tvRequest := map[string]any{"media_type": "tv", "tmdb_id": 90002, "instance_id": instSonarrAnime,
		"request_mode": "library_copy", "seasons": []int{2}, "quality_profile_id": 2,
		"destination_key": chosen, "destination_revision": tv.Revision}
	quotaBefore := get(household, "/api/me/request-quotas", nil)
	requireText(call(household, "POST", "/api/requests", tvRequest, 409, nil), `"code":"destination_changed"`)
	get(household, tvPath, &tv)
	tvRequest["destination_revision"] = tv.Revision
	tvRequest["quality_profile_id"] = 1
	call(household, "POST", "/api/requests", tvRequest, 409, nil)
	tvRequest["quality_profile_id"] = 2
	tvRequest["seasons"] = []int{99}
	call(household, "POST", "/api/requests", tvRequest, 400, nil)
	if quotaAfter := get(household, "/api/me/request-quotas", nil); quotaBefore != quotaAfter {
		t.Fatal("failed validation charged an allowance")
	}
	tvRequest["seasons"] = []int{2}
	requireText(call(household, "POST", "/api/requests", tvRequest, 200, nil), `"status":"pending"`)
	tvDecision := pending("tv", 90002, instSonarrAnime, "[2]")
	tvRequest["destination_key"] = replacement
	call(household, "POST", "/api/requests", tvRequest, 409, nil)
	tvRequest["destination_key"] = chosen
	tvRequest["seasons"] = []int{3}
	call(household, "POST", "/api/requests", tvRequest, 200, nil)
	denyDecision := pending("tv", 90002, instSonarrAnime, "[3]")
	call(admin, "POST", denyDecision+"/deny", map[string]string{"reason": "Season 3 can wait"}, 200, nil)
	tvStatus := statusPath("tv", 90002, instSonarrAnime)
	expectSeasons(tvStatus, map[int]string{1: statusUnavailable, 2: statusPending, 3: statusDenied, 4: statusUnavailable})
	body := get(admin, tvStatus, nil)
	if strings.Contains(body, `"status":"pending"`) || strings.Contains(body, `"status":"denied"`) {
		t.Fatalf("another account's decisions leaked into status: %s", body)
	}
	call(household, "GET", tvDecision+"/destinations", nil, 403, nil)
	var review reqFolderView
	requireText(get(admin, tvDecision+"/destinations", &review), `"path":"/tv-anthologies"`)
	get(admin, editorPath, &editor)
	put(editorPath, map[string]any{"policy_revision": editor.Revision, "destination_scope": "restricted",
		"allow_choice": true, "allowed_destination_keys": []string{replacement}})
	reviewOverride := map[string]string{"destination_key": replacement, "destination_revision": review.Revision}
	requireText(call(admin, "POST", tvDecision+"/approve", reviewOverride, 409, nil), `"code":"destination_changed"`)
	requireText(call(admin, "POST", tvDecision+"/approve", nil, 409, nil), `"code":"destination_unavailable"`)
	requireText(get(admin, tvDecision+"/destinations", &review), `"available":false`, `"destination_blocker"`)
	reviewOverride["destination_revision"] = review.Revision
	put(tvProfiles, map[string][]int{"allowed_profile_ids": {1}})
	call(admin, "POST", tvDecision+"/approve", reviewOverride, 409, nil)
	put(tvProfiles, map[string][]int{"allowed_profile_ids": {2}})

	grantPath := "/api/admin/users/2/instance-grants"
	call(admin, "PUT", grantPath, map[string][]string{"sonarr": {instSonarr}}, 200, nil)
	call(admin, "POST", tvDecision+"/approve", reviewOverride, 403, nil)
	call(household, "GET", tvStatus, nil, 403, nil)
	call(admin, "PUT", grantPath, map[string][]string{"sonarr": {instSonarr, instSonarrAnime}}, 200, nil)
	expectSeasons(tvStatus, map[int]string{1: statusUnavailable, 2: statusPending, 3: statusDenied})
	checkDefaultQueue()
	if got := sonarrQueue(instSonarrAnime); !reflect.DeepEqual(got, animeQueueBefore) {
		t.Fatalf("alternate Sonarr queue changed before approval: before=%+v after=%+v", animeQueueBefore, got)
	}
	requireText(call(admin, "POST", tvDecision+"/approve", reviewOverride, 200, nil), `"status":"requested"`)
	call(admin, "POST", tvDecision+"/approve", reviewOverride, 409, nil)
	expectSeasons(tvStatus, map[int]string{1: statusUnavailable, 2: statusRequested, 3: statusDenied})
	checkDefaultQueue()
	animeQueue := sonarrQueue(instSonarrAnime)
	var job sonarrQueueRow
	for id, row := range animeQueue {
		if _, existed := animeQueueBefore[id]; !existed {
			if job.ID != 0 {
				t.Fatalf("approval added more than one alternate Sonarr job: %+v and %+v", job, row)
			}
			job = row
			delete(animeQueue, id)
		}
	}
	if !reflect.DeepEqual(animeQueue, animeQueueBefore) {
		t.Fatalf("approval changed unrelated alternate Sonarr jobs: before=%+v after=%+v", animeQueueBefore, animeQueue)
	}
	if _, onDefault := defaultQueueBefore[job.ID]; onDefault || job.ID == 0 || job.DownloadID == "" ||
		job.SeriesID <= 0 || job.SeriesID != job.Series.ID || job.Series.TmdbID != 90002 || job.SeasonNumber != 2 ||
		job.EpisodeID <= 0 || job.EpisodeID != job.Episode.ID || job.Episode.SeriesID != job.SeriesID || job.Episode.SeasonNumber != 2 {
		t.Fatalf("expected one new Classic Science Theater season 2 job on alternate Sonarr, got %+v", job)
	}
	var animeSeries []sonarrSeries
	get(admin, "/api/instances/"+instSonarrAnime+"/api/v3/series", &animeSeries)
	if !slices.Contains(animeSeries, sonarrSeries{ID: job.SeriesID, TmdbID: 90002, QualityProfileID: 2, Path: "/tv-archive/Classic Science Theater"}) {
		t.Fatalf("queued series %d did not have the approved alternate Sonarr folder and profile: %+v", job.SeriesID, animeSeries)
	}
	requireText(get(household, "/api/downloads/activity?scope=mine", nil), `"title":"Classic Science Theater"`, `"instance_id":"`+instSonarrAnime+`"`)
	if body := get(kid, "/api/downloads/activity", nil); strings.Contains(body, instSonarrAnime) {
		t.Fatal("non-assigned library leaked into kid downloads")
	}

	var movie options
	get(household, optionsPath("movie", 961, instRadarr4K), &movie)
	movieRequest := map[string]any{"media_type": "movie", "tmdb_id": 961, "instance_id": instRadarr4K, "quality_profile_id": 2,
		"destination_key": findKey(movie.reqFolderView, "movies-4k-restorations"), "destination_revision": movie.Revision}
	call(household, "POST", "/api/requests", movieRequest, 200, nil)
	movieDecision := pending("movie", 961, instRadarr4K, "")
	requireText(call(admin, "POST", movieDecision+"/approve", nil, 200, nil), `"status":"requested"`)
	requireText(get(admin, "/api/instances/"+instRadarr4K+"/api/v3/movie", nil), `"/movies-4k-restorations/The General`, `"qualityProfileId":2`)
	requireText(get(household, statusPath("movie", 961, instRadarr), nil), `"status":"available"`)

	// The library-numbered view shares options/approval but never accepts a
	// destination for a title with an existing native identity.
	nativePath := "/api/requests/tv-library?instance_id=" + instSonarr + "&series_id=5"
	var native struct {
		Revision string
		Status   state
	}
	get(household, nativePath, &native)
	var existing options
	get(household, optionsPath("tv", 90005, instSonarr), &existing)
	if existing.Applicable || !reqValidToken(existing.ExistingRevision) {
		t.Fatalf("missing native-title precondition: %+v", existing)
	}
	nativeRequest := map[string]any{"instance_id": instSonarr, "series_id": 5, "seasons": []int{3}, "revision": "stale"}
	call(household, "POST", "/api/requests/tv-library", nativeRequest, 409, nil)
	nativeRequest["revision"] = native.Revision
	requireText(call(household, "POST", "/api/requests/tv-library", nativeRequest, 200, nil), `"accepted_seasons":[3]`)
	nativeDecision := pending("tv", 90005, instSonarr, "[2]")
	get(household, nativePath, &native)
	if len(native.Status.Seasons) != 2 || native.Status.Seasons[0].Status == statusPending ||
		native.Status.Seasons[1].Number != 3 || native.Status.Seasons[1].Status != statusPending {
		t.Fatalf("native pending overlay did not preserve season numbering: %+v", native.Status)
	}
	call(admin, "POST", nativeDecision+"/deny", nil, 200, nil)
	get(household, nativePath, &native)
	if native.Status.Seasons[0].Status == statusDenied || native.Status.Seasons[1].Status != statusDenied {
		t.Fatalf("native denial was not scoped to season 3: %+v", native.Status)
	}

	sawDownloading := false
	reqWaitForSimulations(t, func() {
		checkDefaultQueue()
		var live state
		get(household, tvStatus, &live)
		if live.Status == statusDownloading {
			sawDownloading = true
			expectSeasons(tvStatus, map[int]string{1: statusUnavailable, 2: statusDownloading, 3: statusDenied})
		}
	})
	if !sawDownloading {
		t.Error("TV download never reported progress")
	}
	checkDefaultQueue()
	if got := sonarrQueue(instSonarrAnime); !reflect.DeepEqual(got, animeQueueBefore) {
		t.Fatalf("completion did not remove only the alternate Sonarr job: before=%+v after=%+v", animeQueueBefore, got)
	}
	expectSeasons(tvStatus, map[int]string{1: statusUnavailable, 2: statusAvailable, 3: statusDenied, 4: statusUnavailable})
	requireText(get(admin, "/api/instances/"+instSonarrAnime+"/api/v3/history", nil), `"eventType":"downloadFolderImported"`, `S02.WEBDL-2160p`)
	requireText(get(admin, "/api/admin/requests/history?media_type=tv&q=Classic", nil),
		`"decision":"approved"`, `"decision":"denied"`, `"original_destination":{"label":"tv-anthologies","path":"/tv-anthologies"}`,
		`"effective_destination":{"label":"tv-archive","path":"/tv-archive"}`)
	history := get(household, "/api/requests", nil)
	requireText(history, `"status":"denied"`, `"status":"available"`)
	if strings.Contains(history, "/tv-archive") {
		t.Fatal("requester history exposed an administrative folder path")
	}
}

func reqWaitForSimulations(t *testing.T, observe func()) {
	t.Helper()
	deadline := time.Now().Add(50 * time.Second)
	for {
		reqRoutingMu.Lock()
		reqMu.Lock()
		active := len(reqActiveSims)
		reqMu.Unlock()
		reqRoutingMu.Unlock()
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("request simulation did not finish")
		}
		if observe != nil {
			observe()
		}
		time.Sleep(time.Second)
	}
}

// This test owns only new requests and native records. Restore the shared
// seed slices, settings and counters so later tests start with the same demo.
func reqRoutingTestState(t *testing.T) {
	t.Helper()
	arrEnsureSeeded()
	rows, next := slices.Clone(reqLog), reqNextID
	states := maps.Clone(reqTitleStates)
	global, overrides := reqGlobal, maps.Clone(reqUserOverrides)
	profiles, folders, defaults := maps.Clone(reqAllowedProfiles), maps.Clone(reqFolderPolicies), maps.Clone(reqFolderDefaults)
	rQueue, sQueue := slices.Clone(arrRQueue), slices.Clone(arrSQueue)
	rHistory, sHistory := slices.Clone(arrRHistory), slices.Clone(arrSHistory)
	movies, series := slices.Clone(arrRMovies), slices.Clone(arrSSeries)
	nextMovie, nextSeries, nextRQueue, nextSQueue, nextHistory := arrRNextMovieID, arrSNextSeriesID, arrRNextQueueID, arrSNextQueueID, arrNextHistoryID
	grants := userInstanceGrants(userByID(2))
	spends := maps.Clone(rqSpends[2])
	approval := userByID(2).RequireApproval
	t.Cleanup(func() {
		reqWaitForSimulations(t, nil)
		reqLog, reqNextID, reqTitleStates = rows, next, states
		reqGlobal, reqUserOverrides = global, overrides
		reqAllowedProfiles, reqFolderPolicies, reqFolderDefaults = profiles, folders, defaults
		arrRQueue, arrSQueue, arrRHistory, arrSHistory = rQueue, sQueue, rHistory, sHistory
		arrRMovies, arrSSeries = movies, series
		arrRNextMovieID, arrSNextSeriesID, arrRNextQueueID, arrSNextQueueID, arrNextHistoryID = nextMovie, nextSeries, nextRQueue, nextSQueue, nextHistory
		setUserInstanceGrants(2, grants)
		withUser(2, func(u *DemoUser) { u.RequireApproval = approval })
		rqSpends[2] = spends
	})
}
