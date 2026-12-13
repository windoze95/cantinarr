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

	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/request"
)

func TestRadarrDestinationOverrideAfterOriginalDisappears(t *testing.T) {
	t.Run("original becomes default again", func(t *testing.T) {
		testRadarrDestinationOverrideAfterOriginalDisappears(t, true)
	})
	t.Run("original stays absent through retry", func(t *testing.T) {
		testRadarrDestinationOverrideAfterOriginalDisappears(t, false)
	})
}

func testRadarrDestinationOverrideAfterOriginalDisappears(t *testing.T, restoreOriginal bool) {
	t.Helper()
	h := newRBACRouterHarness(t, false)
	var roots atomic.Value
	const d = `{"id":1,"path":"/fixture/default"}`
	const a = `{"id":7,"path":"/fixture/family"}`
	const b = `{"id":8,"path":"/fixture/archive"}`
	const c = `{"id":9,"path":"/fixture/private"}`
	roots.Store("[" + strings.Join([]string{d, a, b, c}, ",") + "]")
	adds := make(chan radarr.AddMovieRequest, 8)
	var writes atomic.Int32
	var failAdd atomic.Bool
	arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/rootfolder":
			fmt.Fprint(w, roots.Load())
		case "GET /api/v3/movie":
			fmt.Fprint(w, `[]`)
		case "GET /api/v3/movie/lookup":
			fmt.Fprint(w, `[{"title":"Fixture","tmdbId":550}]`)
		case "GET /api/v3/qualityprofile":
			fmt.Fprint(w, `[{"id":1,"name":"Any"}]`)
		case "POST /api/v3/movie":
			var add radarr.AddMovieRequest
			if err := json.NewDecoder(r.Body).Decode(&add); err != nil {
				t.Errorf("decode add: %v", err)
			}
			adds <- add
			if failAdd.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected Radarr call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(418)
		}
	}))
	t.Cleanup(arr.Close)
	store := instance.NewStore(h.database, h.cipher)
	movies := &instance.Instance{ServiceType: "radarr", Name: "Movies HD", URL: arr.URL, APIKey: "fixture"}
	if err := store.Create(movies); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"radarr": {movies.ID}}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token, body string, want int) []byte {
		t.Helper()
		rec := serveRBACRequestWithBody(h.router, method, path, token, body)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, want)
		}
		return rec.Body.Bytes()
	}
	type option struct{ Key, Label string }
	type view struct {
		Revision string   `json:"destination_revision"`
		Choices  []option `json:"destinations"`
		Original *struct {
			Label     string
			Available bool
		} `json:"original_destination"`
	}
	viewOf := func(raw []byte) view {
		t.Helper()
		var v view
		if err := json.Unmarshal(raw, &v); err != nil || v.Revision == "" {
			t.Fatalf("destination view: %s (%v)", raw, err)
		}
		return v
	}
	key := func(v view, label string) string {
		t.Helper()
		for _, candidate := range v.Choices {
			if candidate.Label == label {
				return candidate.Key
			}
		}
		t.Fatalf("missing %q in %+v", label, v.Choices)
		return ""
	}
	policy := fmt.Sprintf("/api/admin/users/%d/request-settings/radarr/%s/destinations", h.requesterID, movies.ID)
	editor := viewOf(call("GET", policy, h.adminToken, "", 200))
	aKey, bKey, cKey := key(editor, "family"), key(editor, "archive"), key(editor, "private")
	defaultPath := "/api/admin/request-settings/radarr/" + movies.ID + "/destinations"
	defaultEditor := viewOf(call("GET", defaultPath, h.adminToken, "", 200))
	call("PUT", defaultPath, h.adminToken, fmt.Sprintf(`{"default_destination_key":%q,"policy_revision":%q}`, key(defaultEditor, "default"), defaultEditor.Revision), 204)
	editor = viewOf(call("GET", policy, h.adminToken, "", 200))
	call("PUT", policy, h.adminToken, fmt.Sprintf(`{"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[%q,%q],"policy_revision":%q}`, aKey, bKey, editor.Revision), 204)
	call("PUT", "/api/admin/request-settings", h.adminToken, `{"require_approval":true}`, 200)
	options := "/api/requests/options?media_type=movie&tmdb_id=550&instance_id=" + movies.ID
	picker := viewOf(call("GET", options, h.requesterToken, "", 200))
	if len(picker.Choices) != 2 || writes.Load() != 0 {
		t.Fatalf("picker leaked roots or wrote upstream: %+v", picker)
	}
	create := fmt.Sprintf(`{"media_type":"movie","tmdb_id":550,"instance_id":%q,"destination_key":%q,"destination_revision":%q}`, movies.ID, aKey, picker.Revision)
	var saved struct {
		ID int64 `json:"request_id"`
	}
	raw := call("POST", "/api/requests", h.requesterToken, create, 200)
	if err := json.Unmarshal(raw, &saved); err != nil || saved.ID == 0 {
		t.Fatalf("saved request: %s (%v)", raw, err)
	}
	roots.Store("[" + strings.Join([]string{d, b, c}, ",") + "]")
	decision := fmt.Sprintf("/api/admin/requests/%d", saved.ID)
	review := viewOf(call("GET", decision+"/destinations", h.adminToken, "", 200))
	if review.Original == nil || review.Original.Label != "family" || review.Original.Available || len(review.Choices) != 1 || review.Choices[0].Key != bKey {
		t.Fatalf("removed original or lone replacement lost: %+v", review)
	}
	call("POST", decision+"/approve", h.adminToken, `{}`, 409)
	call("POST", decision+"/approve", h.adminToken, fmt.Sprintf(`{"destination_key":%q,"destination_revision":%q}`, cKey, review.Revision), 409)
	var pending bool
	if err := h.database.QueryRow(`SELECT status='pending' AND approved_by IS NULL AND park_reason IS NULL
		FROM request_log WHERE id=?`, saved.ID).Scan(&pending); err != nil || !pending {
		t.Fatalf("blocked approval changed the decision: %v (%v)", pending, err)
	}
	if writes.Load() != 0 {
		t.Fatal("rejected approval wrote upstream")
	}
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"radarr": {}}); err != nil {
		t.Fatal(err)
	}
	override := fmt.Sprintf(`{"destination_key":%q,"destination_revision":%q}`, bKey, review.Revision)
	call("POST", decision+"/approve", h.adminToken, override, 403)
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"radarr": {movies.ID}}); err != nil {
		t.Fatal(err)
	}
	// Keep the inline dispatcher out until a new worker starts. The decision
	// must store B even though no live add is attempted by this request handler.
	if _, err := h.database.Exec(`INSERT INTO request_dispatch_locks(instance_id, lease_token, lease_until) VALUES (?,'fixture',?)`,
		movies.ID, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	results := make(chan int, 2)
	for range 2 {
		go func() {
			response := serveRBACRequestWithBody(h.router, "POST", decision+"/approve", h.adminToken, override)
			results <- response.Code
		}()
	}
	first, second := <-results, <-results
	if !((first == 200 && second == 409) || (first == 409 && second == 200)) {
		t.Fatalf("concurrent decisions did not have exactly one winner: %d, %d", first, second)
	}
	history := string(call("GET", "/api/admin/requests/history", h.adminToken, "", 200))
	for _, field := range []string{`"original_destination":{"label":"family","path":"/fixture/family"}`, `"effective_destination":{"label":"archive","path":"/fixture/archive"}`} {
		if !strings.Contains(history, field) {
			t.Fatalf("missing %s in %s", field, history)
		}
	}
	base := []string{d, c}
	newDefault := cKey
	if restoreOriginal {
		// Delivery would now use A if it recomputed the default or replayed
		// the original selection.
		base = append(base, a)
		newDefault = aKey
	} else {
		// A remains absent. Make C eligible so recomputing the default
		// would choose C rather than coincidentally choose B again.
		editor = viewOf(call("GET", policy, h.adminToken, "", 200))
		call("PUT", policy, h.adminToken, fmt.Sprintf(`{"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[%q,%q],"policy_revision":%q}`, bKey, cKey, editor.Revision), 204)
	}
	setRoots := func(others ...string) {
		roots.Store("[" + strings.Join(append(base[:len(base):len(base)], others...), ",") + "]")
	}
	setRoots(b)
	defaultEditor = viewOf(call("GET", defaultPath, h.adminToken, "", 200))
	call("PUT", defaultPath, h.adminToken, fmt.Sprintf(`{"default_destination_key":%q,"policy_revision":%q}`, newDefault, defaultEditor.Revision), 204)
	if _, err := h.database.Exec(`DELETE FROM request_dispatch_locks WHERE instance_id=? AND lease_token='fixture'`, movies.ID); err != nil {
		t.Fatal(err)
	}
	worker := request.NewService(h.database, instance.NewRegistry(store), nil, nil)
	checkAdd := func() {
		t.Helper()
		select {
		case add := <-adds:
			if add.RootFolderPath != "/fixture/archive" || add.TmdbID != 550 || add.QualityProfileID != 1 || !add.Monitored || !add.AddOptions.SearchForMovie {
				t.Fatalf("unexpected add: %+v", add)
			}
		default:
			t.Fatal("worker sent no Radarr add")
		}
	}
	failAdd.Store(true)
	worker.SweepDispatch(context.Background())
	checkAdd()
	setRoots()
	retry := fmt.Sprintf("/api/requests/%d/delivery", saved.ID)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 409)
	// Even a background retry must reject a replacement with the same path.
	setRoots(`{"id":18,"path":"/fixture/archive"}`)
	if _, err := h.database.Exec(`UPDATE request_dispatch SET next_attempt_at=0 WHERE request_id=?`, saved.ID); err != nil {
		t.Fatal(err)
	}
	worker.SweepDispatch(context.Background())
	var state, code string
	if err := h.database.QueryRow(`SELECT state,code FROM request_dispatch WHERE request_id=?`, saved.ID).Scan(&state, &code); err != nil || state != "attention" || code != "destination_unavailable" || writes.Load() != 1 {
		t.Fatalf("stale B: %s/%s, writes=%d (%v)", state, code, writes.Load(), err)
	}
	setRoots(b)
	call("POST", retry, h.requesterToken, `{"action":"retry"}`, 200)
	failAdd.Store(false)
	request.NewService(h.database, instance.NewRegistry(store), nil, nil).SweepDispatch(context.Background())
	checkAdd()
	if writes.Load() != 2 || len(adds) != 0 {
		t.Fatalf("got %d mutations, want two attempts using only B", writes.Load())
	}
}

