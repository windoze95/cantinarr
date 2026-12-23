package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPlayableAvailabilityAndRequests(t *testing.T) {
	reqTestHub.Do(wsStartHub)
	reqRoutingTestState(t)
	// This path intentionally imports into the preexisting Sonarr series.
	arrMu.Lock()
	seedSeries := arrSSeriesByIDLocked(5)
	seedFiles := maps.Clone(seedSeries.Files)
	seedMonitored := maps.Clone(seedSeries.EpMonitored)
	arrMu.Unlock()
	oldScan := demoScans[instEmby]
	oldHousehold := demoHouseholds[2]
	oldConfig := instMgmtResolve(instEmby).MediaServerConfig
	oldAccounts := maps.Clone(msvAccounts)
	oldUsers, nextUser := maps.Clone(demoUsers), demoNextUserID
	savedRequester := *oldUsers[2]
	savedRequester.InstanceGrants = userInstanceGrants(userByID(2))
	oldUsers[2] = &savedRequester
	oldTokens := maps.Clone(demoConnectTokens)
	t.Cleanup(func() {
		reqWaitForSimulations(t, nil)
		arrMu.Lock()
		seedSeries.Files, seedSeries.EpMonitored = seedFiles, seedMonitored
		arrMu.Unlock()
		demoScans[instEmby], demoHouseholds[2] = oldScan, oldHousehold
		instMgmtWith(instEmby, func(inst *DemoInstance) { inst.MediaServerConfig = oldConfig })
		msvAccounts = oldAccounts
		stateMu.Lock()
		demoUsers, demoNextUserID, demoConnectTokens = oldUsers, nextUser, oldTokens
		stateMu.Unlock()
	})

	router := buildRouter()
	watcher := &wsClient{userID: 2, send: make(chan []byte, 128)}
	demoWSHub.register <- watcher
	t.Cleanup(func() { demoWSHub.unregister <- watcher })
	expectEvent := func(event string) {
		t.Helper()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		for {
			select {
			case frame := <-watcher.send:
				if strings.Contains(string(frame), `"type":"`+event+`"`) {
					return
				}
			case <-timer.C:
				t.Fatalf("expected %s event", event)
			}
		}
	}
	call := func(id int, method, path, body string, want int, contains ...string) string {
		t.Helper()
		token, err := mintAccessToken(userByID(id), "")
		if err != nil {
			t.Fatal("could not mint test session")
		}
		result := demoTestRequest(t, router, method, path, token, []byte(body))
		raw := result.Body.String()
		if result.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, result.Code, want)
		}
		for _, value := range contains {
			if !strings.Contains(raw, value) {
				t.Fatalf("%s %s: missing %q", method, path, value)
			}
		}
		return raw
	}
	status := fmt.Sprintf("/api/requests/%d/status?media_type=tv&instance_id=%s", demoPlayableShow, instSonarr)
	adminScan := "/api/admin/media-availability/" + instEmby
	household := "/api/admin/users/2/media-availability"
	conf := `/api/instances/` + instEmby
	association := `{"associations":[{"instance_id":"` + instEmby + `","library_ids":["emby-lib-shows"]}]}`
	revoke := `{"associations":[]}`
	show := `/api/media/tv/90005?metadata_language=fr-CA`
	call(2, http.MethodGet, `/api/config`, "", 200, `"media_library_availability":true`, `"metadata_language_tags":true`)
	call(1, http.MethodGet, adminScan+"/status", "", 200, `"last_success_at"`, `"item_count":2`)
	call(2, http.MethodGet, status, "", 200, `"availability":{"is_4k":false`, `"access_mode":"household"`, `"episode_file_count":2`)
	if raw := call(4, http.MethodGet, status, "", 200); strings.Contains(raw, `"availability"`) {
		t.Fatal("child status exposed restricted availability")
	}
	if raw := call(1, http.MethodGet, status, "", 200); strings.Contains(raw, `"access_mode":"household"`) {
		t.Fatal("another user's playable source leaked")
	}
	call(2, http.MethodGet, adminScan+"/libraries", "", 403)
	call(2, http.MethodPut, household, revoke, 403)
	call(1, http.MethodGet, adminScan+"/libraries", "", 200, `"emby-lib-shows"`, `"emby-lib-movies"`)
	call(1, http.MethodPut, household, revoke, 200, `"associations":[]`)
	expectEvent("media_availability_changed")
	if raw := call(2, http.MethodGet, status, "", 200); strings.Contains(raw, `"availability"`) {
		t.Fatal("revoked availability still rendered")
	}
	call(1, http.MethodPut, conf, `{"name":"Emby","url":"http://emby:8096","media_server_config":{"public_address":"https://emby.demo.example","availability_scan":{"enabled":true,"library_ids":["emby-lib-movies","emby-lib-shows"]}}}`, 200, `"availability_scan"`)
	call(1, http.MethodGet, adminScan+"/status", "", 200, `"item_count":0`)
	call(1, http.MethodPut, household, association, 200, `"library_ids":["emby-lib-shows"]`)
	call(2, http.MethodGet, status, "", 200, `"status_unknown_reason":"media_library_unavailable"`)
	missing := `{"media_type":"tv","tmdb_id":90005,"instance_id":"` + instSonarr + `","request_mode":"missing","seasons":[1,2]}`
	call(2, http.MethodPost, `/api/requests/preview`, missing, 503)
	call(1, http.MethodPost, adminScan+"/scan", "", 202, `"state":"running"`)
	call(1, http.MethodGet, adminScan+"/status", "", 200, `"last_success_at"`, `"item_count":3`)
	call(2, http.MethodGet, status, "", 200, `"access_mode":"household"`, `"status":"partial"`)
	both := `{"associations":[{"instance_id":"` + instEmby + `","library_ids":["emby-lib-movies","emby-lib-shows"]}]}`
	call(1, http.MethodPut, household, both, 200)
	call(2, http.MethodGet, "/api/requests/3085/status?media_type=movie", "", 200, `"access_mode":"household"`)
	call(2, http.MethodPost, "/api/requests", `{"media_type":"movie","tmdb_id":3085,"request_mode":"missing"}`, 200, `"status":"available"`)
	call(1, http.MethodPut, household, association, 200)
	call(2, http.MethodGet, show, "", 200, `"name":"Contes du domaine public"`, `"source_name":"Tales from the Public Domain"`)
	call(2, http.MethodGet, `/api/search?query=Tales%20from%20the%20Public%20Domain&metadata_language=fr`, "", 200, `"name":"Contes du domaine public"`)

	quota := func() string {
		var view struct{ Allowances json.RawMessage }
		if json.Unmarshal([]byte(call(2, http.MethodGet, "/api/me/request-quotas", "", 200)), &view) != nil {
			t.Fatal("invalid allowance view")
		}
		return string(view.Allowances)
	}
	beforePreview := quota()
	var preview struct {
		Scope demoRequestScope `json:"request_scope"`
	}
	raw := call(2, http.MethodPost, `/api/requests/preview`, missing, 200, `"fits":true`)
	if json.Unmarshal([]byte(raw), &preview) != nil ||
		!slices.ContainsFunc(preview.Scope.Missing, func(ep demoEpisodeIdentity) bool { return ep.ID == 90005102 }) ||
		slices.ContainsFunc(preview.Scope.Missing, func(ep demoEpisodeIdentity) bool { return ep.ID == 90005103 }) ||
		!slices.ContainsFunc(preview.Scope.Satisfied, func(ep demoEpisodeIdentity) bool { return ep.ID == 90005103 }) {
		t.Fatalf("preview did not separate missing and owned episodes: %+v", preview.Scope)
	}
	if beforePreview != quota() {
		t.Fatal("preview charged an allowance")
	}
	requestID := reqNextID
	call(2, http.MethodPost, `/api/requests`, missing, 200, `"status":"pending"`, `"request_scope"`)
	call(1, http.MethodGet, `/api/admin/requests`, "", 200, `"initially_satisfied_episodes"`, `"request_mode":"missing"`)
	approval := fmt.Sprintf("/api/admin/requests/%d/approve", requestID)
	call(1, http.MethodPost, approval, `{"seasons":[1]}`, 409)
	call(1, http.MethodPut, household, revoke, 200)
	call(1, http.MethodPost, approval, "", 503)
	call(1, http.MethodPut, household, association, 200)
	call(1, http.MethodPost, approval, "", 200, `"state":"active"`)

	queued := func(instanceID string) []int {
		arrMu.Lock()
		defer arrMu.Unlock()
		series := arrRequestSeriesLocked(demoPlayableShow, instanceID)
		out := []int{}
		for _, item := range arrSQueue {
			if series != nil && item.SeriesID == series.ID {
				out = append(out, item.EpisodeID)
			}
		}
		return out
	}
	if got := queued(instSonarr); !slices.Equal(got, []int{90005102, 90005104}) {
		t.Fatalf("missing-only queued %v; want only S01E02 and S01E04", got)
	}
	demoSweepFollows(discToday.AddDate(0, 0, 8))
	if got := queued(instSonarr); !slices.Contains(got, 90005206) || slices.Contains(got, 90005103) {
		t.Fatalf("follow did not enqueue only newly aired, uncovered episodes: %v", got)
	}
	stop := fmt.Sprintf("/api/requests/%d/follow/stop", requestID)
	call(1, http.MethodPost, stop, "", 404)
	wsToUser(2, "test_refresh_barrier", nil)
	expectEvent("test_refresh_barrier")
	call(2, http.MethodPost, stop, "", 200, `"state":"stopped"`, `"can_stop":false`)
	expectEvent("media_availability_changed")
	before := queued(instSonarr)
	demoSweepFollows(discToday.AddDate(0, 0, 35))
	if after := queued(instSonarr); !slices.Equal(before, after) {
		t.Fatalf("stopped follow dispatched new work: before %v, after %v", before, after)
	}
	call(2, http.MethodGet, status, "", 200, `"state":"stopped"`)
	call(1, http.MethodGet, `/api/admin/requests/history?media_type=tv`, "", 200, `"initially_satisfied_episodes"`)

	// Copy/pilot on an explicitly selected sibling destination can request
	// S01E01 even though the household already owns it.
	copyRequest := `{"media_type":"tv","tmdb_id":90005,"instance_id":"` + instSonarrAnime + `","request_mode":"library_copy","season_scope":"pilot","quality_profile_id":2}`
	call(2, http.MethodPost, "/api/requests/preview", strings.Replace(copyRequest, `"quality_profile_id":2`, `"quality_profile_id":1`, 1), 409)
	call(4, http.MethodPost, "/api/requests", missing, 404)
	copyID := reqNextID
	call(2, http.MethodPost, "/api/requests", copyRequest, 200, `"request_mode":"library_copy"`)
	copyApproval := fmt.Sprintf("/api/admin/requests/%d/approve", copyID)
	call(1, http.MethodPost, copyApproval, `{"season_scope":"all"}`, 409)
	call(1, http.MethodPost, copyApproval, "", 200, `"request_mode":"library_copy"`)
	if got := queued(instSonarrAnime); !slices.Equal(got, []int{90005101}) {
		t.Fatalf("pinned pilot copy queued %v", got)
	}

	importPath := `/api/admin/media-servers/` + instEmby + `/import`
	call(1, http.MethodPost, importPath, `{"remote_user_ids":["emby-2","emby-3","emby-3"],"server_url":"http://demo.invalid"}`, 200,
		`"error":"username_conflict"`, `"created":true`, `"linked":true`, `"origin_source":"app"`, `server=http%3A%2F%2Fdemo.invalid`)
	linkPath := `/api/admin/users/2/media-servers/` + instEmby + `/account`
	call(1, http.MethodPut, linkPath, `{"remote_user_id":"emby-2"}`, 200, `"manage_access":false`)
	call(1, http.MethodGet, household, "", 200, `"associations":[]`)
	call(2, http.MethodGet, status, "", 200, `"access_mode":"linked_account"`)
	call(1, http.MethodPut, household, association, 409)
	call(1, http.MethodDelete, linkPath, "", 204)
	if raw := call(2, http.MethodGet, status, "", 200); strings.Contains(raw, `"availability"`) {
		t.Fatal("unlink restored retired household access")
	}
	call(1, http.MethodPut, household, association, 200)

	reqWaitForSimulations(t, nil)
	files := demoNativeEpisodeFiles(demoPlayableShow, instSonarrAnime)
	if len(files) != 1 || !files[90005101] {
		t.Fatalf("pilot import broadened: %v", files)
	}
	files = demoNativeEpisodeFiles(demoPlayableShow, instSonarr)
	if files[90005103] || !files[90005102] || !files[90005104] || !files[90005206] {
		t.Fatalf("missing-only import did not preserve the exact plan")
	}
}

