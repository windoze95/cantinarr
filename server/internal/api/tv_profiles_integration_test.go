package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/tmdb"
	"github.com/windoze95/cantinarr-server/internal/trakt"
)

type tvProfileMetadata struct{ client *tmdb.Client }

func (m tvProfileMetadata) TMDB() *tmdb.Client   { return m.client }
func (m tvProfileMetadata) Trakt() *trakt.Client { return nil }

type tvProfileSonarr struct {
	profiles             atomic.Value
	added                chan int
	existing             atomic.Value
	writes               atomic.Int32
	removeProfileAtRoots atomic.Bool
}

func newTVProfileSonarr(t *testing.T, profiles string) (*tvProfileSonarr, string) {
	t.Helper()
	f := &tvProfileSonarr{added: make(chan int, 8)}
	f.profiles.Store(profiles)
	f.existing.Store("")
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
			fmt.Fprint(w, `[{"id":11,"seriesId":42,"seasonNumber":1,"episodeNumber":1}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"title":"Fixture Series","tvdbId":659123,"year":2022,"seasons":[{"seasonNumber":1}]}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			if f.removeProfileAtRoots.Swap(false) {
				f.profiles.Store(`[{"id":1,"name":"4K"},{"id":7,"name":"720p"}]`)
			}
			fmt.Fprint(w, `[{"id":1,"path":"/series"}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/series":
			var payload struct {
				QualityProfileID int `json:"qualityProfileId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode series add: %v", err)
			}
			f.added <- payload.QualityProfileID
			fmt.Fprint(w, `{}`)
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
	check(create(h.requesterToken, standard.ID, 952101, 7, "missing", 409), "Missing TV is unavailable")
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
		case id := <-f.added:
			if id != want {
				t.Fatalf("added using profile %d, want %d", id, want)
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