func TestRadarrDestinationModesAndLateChanges(t *testing.T) {
	h := newRBACRouterHarness(t, false)
	const original = `[{"id":1,"path":"/fixture/default"},{"id":7,"path":"/fixture/family"},{"id":8,"path":"/fixture/archive"}]`
	const expanded = `[{"id":1,"path":"/fixture/default"},{"id":7,"path":"/fixture/family"},{"id":8,"path":"/fixture/archive"},{"id":9,"path":"/fixture/new"}]`
	var roots atomic.Value
	roots.Store(original)
	var existing atomic.Bool
	var rootFailure atomic.Bool
	var afterLookup atomic.Pointer[func()]
	var afterMovieRead atomic.Pointer[func()]
	var rootReads, writes atomic.Int32
	var adds = make(chan radarr.AddMovieRequest, 12)
	arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/rootfolder":
			rootReads.Add(1)
			if rootFailure.Load() {
				w.WriteHeader(503)
			}
			fmt.Fprint(w, roots.Load())
		case "GET /api/v3/movie":
			if hook := afterMovieRead.Swap(nil); hook != nil {
				(*hook)()
			}
			if existing.Load() {
				fmt.Fprintf(w, `[{"id":42,"tmdbId":%s,"title":"Fixture","path":"/untouched/Fixture","qualityProfileId":1}]`,
					r.URL.Query().Get("tmdbId"))
				return
			}
			fmt.Fprint(w, `[]`)
		case "GET /api/v3/movie/42":
			fmt.Fprint(w, `{"id":42,"tmdbId":601,"title":"Fixture","path":"/untouched/Fixture","qualityProfileId":1}`)
		case "GET /api/v3/movie/lookup":
			fmt.Fprintf(w, `[{"title":"Fixture","tmdbId":%s}]`, strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:"))
			if hook := afterLookup.Swap(nil); hook != nil {
				(*hook)()
			}
		case "GET /api/v3/qualityprofile":
			fmt.Fprint(w, `[{"id":1,"name":"Any"}]`)
		case "POST /api/v3/movie":
			var add radarr.AddMovieRequest
			if err := json.NewDecoder(r.Body).Decode(&add); err != nil {
				t.Errorf("decode add: %v", err)
			}
			adds <- add
			fmt.Fprint(w, `{}`)
		case "PUT /api/v3/movie/editor":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || string(body["monitored"]) != "true" || string(body["movieIds"]) != "[42]" {
				t.Errorf("existing-title editor changed more than monitoring: %v (%v)", body, err)
			}
			fmt.Fprint(w, `{}`)
		case "POST /api/v3/command":
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected Radarr call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(418)
		}
	}))
	t.Cleanup(arr.Close)
	store := instance.NewStore(h.database, h.cipher)
	createLibrary := func(name string) string {
		t.Helper()
		i := &instance.Instance{ServiceType: "radarr", Name: name, URL: arr.URL, APIKey: "fixture"}
		if err := store.Create(i); err != nil {
			t.Fatal(err)
		}
		return i.ID
	}
	library, sibling := createLibrary("Primary"), createLibrary("Sibling")
	grants := func(ids ...string) {
		t.Helper()
		if err := store.SetUserGrants(h.requesterID, map[string][]string{"radarr": ids}); err != nil {
			t.Fatal(err)
		}
	}
	grants(library, sibling)
	call := func(method, path, token, body string, want int) string {
		t.Helper()
		rec := serveRBACRequestWithBody(h.router, method, path, token, body)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, want)
		}
		return rec.Body.String()
	}
	type policies struct {
		ExistingRevision string                      `json:"existing_title_revision"`
		Choices          []request.DestinationOption `json:"destinations"`
		Revision         string                      `json:"destination_revision"`
		Choose           bool                        `json:"can_choose_destination"`
		Scope            string                      `json:"destination_scope"`
		Applicable       bool                        `json:"destination_applicable"`
		Default          string                      `json:"default_destination_key"`
	}
	parse := func(raw string) policies {
		t.Helper()
		var p policies
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	options := func(id int, instanceID string) policies {
		t.Helper()
		return parse(call("GET", fmt.Sprintf("/api/requests/options?media_type=movie&tmdb_id=%d&instance_id=%s", id, instanceID), h.requesterToken, "", 200))
	}
	key := func(p policies, label string) string {
		t.Helper()
		for _, root := range p.Choices {
			if root.Label == label {
				return root.Key
			}
		}
		t.Fatalf("missing %s in %+v", label, p.Choices)
		return ""
	}
	policyURL := fmt.Sprintf("/api/admin/users/%d/request-settings/radarr/%s/destinations", h.requesterID, library)
	policy := func() policies {
		t.Helper()
		return parse(call("GET", policyURL, h.adminToken, "", 200))
	}
	changePolicy := func(fields string, want int) {
		t.Helper()
		revision := policy().Revision
		call("PUT", policyURL, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,%s}`, revision, fields), want)
	}
	submit := func(route string, id int, instanceID string, extra string, want int) string {
		t.Helper()
		return call("POST", route, h.requesterToken, fmt.Sprintf(`{"media_type":"movie","tmdb_id":%d,"instance_id":%q%s}`, id, instanceID, extra), want)
	}
	selection := func(key, revision string) string {
		return fmt.Sprintf(`,"destination_key":%q,"destination_revision":%q`, key, revision)
	}
	assertAdd := func(id int, want string) {
		t.Helper()
		select {
		case add := <-adds:
			if add.TmdbID != id || add.RootFolderPath != want {
				t.Fatalf("sent %+v, want TMDB %d in %s", add, id, want)
			}
		default:
			t.Fatal("missing add")
		}
	}
	expect := func(body string, fragment string) {
		t.Helper()
		if !strings.Contains(body, fragment) {
			t.Fatalf("expected %s in %s", fragment, body)
		}
	}
	call("GET", policyURL, h.requesterToken, "", 403)
	defaultOnly := options(550, library)
	if defaultOnly.Choose || len(defaultOnly.Choices) != 0 || defaultOnly.Default == "" {
		t.Fatalf("initial default-only policy: %+v", defaultOnly)
	}
	submit("/api/requests", 550, library, selection(defaultOnly.Default, defaultOnly.Revision), 403)
	submit("/api/requests/preview", 550, library, "", 200)
	var previewRows int
	if err := h.database.QueryRow(`SELECT count(*) FROM request_log WHERE tmdb_id=550`).Scan(&previewRows); err != nil || previewRows != 0 || writes.Load() != 0 {
		t.Fatalf("preview or forbidden choice wrote state: rows=%d upstream=%d (%v)", previewRows, writes.Load(), err)
	}
	submit("/api/requests", 550, library, "", 200)
	assertAdd(550, "/fixture/default")

	changePolicy(`"destination_scope":"all","allow_choice":true`, 204)
	all := options(551, library)
	if !all.Choose || len(all.Choices) != 3 {
		t.Fatalf("all roots: %+v", all)
	}
	roots.Store(expanded)
	all = options(551, library)
	newKey := key(all, "new")
	for _, invalid := range []string{`,"destination_key":null`, `,"destination_key":7`, `,"rootFolderPath":"/fixture/new"`,
		selection(newKey, all.Revision) + fmt.Sprintf(`,"destination_key":%q`, newKey)} {
		submit("/api/requests", 551, library, invalid, 400)
	}
	siblingPolicyURL := fmt.Sprintf("/api/admin/users/%d/request-settings/radarr/%s/destinations", h.requesterID, sibling)
	siblingPolicy := parse(call("GET", siblingPolicyURL, h.adminToken, "", 200))
	call("PUT", siblingPolicyURL, h.adminToken, fmt.Sprintf(`{"policy_revision":%q,"destination_scope":"all","allow_choice":true}`, siblingPolicy.Revision), 204)
	submit("/api/requests", 551, sibling, selection(newKey, options(551, sibling).Revision), 409)
	submit("/api/requests", 551, library, selection(newKey, all.Revision), 200)
	assertAdd(551, "/fixture/new")

	aKey, bKey := key(policy(), "family"), key(policy(), "archive")
	defaultURL := "/api/admin/request-settings/radarr/" + library + "/destinations"
	defaultEditor := parse(call("GET", defaultURL, h.adminToken, "", 200))
	call("PUT", defaultURL, h.adminToken, fmt.Sprintf(`{"default_destination_key":%q,"policy_revision":%q}`, key(defaultEditor, "default"), defaultEditor.Revision), 204)
	restrict := fmt.Sprintf(`"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[%q,%q]`, aKey, bKey)
	changePolicy(restrict, 204)
	// A settings payload from before destinations existed leaves the policy alone.
	call("PUT", fmt.Sprintf("/api/admin/users/%d/request-settings", h.requesterID), h.adminToken, `{"allow_quality_choice":false}`, 200)
	changePolicy(`"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":[]`, 400)
	changePolicy(`"destination_scope":"restricted","allow_choice":true,"allowed_destination_keys":null`, 400)
	changePolicy(`"allow_choice":true`, 400)
	restricted := options(552, library)
	if !restricted.Choose || len(restricted.Choices) != 2 || restricted.Default != bKey {
		t.Fatalf("restricted eligibility or deterministic default: %+v", restricted)
	}
	submit("/api/requests", 552, library, selection(newKey, restricted.Revision), 409)
	submit("/api/requests", 552, library, "", 200)
	assertAdd(552, "/fixture/archive")
	changePolicy(`"destination_scope":"restricted","allow_choice":false`, 204)
	disabled := options(553, library)
	if disabled.Choose || disabled.Default != bKey || policy().Scope != "restricted" {
		t.Fatalf("disabling picker cleared access policy: %+v", disabled)
	}
	submit("/api/requests", 553, library, selection(aKey, disabled.Revision), 403)
	submit("/api/requests", 553, library, "", 200)
	assertAdd(553, "/fixture/archive")
	changePolicy(restrict, 204)

	// Inject changes after preliminary reads, as the add payload is prepared.
	late := []struct {
		name, code      string
		change, restore func()
	}{
		{"recreated during add", "destination_unavailable",
			func() { roots.Store(strings.Replace(expanded, `"id":7`, `"id":17`, 1)) }, func() { roots.Store(expanded) }},
		{"path changed under same ID", "destination_unavailable",
			func() { roots.Store(strings.Replace(expanded, "/fixture/family", "/fixture/renamed", 1)) }, func() { roots.Store(expanded) }},
		{"native movie appeared", "destination_changed", func() { existing.Store(true) }, func() { existing.Store(false) }},
		{"grant revoked during add", "access_unavailable", func() { grants(sibling) }, func() { grants(library, sibling) }},
		{"root read failed", "destinations_unreadable", func() { rootFailure.Store(true) }, func() { rootFailure.Store(false) }},
		{"root replaced during final movie read", "destination_unavailable", func() {
			replace := func() { roots.Store(strings.Replace(expanded, `"id":7`, `"id":17`, 1)) }
			afterMovieRead.Store(&replace)
		}, func() { roots.Store(expanded) }},
	}
	for i, scenario := range late {
		t.Run(scenario.name, func(t *testing.T) {
			defer scenario.restore()
			id := 560 + i
			choices := options(id, library)
			afterLookup.Store(&scenario.change)
			reply := submit("/api/requests", id, library, selection(aKey, choices.Revision), 200)
			expect(reply, `"code":"`+scenario.code+`"`)
			var started int64
			if err := h.database.QueryRow(`SELECT d.delivery_started_at FROM request_dispatch d JOIN request_log r ON r.id=d.request_id WHERE r.tmdb_id=?`, id).Scan(&started); err != nil || started != 0 || writes.Load() != 4 {
				t.Fatalf("late conflict started delivery: marker=%d writes=%d (%v)", started, writes.Load(), err)
			}
		})
	}
	// Exercise legacy and older approval clients without a replacement, and
	// the administrator's alternatives independently of picker permission.
	call("PUT", "/api/admin/request-settings", h.adminToken, `{"require_approval":true}`, 200)
	pending := func(id int, extra string) (int64, string) {
		t.Helper()
		var result struct {
			ID int64 `json:"request_id"`
		}
		raw := submit("/api/requests", id, library, extra, 200)
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.ID == 0 {
			t.Fatalf("pending request: %s (%v)", raw, err)
		}
		return result.ID, fmt.Sprintf("/api/admin/requests/%d", result.ID)
	}
	changePolicy(`"destination_scope":"default_only","allow_choice":false`, 204)
	_, defaultDecision := pending(570, "")
	defaultReview := parse(call("GET", defaultDecision+"/destinations", h.adminToken, "", 200))
	if len(defaultReview.Choices) != 0 {
		t.Fatalf("default-only decision offers alternatives: %+v", defaultReview)
	}
	call("POST", defaultDecision+"/approve", h.adminToken, `{}`, 200)
	assertAdd(570, "/fixture/default")
	changePolicy(`"destination_scope":"all","allow_choice":true`, 204)
	choices := options(571, library)
	_, allDecision := pending(571, selection(aKey, choices.Revision))
	allReview := parse(call("GET", allDecision+"/destinations", h.adminToken, "", 200))
	call("POST", allDecision+"/approve", h.adminToken, fmt.Sprintf(`{"destination_key":%q,"destination_revision":%q}`, newKey, allReview.Revision), 200)
	assertAdd(571, "/fixture/new")
	changePolicy(restrict, 204)
	choices = options(572, library)
	_, disabledDecision := pending(572, selection(aKey, choices.Revision))
	changePolicy(`"destination_scope":"restricted","allow_choice":false`, 204)
	call("POST", disabledDecision+"/approve", h.adminToken, `{}`, 403)
	disabledReview := parse(call("GET", disabledDecision+"/destinations", h.adminToken, "", 200))
	call("POST", disabledDecision+"/approve", h.adminToken, fmt.Sprintf(`{"destination_key":%q,"destination_revision":%q}`, bKey, disabledReview.Revision), 200)
	assertAdd(572, "/fixture/archive")
	legacy, err := h.database.Exec(`INSERT INTO request_log(user_id,instance_id,tmdb_id,media_type,title,status)
		VALUES (?,?,573,'movie','Legacy fixture','pending')`, h.requesterID, library)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, err := legacy.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	call("POST", fmt.Sprintf("/api/admin/requests/%d/approve", legacyID), h.adminToken, "", 200)
	assertAdd(573, "/fixture/archive")
	_, savedDecision := pending(574, "")
	if _, err := h.database.Exec(`DELETE FROM user_request_destinations WHERE user_id=? AND instance_id=?`, h.requesterID, library); err != nil {
		t.Fatal(err)
	}
	call("POST", savedDecision+"/approve", h.adminToken, `{}`, 409)
	changePolicy(restrict, 204)
	corruptID, corruptDecision := pending(577, "")
	if _, err := h.database.Exec(`DELETE FROM request_destinations WHERE request_id=?`, corruptID); err != nil {
		t.Fatal(err)
	}
	call("POST", corruptDecision+"/approve", h.adminToken, `{}`, 409)
	call("PUT", "/api/admin/request-settings", h.adminToken, `{"require_approval":false}`, 200)
	roots.Store(`[{"id":7,"path":"/fixture/family"},{"id":8,"path":"/fixture/archive"}]`)
	submit("/api/requests", 575, library, "", 409)
	roots.Store(`[{"id":1,"path":"/fixture/default"},{"id":9,"path":"/fixture/new"}]`)
	submit("/api/requests", 576, library, "", 409)
	roots.Store(expanded)

	if _, err := h.database.Exec(`UPDATE user_request_destinations SET allowed_roots='[]' WHERE user_id=? AND instance_id=?`, h.requesterID, library); err != nil {
		t.Fatal(err)
	}
	submit("/api/requests", 600, library, "", 409)
	existing.Store(true)
	rootFailure.Store(true)
	before := rootReads.Load()
	known := options(601, library)
	if known.Applicable || known.Choose || known.ExistingRevision == "" {
		t.Fatalf("existing title offered destinations: %+v", known)
	}
	precondition := fmt.Sprintf(`,"existing_title_revision":%q`, known.ExistingRevision)
	submit("/api/requests", 601, library, `,"existing_title_revision":null`, 400)
	submit("/api/requests", 601, library, precondition+precondition, 400)
	submit("/api/requests", 601, library, precondition+selection(aKey, all.Revision), 400)
	existing.Store(false)
	for _, route := range []string{"/api/requests/preview", "/api/requests"} {
		expect(submit(route, 601, library, precondition, 409), `"code":"destination_changed"`)
	}
	existing.Store(true)
	submit("/api/requests", 601, library, precondition, 200)
	if rootReads.Load() != before || writes.Load() != 10 || len(adds) != 0 {
		t.Fatalf("existing title used destination catalog or unexpected writes: roots=%d → %d, writes=%d", before, rootReads.Load(), writes.Load())
	}
}
