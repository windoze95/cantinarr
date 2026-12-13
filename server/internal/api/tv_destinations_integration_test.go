package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/mcp"
	"github.com/windoze95/cantinarr-server/internal/request"
	"github.com/windoze95/cantinarr-server/internal/serversettings"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
	"github.com/windoze95/cantinarr-server/internal/tmdb"
)

func TestSonarrDestinationOverrideAfterOriginalDisappears(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		monitored   bool
		search      bool
		seasons     []int
	}{
		{"ordinary", `"season_scope":"all"`, true, true, []int{1, 2}},
		{"pilot", `"season_scope":"pilot"`, false, false, nil},
		{"explicit seasons", `"seasons":[2]`, true, true, []int{2}},
		{"missing", `"request_mode":"missing","seasons":[1]`, false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/episode/1/external_ids"):
					fmt.Fprint(w, `{"id":101,"tvdb_id":1001}`)
				case strings.HasSuffix(r.URL.Path, "/episode/2/external_ids"):
					fmt.Fprint(w, `{"id":102,"tvdb_id":1002}`)
				case strings.HasSuffix(r.URL.Path, "/external_ids"):
					fmt.Fprint(w, `{"tvdb_id":659123}`)
				case strings.HasSuffix(r.URL.Path, "/season/1"):
					fmt.Fprint(w, `{"season_number":1,"episodes":[{"id":101,"season_number":1,"episode_number":1,"air_date":"2022-01-01"},{"id":102,"season_number":1,"episode_number":2,"air_date":"2022-01-01"}]}`)
				case strings.HasSuffix(r.URL.Path, "/season/2"):
					fmt.Fprint(w, `{"season_number":2,"episodes":[{"id":201,"season_number":2,"episode_number":1,"air_date":"2023-01-01"}]}`)
				default:
					fmt.Fprint(w, `{"id":550,"name":"Fixture Series","first_air_date":"2022-01-01","seasons":[{"season_number":1,"episode_count":2},{"season_number":2,"episode_count":1}]}`)
				}
			}))
			t.Cleanup(metadata.Close)
			client := tmdb.NewClientWithBaseURL("fixture", metadata.URL)
			h := newRBACRouterHarnessWithMetadata(t, false, tvProfileMetadata{client})
			if tc.name == "missing" {
				h.requestService.SetMediaAvailability(missingTVProfileCoverage{})
			}
			const d = `{"id":1,"path":"/fixture/default"}`
			const a = `{"id":7,"path":"/fixture/family"}`
			const b = `{"id":8,"path":"/fixture/archive"}`
			const c = `{"id":9,"path":"/fixture/private"}`
			var roots atomic.Value
			roots.Store("[" + strings.Join([]string{d, a, b, c}, ",") + "]")
			var failRoots atomic.Bool
			var writes atomic.Int32
			var afterRoots atomic.Pointer[func()]
			var afterSeries atomic.Pointer[func()]
			var existing atomic.Value
			existing.Store(`[]`)
			var lostResponse atomic.Bool
			adds := make(chan sonarr.AddSeriesRequest, 8)
			arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v3/qualityprofile":
					fmt.Fprint(w, `[{"id":1,"name":"Default"},{"id":7,"name":"Allowed"}]`)
				case "GET /api/v3/series":
					fmt.Fprint(w, existing.Load())
					if hook := afterSeries.Swap(nil); hook != nil {
						(*hook)()
					}
				case "GET /api/v3/episode":
					fmt.Fprint(w, `[]`)
				case "GET /api/v3/series/lookup":
					fmt.Fprint(w, `[{"title":"Fixture Series","tvdbId":659123,"year":2022,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`)
				case "GET /api/v3/rootfolder":
					if failRoots.Load() {
						w.WriteHeader(503)
					}
					fmt.Fprint(w, roots.Load())
					if hook := afterRoots.Load(); hook != nil {
						(*hook)()
					}
				case "GET /api/v3/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				case "POST /api/v3/series":
					var add sonarr.AddSeriesRequest
					if err := json.NewDecoder(r.Body).Decode(&add); err != nil {
						t.Errorf("decode Sonarr add: %v", err)
					}
					adds <- add
					if lostResponse.Load() {
						w.WriteHeader(502)
						return
					}
					fmt.Fprint(w, `{"id":42,"tvdbId":659123}`)
				default:
					t.Errorf("unexpected Sonarr call: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(418)
				}
			}))
			t.Cleanup(arr.Close)
			store := instance.NewStore(h.database, h.cipher)
			library := &instance.Instance{ServiceType: "sonarr", Name: "TV", URL: arr.URL, APIKey: "fixture"}
			if err := store.Create(library); err != nil {
				t.Fatal(err)
			}
			grants := func(ids ...string) {
				t.Helper()
				if err := store.SetUserGrants(h.requesterID, map[string][]string{"sonarr": ids}); err != nil {
					t.Fatal(err)
				}
			}
			grants(library.ID)
			call := func(method, path, token, body string, want int) string {
				t.Helper()
				rec := serveRBACRequestWithBody(h.router, method, path, token, body)
				if rec.Code != want {
					t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, want)
				}
				return rec.Body.String()
			}
			read := func(path, token string) request.DestinationOptions {
				t.Helper()
				var view request.DestinationOptions
				if err := json.Unmarshal([]byte(call("GET", path, token, "", 200)), &view); err != nil || view.Revision == "" {
					t.Fatalf("no destination revision in %+v (%v)", view, err)
				}
				return view
			}
			key := func(view request.DestinationOptions, label string) string {
				t.Helper()
				for _, choice := range view.Choices {
					if choice.Label == label {
						return choice.Key
					}
				}
				t.Fatalf("missing %q in %+v", label, view)
				return ""
			}
			defaultPath := "/api/admin/request-settings/sonarr/" + library.ID + "/destinations"
			def := read(defaultPath, h.adminToken)
			call("PUT", defaultPath, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"default_destination_key":%q}`, def.Revision, key(def, "default")), 204)
			policyPath := fmt.Sprintf("/api/admin/users/%d/request-settings/sonarr/%s/destinations", h.requesterID, library.ID)
			policy := read(policyPath, h.adminToken)
			aKey, bKey, cKey := key(policy, "family"), key(policy, "archive"), key(policy, "private")
			call("PUT", policyPath, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[%q,%q]}`, policy.Revision, aKey, bKey), 204)
			call("PUT", "/api/admin/request-settings", h.adminToken, `{"require_approval":true,"allow_quality_choice":true,"allow_season_choice":true}`, 200)
			profilePath := strings.TrimSuffix(policyPath, "destinations") + "profiles"
			call("PUT", profilePath, h.adminToken, `{"allowed_profile_ids":[7]}`, 204)
			picker := read("/api/requests/options?media_type=tv&tmdb_id=550&instance_id="+library.ID, h.requesterToken)
			if len(picker.Choices) != 2 || !picker.Applicable || !picker.Choose || picker.Choices[0].Path != "" {
				t.Fatalf("unexpected picker: %+v", picker)
			}
			call("GET", "/api/requests/options?media_type=tv&tmdb_id=550&instance_id="+library.ID, h.adminToken, "", 403)
			call("POST", "/api/requests/tv-library", h.requesterToken, fmt.Sprintf(`{"instance_id":%q,"series_id":42,"revision":"fixture","destination_key":%q}`, library.ID, aKey), 400)
			if tc.name == "ordinary" {
				failRoots.Store(true)
				const native = `{"id":42,"tvdbId":659123,"path":"/fixture/family/Fixture Series","qualityProfileId":7}`
				existing.Store("[" + native + "]")
				var existingOptions request.DestinationOptions
				optionsBody := call("GET", "/api/requests/options?media_type=tv&tmdb_id=550&instance_id="+library.ID, h.requesterToken, "", 200)
				if err := json.Unmarshal([]byte(optionsBody), &existingOptions); err != nil || existingOptions.Applicable || existingOptions.ExistingTitleRevision == "" {
					t.Fatalf("existing series options: %s (%v)", optionsBody, err)
				}
				requireExisting := fmt.Sprintf(`{"media_type":"tv","tmdb_id":550,"instance_id":%q,"existing_title_revision":%q}`, library.ID, existingOptions.ExistingTitleRevision)
				call("POST", "/api/requests/preview", h.requesterToken, requireExisting, 200)
				existing.Store("[" + strings.Replace(native, `"id":42`, `"id":43`, 1) + "]")
				call("POST", "/api/requests", h.requesterToken, requireExisting, 409)
				existing.Store(`[]`)
				call("POST", "/api/requests", h.requesterToken, requireExisting, 409)
				failRoots.Store(false)
				var siblingRoots atomic.Value
				siblingRoots.Store(`[{"id":7,"path":"/sibling/different"}]`)
				var siblingWrites atomic.Int32
				other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "GET" {
						siblingWrites.Add(1)
						t.Errorf("unexpected sibling mutation: %s %s", r.Method, r.URL.Path)
					}
					switch r.URL.Path {
					case "/api/v3/rootfolder":
						fmt.Fprint(w, siblingRoots.Load())
					case "/api/v3/series":
						fmt.Fprint(w, `[]`)
					case "/api/v3/qualityprofile":
						fmt.Fprint(w, `[{"id":7,"name":"Sibling"}]`)
					case "/api/v3/series/lookup":
						fmt.Fprint(w, `[{"tvdbId":659123,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`)
					default:
						w.WriteHeader(418)
					}
				}))
				t.Cleanup(other.Close)
				sibling := &instance.Instance{ServiceType: "sonarr", Name: "TV sibling", URL: other.URL, APIKey: "fixture"}
				if err := store.Create(sibling); err != nil {
					t.Fatal(err)
				}
				siblingOptions := "/api/requests/options?media_type=tv&tmdb_id=550&instance_id=" + sibling.ID
				call("GET", siblingOptions, h.requesterToken, "", 403)
				grants(library.ID, sibling.ID)
				initial := read(siblingOptions, h.requesterToken)
				if initial.Choose || len(initial.Choices) != 0 || initial.DefaultKey == "" {
					t.Fatalf("sibling default-only policy: %+v", initial)
				}
				siblingPolicy := fmt.Sprintf("/api/admin/users/%d/request-settings/sonarr/%s/destinations", h.requesterID, sibling.ID)
				editor := read(siblingPolicy, h.adminToken)
				call("PUT", siblingPolicy, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"destination_scope":"all","allow_choice":true}`, editor.Revision), 204)
				siblingRoots.Store(`[{"id":7,"path":"/sibling/different"},{"id":8,"path":"/sibling/new"}]`)
				latest := read(siblingOptions, h.requesterToken)
				if len(latest.Choices) != 2 || key(latest, "different") == aKey || key(latest, "new") == bKey {
					t.Fatalf("all policy or instance binding broke: %+v", latest)
				}
				call("POST", "/api/requests", h.requesterToken, fmt.Sprintf(`{"media_type":"tv","tmdb_id":550,"instance_id":%q,"destination_key":%q,"destination_revision":%q}`, sibling.ID, aKey, latest.Revision), 409)
				if siblingWrites.Load() != 0 {
					t.Fatal("a root ID reused by the sibling enabled a cross-instance write")
				}
				grants(library.ID)
			}
			create := fmt.Sprintf(`{"media_type":"tv","tmdb_id":550,"instance_id":%q,"destination_key":%q,"destination_revision":%q,"quality_profile_id":7,%s}`, library.ID, aKey, picker.Revision, tc.input)
			call("POST", "/api/requests/preview", h.requesterToken, create, 200)
			var previewRows int
			if err := h.database.QueryRow(`SELECT count(*) FROM request_log`).Scan(&previewRows); err != nil || previewRows != 0 || writes.Load() != 0 {
				t.Fatalf("preview persisted intent: rows=%d writes=%d (%v)", previewRows, writes.Load(), err)
			}
			var saved struct {
				ID int64 `json:"request_id"`
			}
			created := ""
			if tc.name == "ordinary" {
				tools := mcp.NewToolServer(nil, h.requestService, instance.NewRegistry(store), tmdb.NewBridge(tvProfileMetadata{client}, h.database))
				tools.SetCallAuthorizer(func(context.Context, mcp.CallContext) (string, error) { return auth.RoleUser, nil })
				who := mcp.CallContext{UserID: h.requesterID, Role: auth.RoleUser, Reauthorize: true}
				choices, err := tools.ExecuteTool(context.Background(), "get_request_options", json.RawMessage(fmt.Sprintf(`{"media_type":"tv","tmdb_id":550,"instance_id":%q}`, library.ID)), who)
				var toolView request.DestinationOptions
				if err != nil || choices == nil || json.Unmarshal([]byte(choices.Text), &toolView) != nil || key(toolView, "family") != aKey || toolView.Revision != picker.Revision {
					t.Fatalf("MCP choices: %+v (%v)", choices, err)
				}
				result, err := tools.ExecuteTool(context.Background(), "request_media", json.RawMessage(create), who)
				if err != nil || result == nil {
					t.Fatalf("MCP request: %+v (%v)", result, err)
				}
				created = result.Text
			} else {
				created = call("POST", "/api/requests", h.requesterToken, create, 200)
			}
			if err := json.Unmarshal([]byte(created), &saved); err != nil || saved.ID == 0 {
				t.Fatalf("save: %+v (%v)", saved, err)
			}
			path := fmt.Sprintf("/api/admin/requests/%d", saved.ID)
			if tc.name == "missing" {
				call("PUT", profilePath, h.adminToken, `{"allowed_profile_ids":[1]}`, 204)
				if blocked := call("POST", path+"/approve", h.adminToken, "{}", 200); !strings.Contains(blocked, `"state":"attention"`) {
					t.Fatalf("profile block did not enter attention: %s", blocked)
				}
			}
			roots.Store("[" + strings.Join([]string{d, b, c}, ",") + "]")
			if tc.name == "missing" {
				call("PUT", profilePath, h.adminToken, `{"allowed_profile_ids":[7]}`, 204)
				retry := fmt.Sprintf("/api/requests/%d/delivery", saved.ID)
				if pending := call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200); !strings.Contains(pending, `"state":"approval"`) {
					t.Fatalf("fixed profile could not return to approval: %s", pending)
				}
			}
			call("GET", path+"/destinations", h.requesterToken, "", 403)
			review := read(path+"/destinations", h.adminToken)
			if review.Original == nil || review.Original.Label != "family" || review.Original.Available == nil || *review.Original.Available || len(review.Choices) != 1 || review.Choices[0].Key != bKey {
				t.Fatalf("lost A or its only replacement: %+v", review)
			}
			call("POST", path+"/approve", h.adminToken, "", 409)
			if tc.name == "ordinary" {
				issued, err := serversettings.NewService(h.database, func() bool { return false }).IssueSeerrAPIKey(h.adminID)
				if err != nil {
					t.Fatal(err)
				}
				seerr := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/request/%d/approve", saved.ID), nil)
				seerr.Header.Set("X-Api-Key", issued.Key)
				rec := httptest.NewRecorder()
				h.router.ServeHTTP(rec, seerr)
				if rec.Code != 409 || !strings.Contains(rec.Body.String(), "saved destination is unavailable") {
					t.Fatalf("Seerr approval did not preserve the missing choice: %d %s", rec.Code, rec.Body)
				}
			}
			override := func(key string) string {
				return fmt.Sprintf(`{"destination_key":%q,"destination_revision":%q}`, key, review.Revision)
			}
			call("POST", path+"/approve", h.adminToken, override(cKey), 409)
			grants()
			call("POST", path+"/approve", h.adminToken, override(bKey), 403)
			grants(library.ID)
			var pending bool
			if err := h.database.QueryRow(`SELECT status='pending' AND approved_by IS NULL AND park_reason IS NULL FROM request_log WHERE id=?`, saved.ID).Scan(&pending); err != nil || !pending || writes.Load() != 0 {
				t.Fatalf("invalid decisions mutated request or Sonarr: pending=%t writes=%d (%v)", pending, writes.Load(), err)
			}
			if _, err := h.database.Exec(`INSERT INTO request_dispatch_locks(instance_id,lease_token,lease_until) VALUES (?,'fixture',?)`, library.ID, time.Now().Add(time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
			call("POST", path+"/approve", h.adminToken, override(bKey), 200)
			// A remains absent. Make C eligible and the new default so a
			// freshly resolved default would produce the wrong outbound body.
			policy = read(policyPath, h.adminToken)
			call("PUT", policyPath, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[%q,%q]}`, policy.Revision, bKey, cKey), 204)
			def = read(defaultPath, h.adminToken)
			call("PUT", defaultPath, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"default_destination_key":%q}`, def.Revision, cKey), 204)
			if _, err := h.database.Exec(`DELETE FROM request_dispatch_locks WHERE instance_id=?`, library.ID); err != nil {
				t.Fatal(err)
			}
			restart := func() *request.Service {
				s := request.NewService(h.database, instance.NewRegistry(store), tmdb.NewBridge(tvProfileMetadata{client}, h.database), nil)
				if tc.name == "missing" {
					s.SetMediaAvailability(missingTVProfileCoverage{})
				}
				return s
			}
			failRoots.Store(true)
			restart().SweepDispatch(context.Background())
			if writes.Load() != 0 {
				t.Fatal("dispatch wrote while roots could not be verified")
			}
			failRoots.Store(false)
			retry := fmt.Sprintf("/api/requests/%d/delivery", saved.ID)
			roots.Store("[" + strings.Join([]string{d, c, `{"id":18,"path":"/fixture/archive"}`}, ",") + "]")
			call("POST", retry, h.requesterToken, `{"action":"retry"}`, 409)
			roots.Store("[" + strings.Join([]string{d, b, c}, ",") + "]")
			call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200)
			if tc.name == "ordinary" {
				var rootReads atomic.Int32
				revoke := func() {
					if rootReads.Add(1) == 2 {
						if err := store.SetUserGrants(h.requesterID, map[string][]string{"sonarr": {}}); err != nil {
							t.Errorf("revoke grant: %v", err)
						}
					}
				}
				afterRoots.Store(&revoke)
				restart().SweepDispatch(context.Background())
				afterRoots.Store(nil)
				var code string
				var started int64
				if err := h.database.QueryRow(`SELECT code,delivery_started_at FROM request_dispatch WHERE request_id=?`, saved.ID).Scan(&code, &started); err != nil || code != "access_unavailable" || started != 0 || writes.Load() != 0 {
					t.Fatalf("grant lost at final root read: code=%s started=%d writes=%d (%v)", code, started, writes.Load(), err)
				}
				grants(library.ID)
				call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200)
				lostResponse.Store(true)
			}
			if tc.name == "explicit seasons" {
				replace := func() {
					roots.Store("[" + strings.Join([]string{d, c, `{"id":18,"path":"/fixture/archive"}`}, ",") + "]")
				}
				arm := func() {
					afterRoots.Store(nil)
					afterSeries.Store(&replace)
				}
				afterRoots.Store(&arm)
				restart().SweepDispatch(context.Background())
				var code, phase string
				var started int64
				if err := h.database.QueryRow(`SELECT d.code,d.delivery_started_at,t.phase FROM request_dispatch d JOIN request_tv_targets t USING(request_id)
					WHERE d.request_id=?`, saved.ID).Scan(&code, &started, &phase); err != nil || code != "destination_unavailable" || started != 0 || phase != "queued" || writes.Load() != 0 {
					t.Fatalf("root changed during final series read: code=%s started=%d phase=%s writes=%d (%v)", code, started, phase, writes.Load(), err)
				}
				roots.Store("[" + strings.Join([]string{d, b, c}, ",") + "]")
				call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200)
			}
			restart().SweepDispatch(context.Background())
			select {
			case add := <-adds:
				if add.RootFolderPath != "/fixture/archive" || add.TvdbID != 659123 || add.QualityProfileID != 7 || len(add.Seasons) != 2 ||
					add.Monitored != tc.monitored || add.AddOptions.SearchForMissingEpisodes != tc.search ||
					(!tc.monitored && add.AddOptions.Monitor != "none") || !add.SeasonFolder || add.MonitorNewItems != "none" {
					t.Fatalf("unexpected add: %+v", add)
				}
				for _, season := range add.Seasons {
					want := false
					for _, number := range tc.seasons {
						want = want || number == season.SeasonNumber
					}
					if season.Monitored != want {
						t.Fatalf("unexpected season monitoring: %+v", add.Seasons)
					}
				}
			default:
				t.Fatal("no recorded Sonarr POST")
			}
			if writes.Load() != 1 {
				t.Fatalf("unexpected writes: %d", writes.Load())
			}
			if tc.name == "ordinary" {
				existing.Store(`[{"id":42,"tvdbId":659123,"path":"/fixture/private/Fixture Series","qualityProfileId":7,"monitored":true}]`)
				call("POST", retry, h.requesterToken, `{"action":"retry"}`, 409)
				repairs := call("GET", "/api/admin/tv-matches/550/repairs", h.adminToken, "", 200)
				if !strings.Contains(repairs, `"can_repair":false`) || strings.Contains(repairs, `"can_repair":true`) {
					t.Fatalf("repair could adopt a parent outside the pinned root: %s", repairs)
				}
				existing.Store(`[{"id":42,"tvdbId":659123,"path":"/fixture/archive/Fixture Series","qualityProfileId":7,"monitored":true}]`)
				call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200)
				restart().SweepDispatch(context.Background())
				var state string
				if err := h.database.QueryRow(`SELECT state FROM request_dispatch WHERE request_id=?`, saved.ID).Scan(&state); err != nil || state != "complete" || writes.Load() != 1 {
					t.Fatalf("lost-response reconciliation: state=%s writes=%d (%v)", state, writes.Load(), err)
				}
			}
			history := call("GET", "/api/admin/requests/history", h.adminToken, "", 200)
			if !strings.Contains(history, `"original_destination":{"label":"family"`) || !strings.Contains(history, `"effective_destination":{"label":"archive"`) {
				t.Fatalf("lost destination history: %s", history)
			}
			call("GET", "/api/admin/requests/history", h.requesterToken, "", 403)
		})
	}
}
