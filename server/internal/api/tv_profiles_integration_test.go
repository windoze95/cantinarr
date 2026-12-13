package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/mediaavailability"
	"github.com/windoze95/cantinarr-server/internal/mediaserver"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
	"github.com/windoze95/cantinarr-server/internal/tmdb"
	"github.com/windoze95/cantinarr-server/internal/trakt"
)

type tvProfileMetadata struct{ client *tmdb.Client }

func (m tvProfileMetadata) TMDB() *tmdb.Client   { return m.client }
func (m tvProfileMetadata) Trakt() *trakt.Client { return nil }

type tvProfileSonarr struct {
	profiles             atomic.Value
	added                chan sonarr.AddSeriesRequest
	existing             atomic.Value
	episodes             atomic.Value
	monitored            chan []int
	searched             chan []int
	writes               atomic.Int32
	removeProfileAtRoots atomic.Bool
	removeProfileAtQueue atomic.Bool
}

func newTVProfileSonarr(t *testing.T, profiles string) (*tvProfileSonarr, string) {
	t.Helper()
	f := &tvProfileSonarr{
		added:     make(chan sonarr.AddSeriesRequest, 8),
		monitored: make(chan []int, 8),
		searched:  make(chan []int, 8),
	}
	f.profiles.Store(profiles)
	f.existing.Store("")
	f.episodes.Store(`[{"id":11,"seriesId":42,"seasonNumber":1,"episodeNumber":1}]`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			f.writes.Add(1)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			fmt.Fprint(w, f.profiles.Load().(string))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/series":
			fmt.Fprintf(w, "[%s]", f.existing.Load().(string))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/series/42":
			fmt.Fprint(w, f.existing.Load().(string))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/episode":
			fmt.Fprint(w, f.episodes.Load().(string))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"title":"Fixture Series","tvdbId":659123,"year":2022,"seasons":[{"seasonNumber":1}]}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			if f.removeProfileAtRoots.Swap(false) {
				f.profiles.Store(`[{"id":1,"name":"4K"},{"id":7,"name":"720p"}]`)
			}
			fmt.Fprint(w, `[{"id":1,"path":"/series"}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/series":
			var payload sonarr.AddSeriesRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode series add: %v", err)
			}
			f.added <- payload
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v3/episode/monitor":
			var payload struct {
				EpisodeIDs []int `json:"episodeIds"`
				Monitored  bool  `json:"monitored"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !payload.Monitored {
				t.Errorf("unexpected episode monitoring: %+v (%v)", payload, err)
			}
			f.monitored <- payload.EpisodeIDs
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			if f.removeProfileAtQueue.Swap(false) {
				f.profiles.Store(`[{"id":1,"name":"4K"},{"id":7,"name":"720p"}]`)
			}
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
			var payload struct {
				Name       string `json:"name"`
				EpisodeIDs []int  `json:"episodeIds"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Name != "EpisodeSearch" {
				t.Errorf("unexpected search: %+v (%v)", payload, err)
			}
			f.searched <- payload.EpisodeIDs
			fmt.Fprint(w, `{"id":1}`)
		default:
			t.Errorf("unexpected Sonarr call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(server.Close)
	return f, server.URL
}

func TestTVProfileRestrictionsThroughRoutes(t *testing.T) {
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/external_ids"):
			fmt.Fprint(w, `{"tvdb_id":659123}`)
		case strings.Contains(r.URL.Path, "/tv/"):
			var id int
			if _, err := fmt.Sscanf(r.URL.Path, "/tv/%d", &id); err != nil {
				t.Errorf("read metadata ID: %v", err)
			}
			fmt.Fprintf(w, `{"id":%d,"name":"Fixture Series","first_air_date":"2022-01-01","seasons":[{"season_number":1}]}`, id)
		default:
			t.Errorf("unexpected metadata call: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer metadata.Close()
	h := newRBACRouterHarnessWithMetadata(t, false, tvProfileMetadata{tmdb.NewClientWithBaseURL("fixture", metadata.URL)})
	const primaryProfiles = `[{"id":1,"name":"4K"},{"id":7,"name":"720p"},{"id":8,"name":"1080p"}]`
	primary, primaryURL := newTVProfileSonarr(t, primaryProfiles)
	sibling, siblingURL := newTVProfileSonarr(t, `[{"id":7,"name":"4K Remux"},{"id":9,"name":"Sibling HD"}]`)
	store := instance.NewStore(h.database, h.cipher)
	standard := &instance.Instance{ServiceType: "sonarr", Name: "TV", URL: primaryURL, APIKey: "fixture"}
	remux := &instance.Instance{ServiceType: "sonarr", Name: "TV Remux", URL: siblingURL, APIKey: "fixture"}
	for _, library := range []*instance.Instance{standard, remux} {
		if err := store.Create(library); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"sonarr": {standard.ID, remux.ID}}); err != nil {
		t.Fatal(err)
	}
	connect, err := h.authService.CreateConnectToken(h.adminID, "tv-control", "http://cantinarr.test")
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(connect.Link)
	if err != nil {
		t.Fatal(err)
	}
	control, err := h.authService.RedeemConnectToken(link.Query().Get("token"), "TV Control", "tv-control-device")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGrants(control.User.ID, map[string][]string{"sonarr": {standard.ID}}); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf("/api/admin/users/%d/request-settings", h.requesterID)
	standardPolicy, remuxPolicy := settings+"/sonarr/"+standard.ID+"/profiles", settings+"/sonarr/"+remux.ID+"/profiles"
	call := func(method, route, token, body string, want int) string {
		t.Helper()
		got := serveRBACRequestWithBody(h.router, method, route, token, body)
		if got.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, route, got.Code, got.Body.String(), want)
		}
		return got.Body.String()
	}
	check := func(body string, want ...string) {
		t.Helper()
		for _, part := range want {
			if !strings.Contains(body, part) {
				t.Fatalf("expected %q in %s", part, body)
			}
		}
	}
	call("PUT", standardPolicy, h.requesterToken, `{"allowed_profile_ids":[7]}`, 403)
	call("PUT", standardPolicy, h.adminToken, `{"allowed_profile_ids":[7,8]}`, 204)
	call("PUT", remuxPolicy, h.adminToken, `{"allowed_profile_ids":[9]}`, 204)
	controlRemux := fmt.Sprintf("/api/admin/users/%d/request-settings/sonarr/%s/profiles", control.User.ID, remux.ID)
	call("PUT", controlRemux, h.adminToken, `{"allowed_profile_ids":[9]}`, 403)
	call("PUT", settings, h.adminToken, `{"allow_quality_choice":true,"require_approval":true}`, 200)
	check(call("GET", settings, h.adminToken, `{}`, 200), `"sonarr_profile_restrictions":true`)
	check(call("GET", standardPolicy, h.adminToken, `{}`, 200), `"allowed_profile_ids":[7,8]`, `"name":"4K"`)
	options := "/api/requests/options?media_type=tv&instance_id="
	body := call("GET", options+standard.ID, h.requesterToken, `{}`, 200)
	check(body, `"name":"720p"`, `"name":"1080p"`, `"tv_profile_restricted":true`)
	if strings.Contains(body, `"name":"4K"`) {
		t.Fatalf("disallowed profile in main picker: %s", body)
	}
	body = call("GET", options+remux.ID, h.requesterToken, `{}`, 200)
	check(body, `"name":"Sibling HD"`)
	if strings.Contains(body, `"name":"4K Remux"`) {
		t.Fatalf("reused ID leaked across libraries: %s", body)
	}
	create := func(token, library string, tmdbID, profile int, mode string, want int) string {
		t.Helper()
		return call("POST", "/api/requests", token, fmt.Sprintf(`{"media_type":"tv","tmdb_id":%d,"instance_id":%q,"quality_profile_id":%d,"request_mode":%q}`, tmdbID, library, profile, mode), want)
	}
	check(create(h.requesterToken, standard.ID, 952101, 1, "library_copy", 409), "not allowed")
	check(create(h.requesterToken, remux.ID, 952101, 7, "library_copy", 409), "not allowed")
	check(create(h.requesterToken, standard.ID, 952101, 8, "library_copy", 200), `"status":"pending"`)
	var pending []struct {
		ID      int64 `json:"id"`
		Profile int   `json:"quality_profile_id"`
	}
	body = call("GET", "/api/admin/requests", h.adminToken, `{}`, 200)
	if err := json.Unmarshal([]byte(body), &pending); err != nil || len(pending) != 1 || pending[0].Profile != 8 {
		t.Fatalf("pending selection: %s (%v)", body, err)
	}
	id := pending[0].ID
	approve := fmt.Sprintf("/api/admin/requests/%d/approve", id)
	retry := fmt.Sprintf("/api/requests/%d/delivery", id)
	primary.profiles.Store(`[{"id":1,"name":"4K"},{"id":7,"name":"720p"}]`)
	check(call("POST", approve, h.adminToken, `{"quality_profile_id":7}`, 200), `"state":"attention"`, `"code":"tv_profile_unavailable"`)
	check(call("POST", retry, h.adminToken, `{"action":"retry"}`, 200), `"state":"attention"`, `"code":"tv_profile_unavailable"`)
	check(call("GET", "/api/admin/requests", h.adminToken, `{}`, 200), `"quality_profile_id":8`, `"tv_profile_restricted":true`)
	// Clearing a policy can't turn a pinned but removed selection into a default.
	call("PUT", standardPolicy, h.adminToken, `{"allowed_profile_ids":[]}`, 204)
	check(call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200), `"code":"tv_profile_unavailable"`)
	if primary.writes.Load() != 0 || sibling.writes.Load() != 0 {
		t.Fatal("blocked requests mutated Sonarr")
	}
	primary.profiles.Store(primaryProfiles)
	check(call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200), `"state":"approval"`)
	if primary.writes.Load() != 0 {
		t.Fatal("retry bypassed approval")
	}
	check(call("POST", approve, h.adminToken, `{}`, 200), `"status":"requested"`)
	assertAdd := func(f *tvProfileSonarr, want int) {
		t.Helper()
		select {
		case add := <-f.added:
			if add.QualityProfileID != want {
				t.Fatalf("added using profile %d, want %d", add.QualityProfileID, want)
			}
		default:
			t.Fatalf("no add with profile %d", want)
		}
	}
	assertAdd(primary, 8)
	call("PUT", settings, h.adminToken, `{"allow_quality_choice":true,"require_approval":false}`, 200)
	call("PUT", standardPolicy, h.adminToken, `{"allowed_profile_ids":[7,8]}`, 204)
	// Unrestricted control retains the first-profile default, including 4K.
	check(create(control.AccessToken, standard.ID, 952102, 0, "", 200), `"status":"requested"`)
	assertAdd(primary, 1)
	check(create(h.requesterToken, remux.ID, 952103, 0, "", 200), `"status":"requested"`)
	assertAdd(sibling, 9)
	check(create(h.requesterToken, standard.ID, 952104, 0, "", 200), `"status":"requested"`, `"request_mode":"library_copy"`)
	assertAdd(primary, 7)
	writes := primary.writes.Load()
	primary.removeProfileAtRoots.Store(true)
	check(create(h.requesterToken, standard.ID, 952107, 8, "", 200), `"state":"attention"`, `"code":"tv_profile_unavailable"`)
	if primary.writes.Load() != writes {
		t.Fatal("added a series after the selected profile disappeared during dispatch")
	}
	primary.profiles.Store(primaryProfiles)
	primary.existing.Store(`{"id":42,"title":"Fixture Series","tvdbId":659123,"qualityProfileId":1,"seasons":[{"seasonNumber":1}]}`)
	check(create(h.requesterToken, standard.ID, 952105, 7, "", 200), `"state":"attention"`, `"code":"tv_profile_unavailable"`)
	if primary.writes.Load() != writes {
		t.Fatal("monitored or searched an existing series with a disallowed profile")
	}
	primary.existing.Store(`{"id":42,"title":"Fixture Series","tvdbId":659123,"qualityProfileId":1,"monitored":true,"seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"totalEpisodeCount":1,"episodeFileCount":1}}]}`)
	check(create(h.requesterToken, standard.ID, 952106, 0, "", 200), `"status":"available"`)
	if primary.writes.Load() != writes {
		t.Fatal("changed available media")
	}
}

type missingTVProfileCoverage struct{}

func (missingTVProfileCoverage) Lookup(context.Context, int64, mediaserver.ItemQuery, bool) (mediaavailability.Result, error) {
	return mediaavailability.Result{
		Enabled: true,
		Known:   true,
		Episodes: []mediaavailability.Episode{
			{TMDBID: 101, TVDBID: 1001, SeasonNumber: 1, EpisodeNumber: 1},
		},
	}, nil
}

func TestMissingTVProfileRestrictionsThroughRoutes(t *testing.T) {
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/episode/1/external_ids"):
			fmt.Fprint(w, `{"id":101,"tvdb_id":1001}`)
		case strings.HasSuffix(r.URL.Path, "/episode/2/external_ids"):
			fmt.Fprint(w, `{"id":102,"tvdb_id":1002}`)
		case strings.HasSuffix(r.URL.Path, "/external_ids"):
			fmt.Fprint(w, `{"tvdb_id":659123}`)
		case strings.HasSuffix(r.URL.Path, "/season/1"):
			fmt.Fprint(w, `{"season_number":1,"episodes":[{"id":101,"season_number":1,"episode_number":1,"air_date":"2022-01-01"},{"id":102,"season_number":1,"episode_number":2,"air_date":"2022-01-01"}]}`)
		case strings.HasPrefix(r.URL.Path, "/tv/"):
			var id int
			if _, err := fmt.Sscanf(r.URL.Path, "/tv/%d", &id); err != nil {
				t.Errorf("read metadata ID: %v", err)
			}
			fmt.Fprintf(w, `{"id":%d,"name":"Fixture Series","first_air_date":"2022-01-01","seasons":[{"season_number":1,"episode_count":2}]}`, id)
		default:
			t.Errorf("unexpected metadata call: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(metadata.Close)
	h := newRBACRouterHarnessWithMetadata(t, false, tvProfileMetadata{tmdb.NewClientWithBaseURL("fixture", metadata.URL)})
	h.requestService.SetMediaAvailability(missingTVProfileCoverage{})
	const profiles = `[{"id":1,"name":"4K"},{"id":7,"name":"720p"},{"id":8,"name":"1080p"}]`
	f, sonarrURL := newTVProfileSonarr(t, profiles)
	f.episodes.Store(`[
		{"id":11,"seriesId":42,"tvdbId":1001,"seasonNumber":1,"episodeNumber":1,"airDateUtc":"2022-01-01T00:00:00Z"},
		{"id":12,"seriesId":42,"tvdbId":1002,"seasonNumber":1,"episodeNumber":2,"airDateUtc":"2022-01-01T00:00:00Z"},
		{"id":21,"seriesId":42,"tvdbId":2001,"seasonNumber":2,"episodeNumber":1,"airDateUtc":"2022-01-01T00:00:00Z"}]`)
	store := instance.NewStore(h.database, h.cipher)
	library := &instance.Instance{ServiceType: "sonarr", Name: "TV", URL: sonarrURL, APIKey: "fixture"}
	if err := store.Create(library); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"sonarr": {library.ID}}); err != nil {
		t.Fatal(err)
	}
	call := func(method, route, token, body string, want int, fragments ...string) string {
		t.Helper()
		got := serveRBACRequestWithBody(h.router, method, route, token, body)
		if got.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, route, got.Code, got.Body.String(), want)
		}
		for _, fragment := range fragments {
			if !strings.Contains(got.Body.String(), fragment) {
				t.Fatalf("%s %s needs %q in %s", method, route, fragment, got.Body.String())
			}
		}
		return got.Body.String()
	}
	settings := fmt.Sprintf("/api/admin/users/%d/request-settings", h.requesterID)
	policy := settings + "/sonarr/" + library.ID + "/profiles"
	setPolicy := func(ids string) {
		t.Helper()
		call("PUT", policy, h.adminToken, `{"allowed_profile_ids":`+ids+`}`, 204)
	}
	submit := func(route string, id, profile, want int, fragments ...string) int64 {
		t.Helper()
		payload := fmt.Sprintf(`{"request_mode":"missing","media_type":"tv","tmdb_id":%d,"instance_id":%q,"seasons":[1],"quality_profile_id":%d}`, id, library.ID, profile)
		body := call("POST", route, h.requesterToken, payload, want, fragments...)
		var response struct {
			ID int64 `json:"request_id"`
		}
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatal(err)
		}
		return response.ID
	}
	expectAdd := func(profile int) {
		t.Helper()
		select {
		case add := <-f.added:
			if add.QualityProfileID != profile || add.Monitored || add.AddOptions.Monitor != "none" || add.AddOptions.SearchForMissingEpisodes {
				t.Fatalf("unexpected Missing TV add: %+v", add)
			}
			for _, season := range add.Seasons {
				if season.Monitored {
					t.Fatalf("added broad season monitoring: %+v", add.Seasons)
				}
			}
		default:
			t.Fatalf("no Sonarr add using profile %d", profile)
		}
	}
	call("PUT", settings, h.adminToken, `{"allow_season_choice":true,"allow_quality_choice":true,"require_approval":true}`, 200)
	setPolicy(`[7,8]`)
	options := call("GET", "/api/requests/options?media_type=tv&instance_id="+library.ID, h.requesterToken, "", 200,
		`"tv_profile_restricted":true`, `"name":"720p"`, `"name":"1080p"`)
	if strings.Contains(options, `"name":"4K"`) {
		t.Fatalf("disallowed 4K in Missing TV picker: %s", options)
	}
	submit("/api/requests/preview", 952101, 8, 200, `"seasons":[1]`)
	submit("/api/requests", 952101, 1, 409, "not allowed")
	id := submit("/api/requests", 952101, 8, 200, `"status":"pending"`)
	approve := fmt.Sprintf("/api/admin/requests/%d/approve", id)
	retry := fmt.Sprintf("/api/requests/%d/delivery", id)
	setPolicy(`[7]`)
	call("GET", "/api/admin/requests", h.adminToken, "", 200, `"request_mode":"missing"`, `"quality_profile_id":8`,
		`"state":"attention"`, `"code":"tv_profile_unavailable"`, `"source_seasons":[1]`)
	call("POST", approve, h.adminToken, `{"quality_profile_id":7}`, 200, `"code":"tv_profile_unavailable"`)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"code":"tv_profile_unavailable"`)
	h.requestService.SweepDispatch(context.Background())
	setPolicy(`[7,8]`)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"state":"approval"`)
	call("POST", approve, h.adminToken, `{"quality_profile_id":7}`, 400, "not allowed")
	if f.writes.Load() != 0 {
		t.Fatal("blocked approval, dispatch or retry wrote to Sonarr")
	}

	// Remove the restored profile during dispatch, after approval but before
	// the add. This must not leave an uncertain add when no POST was sent.
	f.removeProfileAtRoots.Store(true)
	call("POST", approve, h.adminToken, `{}`, 200, `"code":"tv_profile_unavailable"`)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"code":"tv_profile_unavailable"`)
	if f.writes.Load() != 0 {
		t.Fatal("profile removal during dispatch wrote to Sonarr")
	}
	f.profiles.Store(profiles)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"state":"queued"`)
	h.requestService.SweepDispatch(context.Background())
	expectAdd(8)
	f.existing.Store(`{"id":42,"title":"Fixture Series","tvdbId":659123,"rootFolderPath":"/series","qualityProfileId":1,"monitored":true,"seasons":[{"seasonNumber":1}]}`)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"state":"queued"`)
	h.requestService.SweepDispatch(context.Background())
	call("GET", "/api/admin/requests/waiting", h.adminToken, "", 200, `"code":"tv_profile_unavailable"`)
	if f.writes.Load() != 1 {
		t.Fatal("monitored or searched an existing series with a disallowed profile")
	}

	f.existing.Store(`{"id":42,"title":"Fixture Series","tvdbId":659123,"rootFolderPath":"/series","qualityProfileId":8,"monitored":true,"seasons":[{"seasonNumber":1}]}`)
	f.removeProfileAtQueue.Store(true)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"state":"queued"`)
	h.requestService.SweepDispatch(context.Background())
	call("GET", "/api/admin/requests/waiting", h.adminToken, "", 200, `"code":"tv_profile_unavailable"`)
	if f.writes.Load() != 2 || len(f.searched) != 0 {
		t.Fatal("searched after the saved profile disappeared during episode delivery")
	}

	f.profiles.Store(profiles)
	// Mimic the accepted exact episode monitoring after Sonarr's refresh.
	f.episodes.Store(strings.Replace(f.episodes.Load().(string), `"id":12,`, `"id":12,"monitored":true,`, 1))
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200, `"state":"queued"`)
	h.requestService.SweepDispatch(context.Background())
	for _, activity := range []struct {
		name string
		ids  <-chan []int
	}{{"monitoring", f.monitored}, {"search", f.searched}} {
		select {
		case ids := <-activity.ids:
			if !slices.Equal(ids, []int{12}) || len(activity.ids) != 0 {
				t.Fatalf("%s touched episodes other than the exact missing one: %v", activity.name, ids)
			}
		default:
			t.Fatalf("no exact episode %s", activity.name)
		}
	}
	if f.writes.Load() != 3 {
		t.Fatalf("unexpected Sonarr writes: %d", f.writes.Load())
	}

	f.existing.Store("")
	call("PUT", settings, h.adminToken, `{"allow_season_choice":true,"allow_quality_choice":false,"require_approval":false}`, 200)
	submit("/api/requests", 952102, 0, 200, `"code":"tv_metadata_refresh"`)
	expectAdd(7)
	setPolicy(`[]`)
	submit("/api/requests", 952103, 0, 200, `"code":"tv_metadata_refresh"`)
	expectAdd(1)
}
