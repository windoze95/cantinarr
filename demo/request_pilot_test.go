package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestMissingPilotScope(t *testing.T) {
	reqTestHub.Do(wsStartHub)
	reqRoutingTestState(t)
	router := buildRouter()
	call := func(userID int, method, path string, body map[string]any, want int) map[string]any {
		t.Helper()
		token, err := mintAccessToken(userByID(userID), "")
		if err != nil {
			t.Fatal("could not mint test session")
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		res := demoTestRequest(t, router, method, path, token, data)
		var out map[string]any
		if res.Code != want || json.Unmarshal(res.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s: got %d, want %d and JSON", method, path, res.Code, want)
		}
		return out
	}
	native := func() map[string]any {
		view := call(2, "GET", "/api/requests/tv-library?instance_id="+instSonarr+"&series_id=5", nil, 200)
		return map[string]any{"instance_id": instSonarr, "series_id": 5, "revision": view["revision"], "season_scope": "pilot"}
	}
	catalog := map[string]any{"instance_id": instSonarr, "tmdb_id": 90002, "media_type": "tv", "season_scope": "pilot", "request_mode": "missing"}
	const nativePath = "/api/requests/tv-library"
	const catalogPath = "/api/requests"
	queueSnapshot := func() []arrQueueItem {
		arrMu.Lock()
		defer arrMu.Unlock()
		rows := make([]arrQueueItem, 0, len(arrSQueue))
		for _, item := range arrSQueue {
			row := *item
			row.StatusMessages = slices.Clone(item.StatusMessages)
			for i := range row.StatusMessages {
				row.StatusMessages[i].Messages = slices.Clone(row.StatusMessages[i].Messages)
			}
			rows = append(rows, row)
		}
		return rows
	}
	// Both shows already have episode 1, but have gaps later in that season.
	// Neither a follow nor an approval/charge should be created for those gaps.
	beforeID, beforeQueue := reqNextID, queueSnapshot()
	for _, episodeID := range arrSReviewedEpisodes {
		if !slices.ContainsFunc(beforeQueue, func(row arrQueueItem) bool {
			return row.SeriesID == 2 && row.EpisodeID == episodeID &&
				row.DownloadID == arrSReviewedDownload && row.TrackedDownloadState == "importBlocked"
		}) {
			t.Fatalf("missing blocked queue fixture for unrelated episode %d", episodeID)
		}
	}
	tvQuota := rqKey{MediaType: mediaTypeTV}
	beforeSpend := len(rqSpends[2][tvQuota])
	for path, body := range map[string]map[string]any{nativePath: native(), catalogPath: catalog} {
		if got := call(2, "POST", path, body, 200); got["status"] != statusAvailable || got["following"] != nil {
			t.Fatalf("%s: owned pilot should be a no-op, got %v", path, got)
		}
	}
	if reqNextID != beforeID || !reflect.DeepEqual(queueSnapshot(), beforeQueue) || len(rqSpends[2][tvQuota]) != beforeSpend {
		t.Fatal("owned pilot created work or charged an allowance")
	}

	// Give the native route a non-identity first target: Sonarr S03 maps
	// to catalog S02. A fallback to catalog first-season scope is wrong.
	oldMatch := tvmMatches[90005]
	changed := *oldMatch
	changed.SeasonMap = map[int]int{2: 3}
	tvmMatches[90005] = &changed
	t.Cleanup(func() { tvmMatches[90005] = oldMatch })

	// Remove episode 1 and a sibling for each destination. Preserve the
	// original maps so simulated imports cannot change another test's seed.
	for seriesID, pilotID := range map[int]int{5: 90005201, 2: 90002101} {
		st := arrSSeriesByIDLocked(seriesID)
		files, episodes, seasons := st.Files, st.EpMonitored, st.SeasonMonitored
		st.Files, st.EpMonitored, st.SeasonMonitored = maps.Clone(files), map[int]bool{}, map[int]bool{}
		delete(st.Files, pilotID)
		delete(st.Files, pilotID+1)
		t.Cleanup(func() {
			reqWaitForSimulations(t, nil)
			st.Files, st.EpMonitored, st.SeasonMonitored = files, episodes, seasons
		})
	}
	// Explicit native seasons take precedence over a conflicting coarse
	// scope, even when the resulting target list is identical.
	explicit := native()
	explicit["seasons"] = []int{3}
	call(2, "POST", nativePath, explicit, 200)
	if reqLog[len(reqLog)-1].Pilot {
		t.Fatal("explicit native season was mistaken for a pilot")
	}
	// Keep both simulations concurrent. The first accepted pilot may be
	// progressing (or finished) by the second assertion; exclude only that
	// exact queue identity when checking the next dispatch.
	dispatched := map[int]arrQueueItem{}
	withoutPilots := func(rows []arrQueueItem) []arrQueueItem {
		known := maps.Clone(dispatched)
		return slices.DeleteFunc(rows, func(row arrQueueItem) bool {
			pilot, ok := known[row.ID]
			if !ok || row.SeriesID != pilot.SeriesID || row.EpisodeID != pilot.EpisodeID {
				return false
			}
			delete(known, row.ID)
			return true
		})
	}
	for _, test := range []struct {
		path                  string
		body                  map[string]any
		series, source, pilot int
	}{
		{nativePath, native(), 5, 2, 90005201},
		{catalogPath, catalog, 2, 1, 90002101},
	} {
		id := reqNextID
		if got := call(2, "POST", test.path, test.body, 200); got["status"] != statusPending {
			t.Fatalf("%s: missing pilot not pending: %v", test.path, got)
		}
		row := reqLog[len(reqLog)-1]
		if row.ID != id || !row.Pilot || row.Follow != "" || !slices.Equal(reqRowSeasons(row), []int{test.source}) ||
			row.EpisodeScope == nil || len(row.EpisodeScope.Missing) != 1 || row.EpisodeScope.Missing[0].ID != test.pilot {
			t.Fatalf("%s: incorrect mapped pilot receipt", test.path)
		}
		decision := fmt.Sprintf("/api/admin/requests/%d/approve", id)
		call(1, "POST", decision, map[string]any{"season_scope": "first"}, 409)
		approval := map[string]any{}
		if test.path == nativePath {
			approval["season_scope"] = "pilot"
		}
		got := call(1, "POST", decision, approval, 200)
		if got["following"] != nil || !row.Pilot || row.Follow != "" {
			t.Fatalf("%s: approving a pilot changed its intent", test.path)
		}
		withoutEarlierPilots := withoutPilots(queueSnapshot())
		if len(withoutEarlierPilots) != len(beforeQueue)+1 ||
			!reflect.DeepEqual(withoutEarlierPilots[:len(beforeQueue)], beforeQueue) {
			t.Fatalf("%s: dispatch must preserve the entire seed queue and add exactly one row: before=%+v after=%+v",
				test.path, beforeQueue, withoutEarlierPilots)
		}
		pilot := withoutEarlierPilots[len(beforeQueue)]
		if pilot.SeriesID != test.series || pilot.EpisodeID != test.pilot ||
			slices.ContainsFunc(beforeQueue, func(item arrQueueItem) bool { return item.ID == pilot.ID }) {
			t.Fatalf("%s: dispatch added the wrong queue row: %+v", test.path, pilot)
		}
		if _, exists := dispatched[pilot.ID]; exists {
			t.Fatalf("%s: pilot reused an earlier queue ID: %d", test.path, pilot.ID)
		}
		dispatched[pilot.ID] = pilot
		st := arrSSeriesByIDLocked(test.series)
		if len(st.SeasonMonitored) != 0 || !maps.Equal(st.EpMonitored, map[int]bool{test.pilot: true}) {
			t.Fatalf("%s: pilot expanded monitoring at dispatch: seasons=%v, episodes=%v", test.path, st.SeasonMonitored, st.EpMonitored)
		}
	}
	reqWaitForSimulations(t, func() {
		if after := withoutPilots(queueSnapshot()); !reflect.DeepEqual(after, beforeQueue) {
			t.Fatalf("pilot progress changed unrelated queue rows: before=%+v during=%+v", beforeQueue, after)
		}
	})
	if after := queueSnapshot(); !reflect.DeepEqual(after, beforeQueue) {
		t.Fatalf("completion must remove only the pilot rows: before=%+v after=%+v", beforeQueue, after)
	}
	for seriesID, pilotID := range map[int]int{5: 90005201, 2: 90002101} {
		st := arrSSeriesByIDLocked(seriesID)
		if st.Files[pilotID] == nil || st.Files[pilotID+1] != nil {
			t.Fatalf("series %d: expected only the pilot to import", seriesID)
		}
	}
}