func TestNativeSeasonDefaultsToMissingWithoutFollowing(t *testing.T) {
	reqTestHub.Do(wsStartHub)
	reqRoutingTestState(t)
	series := arrSSeriesByIDLocked(5)
	files, episodes, seasons := series.Files, series.EpMonitored, series.SeasonMonitored
	series.Files, series.EpMonitored, series.SeasonMonitored = maps.Clone(files), maps.Clone(episodes), maps.Clone(seasons)
	t.Cleanup(func() {
		reqWaitForSimulations(t, nil)
		series.Files, series.EpMonitored, series.SeasonMonitored = files, episodes, seasons
	})
	router := buildRouter()
	call := func(uid int, method, path, body string, out any) {
		t.Helper()
		token, err := mintAccessToken(userByID(uid), "")
		if err != nil {
			t.Fatal("could not mint test session")
		}
		res := demoTestRequest(t, router, method, path, token, []byte(body))
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), out) != nil {
			t.Fatalf("%s %s: got %d, want 200 and JSON", method, path, res.Code)
		}
	}
	checkFiles := func(want []int) {
		t.Helper()
		var rows []struct {
			EpisodeNumber int
			HasFile       bool
		}
		call(1, "GET", "/api/instances/"+instSonarr+"/api/v3/episode?seriesId=5&seasonNumber=1", "", &rows)
		var got []int
		for _, row := range rows {
			if row.HasFile {
				got = append(got, row.EpisodeNumber)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("Sonarr S01 files = %v, want %v", got, want)
		}
	}
	checkFiles([]int{1, 5, 6, 7, 8})
	const native = "/api/requests/tv-library"
	var detail struct{ Revision string }
	call(2, "GET", native+"?instance_id="+instSonarr+"&series_id=5", "", &detail)
	body := fmt.Sprintf(`{"instance_id":%q,"series_id":5,"revision":%q,"seasons":[1]}`, instSonarr, detail.Revision)
	var created struct{ Status string }
	id := reqNextID
	call(2, "POST", native, body, &created)
	if created.Status != statusPending {
		t.Fatalf("native season request = %s, want pending", created.Status)
	}
	type receipt struct {
		ID        int64            `json:"id"`
		Mode      string           `json:"request_mode"`
		Seasons   []int            `json:"source_seasons"`
		Scope     demoRequestScope `json:"request_scope"`
		Following []json.RawMessage
	}
	checkReceipt := func(stage string, row receipt) {
		t.Helper()
		var missing, satisfied []int
		for _, ep := range row.Scope.Missing {
			missing = append(missing, ep.ID)
		}
		for _, ep := range row.Scope.Satisfied {
			satisfied = append(satisfied, ep.ID)
		}
		if row.Mode != "missing" || !slices.Equal(row.Seasons, []int{1}) || len(row.Following) != 0 ||
			!slices.Equal(missing, []int{90005102, 90005104}) ||
			!slices.Equal(satisfied, []int{90005101, 90005103, 90005105, 90005106, 90005107, 90005108}) {
			t.Errorf("%s: mode=%q seasons=%v missing=%v satisfied=%v follows=%d", stage, row.Mode, row.Seasons, missing, satisfied, len(row.Following))
		}
	}
	var pending []receipt
	call(1, "GET", "/api/admin/requests", "", &pending)
	index := slices.IndexFunc(pending, func(row receipt) bool { return row.ID == id })
	if index < 0 {
		t.Fatal("native season missing from approval queue")
	}
	checkReceipt("pending", pending[index])
	// An explicit follow with identical episode evidence must not reuse
	// the one-time native request. Leave it pending throughout the import.
	followID := reqNextID
	var follow struct{ Status string }
	call(2, "POST", "/api/requests", fmt.Sprintf(`{"media_type":"tv","tmdb_id":90005,"instance_id":%q,"seasons":[1],"request_mode":"missing"}`, instSonarr), &follow)
	if follow.Status != statusPending || reqNextID != followID+1 || reqLog[len(reqLog)-1].Follow != "active" {
		t.Error("explicit missing request lost its separate follow intent")
	}
	var approved receipt
	call(1, "POST", fmt.Sprintf("/api/admin/requests/%d/approve", id), `{}`, &approved)
	checkReceipt("approved", approved)
	reqWaitForSimulations(t, nil)
	checkFiles([]int{1, 2, 4, 5, 6, 7, 8})
	var status receipt
	call(2, "GET", "/api/requests/90005/status?media_type=tv&instance_id="+instSonarr, "", &status)
	if len(status.Following) != 0 {
		t.Fatal("omitted mode created a follow")
	}
}

func TestDemoMetadataPresentation(t *testing.T) {
	router := buildRouter()
	call := func(id int, language, refs string, want int, fields ...string) string {
		t.Helper()
		token, _ := mintAccessToken(userByID(id), "")
		resp := demoTestRequest(t, router, http.MethodPost, "/api/metadata/presentation?metadata_language="+language,
			token, []byte(`{"references":`+refs+`}`))
		if resp.Code != want {
			t.Fatalf("metadata got %d, want %d", resp.Code, want)
		}
		out := resp.Body.String()
		for _, field := range fields {
			if !strings.Contains(out, field) {
				t.Errorf("metadata omitted %q", field)
			}
		}
		return out
	}
	refs := `[{"key":"movie","media_type":"movie","tmdb_id":3085},{"key":"show","media_type":"tv","tmdb_id":90005},{"key":"ep","media_type":"tv","instance_id":"` + instSonarr + `","record_id":5,"episode_id":90005101}]`
	call(2, "fr-CA", refs, 200, "Contes du domaine public", "La Dame du vendredi", "Le premier conte", `"source_title":"His Girl Friday"`)
	call(2, "ja", refs, 200, `"title":"His Girl Friday"`, `"title":"Tales from the Public Domain"`)
	call(2, "fr", `[{"key":"not-seeded","media_type":"movie","tmdb_id":999999}]`, 200, `"not-seeded":"metadata_or_identity_unavailable"`)
	call(2, "fr", `[{"key":"dup","media_type":"movie","tmdb_id":3085},{"key":"dup","media_type":"tv","tmdb_id":90005}]`, 400)
	call(2, "fr", `[{"key":"ep","media_type":"tv","instance_id":"`+instSonarr+`","record_id":5,"episode_id":90001101}]`, 404)
	call(4, "fr", `[{"key":"ep","media_type":"tv","instance_id":"`+instSonarrAnime+`","record_id":5}]`, 403)
	raw := call(4, "fr", `[{"key":"safe","media_type":"movie","tmdb_id":3085},{"key":"restricted","media_type":"tv","tmdb_id":90002}]`, 404)
	if strings.Contains(raw, "La Dame") || strings.Contains(raw, "Classic Science") {
		t.Fatal("denied batch returned title metadata")
	}
}
