package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/lidarr"
	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

func TestAllReleaseRenderersHideOpaqueAndSignedCapabilities(t *testing.T) {
	radarrRelease := radarr.Release{GUID: "opaque-radarr-release-capability", IndexerID: 1, Title: "Radarr Candidate"}
	sonarrRelease := sonarr.Release{GUID: "https://indexer.invalid/signed/sonarr-path-sentinel", IndexerID: 2, Title: "Sonarr Candidate"}
	chaptarrRelease := chaptarr.Release{GUID: "https://indexer.invalid/book?signature=chaptarr-query-sentinel", IndexerID: 3, Title: "Chaptarr Candidate"}
	lidarrRelease := lidarr.Release{GUID: "https://indexer.invalid/album?signature=lidarr-query-sentinel", IndexerID: 4, Title: "Lidarr Candidate"}

	tests := []struct {
		name       string
		rawGUID    string
		text       string
		candidates []ReleaseCandidate
	}{
		{name: "radarr opaque", rawGUID: radarrRelease.GUID, text: formatRadarrReleases([]radarr.Release{radarrRelease}), candidates: radarrReleaseCandidates([]radarr.Release{radarrRelease})},
		{name: "sonarr signed path", rawGUID: sonarrRelease.GUID, text: formatSonarrReleases([]sonarr.Release{sonarrRelease}), candidates: sonarrReleaseCandidates([]sonarr.Release{sonarrRelease})},
		{name: "chaptarr signed query", rawGUID: chaptarrRelease.GUID, text: formatChaptarrReleases([]chaptarr.Release{chaptarrRelease}), candidates: chaptarrReleaseCandidates([]chaptarr.Release{chaptarrRelease})},
		{name: "lidarr signed query", rawGUID: lidarrRelease.GUID, text: formatLidarrReleases([]lidarr.Release{lidarrRelease}), candidates: lidarrReleaseCandidates([]lidarr.Release{lidarrRelease})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidateJSON, err := json.Marshal(test.candidates)
			if err != nil {
				t.Fatalf("encode candidates: %v", err)
			}
			combined := test.text + string(candidateJSON)
			if strings.Contains(combined, test.rawGUID) {
				t.Fatalf("release capability leaked: %s", combined)
			}
			if len(test.candidates) != 1 || test.candidates[0].Reference != releaseGUIDReference(test.rawGUID) ||
				!strings.Contains(test.text, releaseGUIDReference(test.rawGUID)) {
				t.Fatalf("canonical reference missing: text=%q candidates=%+v", test.text, test.candidates)
			}
		})
	}
}

func TestGrabReleaseReviewDistinguishesIdenticalSonarrCandidates(t *testing.T) {
	guids := []string{"opaque-fixture-capability", "https://indexer.invalid/signed-fixture-path?token=fixture-secret"}
	var searches atomic.Int32
	var dropFirst atomic.Bool
	writes := &callRecorder{}
	arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.record(r)
			w.WriteHeader(http.StatusCreated)
			return
		}
		switch r.URL.RequestURI() {
		case "/api/v3/series":
			fmt.Fprint(w, `[{"id":3,"tmdbId":42,"title":"Test Show","year":2026}]`)
		case "/api/v3/episode?seriesId=3&seasonNumber=2":
			fmt.Fprint(w, `[{"id":55,"seriesId":3,"seasonNumber":2,"episodeNumber":7}]`)
		case "/api/v3/release?episodeId=55":
			searches.Add(1)
			var releases []map[string]any
			for i, guid := range guids {
				if i == 0 && dropFirst.Load() {
					continue
				}
				releases = append(releases, map[string]any{
					"guid": guid, "title": "Test.Show.S02E07", "indexerId": 9, "indexer": "Test Indexer",
					"size": 4096, "protocol": "usenet", "quality": map[string]any{"quality": map[string]string{"name": "HDTV"}},
				})
			}
			_ = json.NewEncoder(w).Encode(releases)
		default:
			t.Errorf("unexpected read: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(arr.Close)
	server := newSettingsToolServer(t, []*instance.Instance{{
		ServiceType: "sonarr", Name: "Shows", URL: arr.URL, APIKey: "fixture", IsDefault: true,
	}})
	sessions := auth.NewService(server.profileProposals.db, "isolated test signing key")
	session, err := sessions.Setup("admin", "synthetic-test-password", "Test app", "test-installation")
	if err != nil {
		t.Fatal(err)
	}
	claims, _, err := sessions.AuthenticateToken(session.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	server.SetCallAuthorizer(func(ctx context.Context, c CallContext) (string, error) {
		return sessions.AuthorizeInteractiveToolCall(ctx, c.UserID, c.DeviceID, c.RequireSharedAI)
	})
	caller := CallContext{UserID: claims.UserID, DeviceID: claims.DeviceID, Origin: OriginInteractiveChat, InteractiveTurnID: "chat"}
	review := NewProfileProposalHandler(server)
	router := chi.NewRouter()
	router.Use(sessions.AuthMiddleware, auth.RequirePermission(auth.PermissionInstancesManage))
	router.Get("/proposals/{id}", review.Get)
	router.Post("/proposals/{id}/approve", review.Approve)
	assertSafe := func(text string) {
		t.Helper()
		for _, sentinel := range []string{guids[0], "signed-fixture-path", "fixture-secret"} {
			if strings.Contains(text, sentinel) {
				t.Fatal("raw release capability escaped the server")
			}
		}
	}
	request := func(method string, id int64, token string, want int) ProfileChangeProposal {
		t.Helper()
		url := fmt.Sprintf("/proposals/%d", id)
		if method == "POST" {
			url += "/approve"
		}
		r := httptest.NewRequest(method, url+"?review=1", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		assertSafe(w.Body.String())
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, url, w.Code, want, w.Body)
		}
		var proposal ProfileChangeProposal
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &proposal); err != nil {
				t.Fatal(err)
			}
		}
		return proposal
	}

	ctx := context.Background()
	const scope = `"media_type":"tv","tmdb_id":42,"season_number":2,"episode_number":7`
	search, err := server.ExecuteTool(ctx, "search_releases", json.RawMessage(`{`+scope+`}`), caller)
	if err != nil || len(search.ReleaseCandidates) != 2 || searches.Load() != 1 {
		t.Fatalf("search failed: %v, searches=%d", err, searches.Load())
	}
	assertSafe(search.Text)
	var reviews [2]ProfileChangeProposal
	for i, candidate := range search.ReleaseCandidates {
		if candidate.Reference != releaseGUIDReference(guids[i]) || !strings.Contains(search.Text, candidate.Reference) || candidate.IndexerID != 9 {
			t.Fatal("search did not return the exact one-way reference and indexer")
		}
		input := fmt.Sprintf(`{%s,"guid":%q,"indexer_id":%d}`, scope, candidate.Reference, candidate.IndexerID)
		p, err := server.ExecuteTool(ctx, "grab_release", json.RawMessage(input), caller)
		if err != nil || p.PendingApproval <= 0 {
			t.Fatalf("grab preview %d: %v", i, err)
		}
		assertSafe(p.Text)
		reviews[i] = request("GET", p.PendingApproval, session.AccessToken, 200)
		diff := strings.Join(reviews[i].Diff, "\n")
		if !strings.Contains(diff, candidate.Reference) || strings.Contains(diff, search.ReleaseCandidates[1-i].Reference) ||
			!strings.Contains(p.Text, candidate.Reference) || !strings.Contains(diff, "Indexer: Test Indexer (#9). Quality: HDTV. Protocol: usenet. Size: 4096 bytes.") {
			t.Errorf("candidate %d: want its exact reference %q in the review, got %q", i, candidate.Reference, diff)
		}
	}
	if reviews[0].ID == reviews[1].ID || slices.Equal(reviews[0].Diff, reviews[1].Diff) {
		t.Error("identical release metadata produced indistinguishable reviews")
	}
	request("POST", reviews[1].ID, "", 401)
	if len(writes.all()) != 0 || searches.Load() != 3 {
		t.Fatalf("before approval: writes=%d searches=%d", len(writes.all()), searches.Load())
	}
	approved := request("POST", reviews[1].ID, session.AccessToken, 200)
	if approved.Status != profileProposalStatusApplied || searches.Load() != 4 || len(writes.all()) != 1 {
		t.Fatalf("approval: status=%s searches=%d writes=%d", approved.Status, searches.Load(), len(writes.all()))
	}
	request("POST", reviews[1].ID, session.AccessToken, 409)
	dropFirst.Store(true)
	request("POST", reviews[0].ID, session.AccessToken, 409)
	calls := writes.all()
	if len(calls) != 1 || calls[0].Method != "POST" || calls[0].URI != "/api/v3/release" || searches.Load() != 5 {
		t.Fatalf("expected one grab and fresh searches on decisions: writes=%d searches=%d", len(calls), searches.Load())
	}
	body := decodeBody(t, calls[0].Body)
	if len(body) != 2 || body["guid"] != guids[1] || body["indexerId"] != float64(9) {
		t.Fatal("grab did not dispatch the chosen GUID/indexer tuple exactly")
	}
}

func TestGrabReleaseReviewIdentifiesSameTitleLibraryTargets(t *testing.T) {
	const title = "Same Title (2026) · library ID #%d"
	for _, tc := range []struct{ name, service, scope, target string }{
		{"movie", "radarr", `"media_type":"movie","tmdb_id":50%d`, title},
		{"season", "sonarr", `"media_type":"tv","tmdb_id":50%d,"season_number":2`, title + ", season 2"},
		{"episode", "sonarr", `"media_type":"tv","tmdb_id":50%d,"season_number":2,"episode_number":7`, title + ", season 2, episode 7 (episode ID #5%[1]d)"},
		{"book", "chaptarr", `"media_type":"book","book_id":%d`, title},
		{"album", "lidarr", `"media_type":"music","album_id":%d`, title},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const records = `[{"id":7,"tmdbId":507,"title":"Same Title","year":2026},{"id":8,"tmdbId":508,"title":"Same Title","year":2026}]`
			const releases = `[{"guid":"private-capability","title":"Same Release","indexerId":9}]`
			writes := &callRecorder{}
			arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					writes.record(r)
					return
				}
				switch r.URL.Path {
				case "/api/v3/movie", "/api/v3/series":
					fmt.Fprint(w, records)
				case "/api/v3/episode":
					fmt.Fprintf(w, `[{"id":5%[1]s,"seriesId":%[1]s,"seasonNumber":2,"episodeNumber":7}]`, r.URL.Query().Get("seriesId"))
				case "/api/v1/book/7", "/api/v1/book/8", "/api/v1/album/7", "/api/v1/album/8":
					fmt.Fprintf(w, `{"id":%s,"title":"Same Title","releaseDate":"2026-02-01T00:00:00Z"}`, path.Base(r.URL.Path))
				case "/api/v3/release", "/api/v1/release":
					fmt.Fprint(w, releases)
				default:
					t.Errorf("unexpected read: %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(arr.Close)
			server := newDefaultInstanceToolServer(t, map[string]string{tc.service: arr.URL})
			ctx := context.Background()
			caller := externalProfileCallContext()
			for _, id := range []int{7, 8} {
				scope := fmt.Sprintf(tc.scope, id)
				search, err := server.ExecuteTool(ctx, "search_releases", json.RawMessage(`{`+scope+`}`), caller)
				if err != nil || len(search.ReleaseCandidates) != 1 {
					t.Fatalf("release search for #%d: %v", id, err)
				}
				ref := search.ReleaseCandidates[0].Reference
				raw := json.RawMessage(fmt.Sprintf(`{%s,"guid":%q,"indexer_id":9}`, scope, ref))
				p, err := server.ExecuteTool(ctx, "grab_release", raw, caller)
				if err != nil || p.PendingApproval <= 0 || len(writes.all()) != 0 {
					t.Fatalf("preview for #%d: err=%v writes=%d", id, err, len(writes.all()))
				}
				stored, err := server.profileProposals.get(p.PendingApproval)
				want := fmt.Sprintf(tc.target, id)
				diff := strings.Join(stored.Diff, "\n")
				if err != nil || stored.ProfileName != want || !strings.Contains(diff, want) || !strings.Contains(diff, ref) ||
					!strings.Contains(p.Text, want) || strings.Contains(diff+p.Text, "private-capability") {
					t.Errorf("want target %q and safe reference, got %q, %v", want, diff, err)
				}
			}
		})
	}
}

func TestReleaseSearchHidesCapabilityAndGrabResolvesFreshOnAuthoritativeInstance(t *testing.T) {
	const rawGUID = "https://indexer.invalid/download/opaque-signed-path-sentinel?token=capability-sentinel"
	const targetInstanceID = "radarr-target"

	var targetSearches atomic.Int32
	var targetGrabs atomic.Int32
	grabbedGUID := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			if tmdbID := r.URL.Query().Get("tmdbId"); tmdbID != "" && tmdbID != "42" {
				t.Errorf("movie lookup query = %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 71, "tmdbId": 42, "title": "Scoped Movie " + rawGUID, "year": 2026}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/release":
			targetSearches.Add(1)
			if r.URL.Query().Get("movieId") != "71" {
				t.Errorf("release search query = %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"guid": rawGUID, "indexerId": 9, "indexer": "Scoped Indexer", "title": "Scoped.Movie.2026 " + rawGUID,
				"size": 1234, "protocol": "usenet", "quality": map[string]any{"quality": map[string]any{"name": "WEBDL-1080p"}},
				"rejected": true, "rejections": []string{"untrusted metadata repeated " + rawGUID},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/release":
			targetGrabs.Add(1)
			var body struct {
				GUID      string `json:"guid"`
				IndexerID int    `json:"indexerId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode grab body: %v", err)
			}
			if body.IndexerID != 9 {
				t.Errorf("grab indexer_id = %d, want 9", body.IndexerID)
			}
			grabbedGUID <- body.GUID
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer target.Close()

	var decoyRequests atomic.Int32
	decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		decoyRequests.Add(1)
		http.Error(w, "wrong instance", http.StatusTeapot)
	}))
	defer decoy.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer database.Close()
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x52}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	store := instance.NewStore(database, cipher)
	for _, inst := range []*instance.Instance{
		{ID: "radarr-default", ServiceType: "radarr", Name: "Decoy", URL: decoy.URL, APIKey: "decoy", IsDefault: true},
		{ID: targetInstanceID, ServiceType: "radarr", Name: "Target", URL: target.URL, APIKey: "target"},
	} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("create instance %s: %v", inst.ID, err)
		}
	}
	toolServer := NewToolServer(nil, nil, instance.NewRegistry(store), nil)
	installReviewTestActor(t, toolServer, database)
	callCtx := CallContext{Role: auth.RoleAdmin, TrustedInternal: true, InstanceID: targetInstanceID}

	searchInput := json.RawMessage(`{"media_type":"movie","tmdb_id":42}`)
	searchResult, err := toolServer.ExecuteTool(context.Background(), "search_releases", searchInput, callCtx)
	if err != nil {
		t.Fatalf("search_releases: %v", err)
	}
	if len(searchResult.ReleaseCandidates) != 1 {
		t.Fatalf("release candidates = %+v", searchResult.ReleaseCandidates)
	}
	reference := releaseGUIDReference(rawGUID)
	if searchResult.ReleaseCandidates[0].Reference != reference || !strings.Contains(searchResult.Text, reference) {
		t.Fatalf("search result did not contain canonical reference %q: %+v\n%s", reference, searchResult.ReleaseCandidates, searchResult.Text)
	}
	candidateJSON, err := json.Marshal(searchResult.ReleaseCandidates)
	if err != nil {
		t.Fatalf("encode safe candidates: %v", err)
	}
	combined := searchResult.Text + string(candidateJSON)
	for _, sentinel := range []string{rawGUID, "opaque-signed-path-sentinel", "capability-sentinel"} {
		if strings.Contains(combined, sentinel) {
			t.Fatalf("search ToolResult leaked release capability sentinel %q: %s", sentinel, combined)
		}
	}

	grabInput, err := json.Marshal(map[string]any{
		"media_type": "movie", "guid": reference, "indexer_id": 9, "tmdb_id": 42, "instance_id": targetInstanceID,
	})
	if err != nil {
		t.Fatalf("encode grab input: %v", err)
	}
	if preview, err := previewAndApproveForTest(toolServer, context.Background(), "grab_release", grabInput, interactiveActionTestCaller()); err != nil || strings.Contains(preview.Text, "opaque-signed-path-sentinel") {
		t.Fatalf("grab_release: %v", err)
	}
	if got := <-grabbedGUID; got != rawGUID {
		t.Fatalf("dispatched guid = %q, want fresh raw capability", got)
	}
	if got := targetSearches.Load(); got != 3 {
		t.Fatalf("target release searches = %d, want initial + preview + fresh pre-dispatch search", got)
	}
	if got := targetGrabs.Load(); got != 1 {
		t.Fatalf("target grabs = %d, want 1", got)
	}
	if got := decoyRequests.Load(); got != 0 {
		t.Fatalf("default/decoy instance received %d request(s)", got)
	}
}

// grab_release's music arm can only accept a reference that search_releases
// minted, so a search_releases that refused music left every album grab dead
// (via MCP and via the remediation agent, whose candidates bind to the search
// result). This drives the whole chain on a fake Lidarr.
func TestMusicReleaseSearchMintsTheReferenceGrabReleaseNeeds(t *testing.T) {
	const rawGUID = "https://indexer.invalid/album/opaque-signed-path-sentinel?token=capability-sentinel"
	const lidarrInstanceID = "lidarr-target"

	var searches atomic.Int32
	grabbedGUID := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/album/77":
			_, _ = w.Write([]byte(`{"id":77,"title":"Test Album","artistId":1}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/release":
			searches.Add(1)
			if r.URL.Query().Get("albumId") != "77" {
				t.Errorf("release search query = %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"guid": rawGUID, "indexerId": 9, "indexer": "Scoped Indexer", "title": "Scoped.Album.2026 " + rawGUID,
				"size": 1234, "protocol": "torrent", "seeders": 12, "leechers": 1, "ageHours": 48.0,
				"rejected": true, "rejections": []string{"untrusted metadata repeated " + rawGUID},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/release":
			var body struct {
				GUID      string `json:"guid"`
				IndexerID int    `json:"indexerId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode grab body: %v", err)
			}
			if body.IndexerID != 9 {
				t.Errorf("grab indexer_id = %d, want 9", body.IndexerID)
			}
			grabbedGUID <- body.GUID
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer target.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer database.Close()
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x53}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	store := instance.NewStore(database, cipher)
	if err := store.Create(&instance.Instance{ID: lidarrInstanceID, ServiceType: "lidarr", Name: "Music", URL: target.URL, APIKey: "target"}); err != nil {
		t.Fatalf("create instance: %v", err)
	}
	toolServer := NewToolServer(nil, nil, instance.NewRegistry(store), nil)
	installReviewTestActor(t, toolServer, database)
	callCtx := CallContext{Role: auth.RoleAdmin, TrustedInternal: true, InstanceID: lidarrInstanceID}

	// A music search is scoped by album_id alone; a stray title id is refused
	// before any indexer is asked.
	crossScoped, err := toolServer.ExecuteTool(context.Background(), "search_releases", json.RawMessage(`{"media_type":"music","album_id":77,"tmdb_id":42}`), callCtx)
	if err != nil {
		t.Fatalf("cross-scoped search_releases: %v", err)
	}
	if !strings.Contains(crossScoped.Text, "requires only a positive album_id") || searches.Load() != 0 {
		t.Fatalf("cross-scoped search = %q (searches %d), want a refusal before any search", crossScoped.Text, searches.Load())
	}

	searchResult, err := toolServer.ExecuteTool(context.Background(), "search_releases", json.RawMessage(`{"media_type":"music","album_id":77}`), callCtx)
	if err != nil {
		t.Fatalf("search_releases: %v", err)
	}
	reference := releaseGUIDReference(rawGUID)
	if len(searchResult.ReleaseCandidates) != 1 || searchResult.ReleaseCandidates[0].Reference != reference {
		t.Fatalf("release candidates = %+v, want the one-way reference %q", searchResult.ReleaseCandidates, reference)
	}
	if !strings.Contains(searchResult.Text, reference) || !strings.Contains(searchResult.Text, "media_type=music, and album_id=77") ||
		!strings.Contains(searchResult.Text, "(12 seeders / 1 leechers)") {
		t.Fatalf("search text = %q", searchResult.Text)
	}
	candidateJSON, err := json.Marshal(searchResult.ReleaseCandidates)
	if err != nil {
		t.Fatalf("encode safe candidates: %v", err)
	}
	combined := searchResult.Text + string(candidateJSON)
	for _, sentinel := range []string{rawGUID, "opaque-signed-path-sentinel", "capability-sentinel"} {
		if strings.Contains(combined, sentinel) {
			t.Fatalf("search ToolResult leaked release capability sentinel %q: %s", sentinel, combined)
		}
	}

	grabInput, err := json.Marshal(map[string]any{
		"media_type": "music", "guid": reference, "indexer_id": 9, "album_id": 77, "instance_id": lidarrInstanceID,
	})
	if err != nil {
		t.Fatalf("encode grab input: %v", err)
	}
	if preview, err := previewAndApproveForTest(toolServer, context.Background(), "grab_release", grabInput, interactiveActionTestCaller()); err != nil || strings.Contains(preview.Text, "opaque-signed-path-sentinel") {
		t.Fatalf("grab_release: %v", err)
	}
	if got := <-grabbedGUID; got != rawGUID {
		t.Fatalf("dispatched guid = %q, want fresh raw capability", got)
	}
	if got := searches.Load(); got != 3 {
		t.Fatalf("release searches = %d, want initial + preview + fresh pre-dispatch search", got)
	}
}

func TestResolveFreshReleaseGUIDFailsClosed(t *testing.T) {
	const raw = "opaque-capability"
	reference := releaseGUIDReference(raw)

	for name, input := range map[string]struct {
		reference string
		indexerID int
		releases  []releaseCapability
	}{
		"raw reference":    {reference: raw, indexerID: 7, releases: []releaseCapability{{guid: raw, indexerID: 7}}},
		"uppercase digest": {reference: strings.ToUpper(reference), indexerID: 7, releases: []releaseCapability{{guid: raw, indexerID: 7}}},
		"wrong indexer":    {reference: reference, indexerID: 8, releases: []releaseCapability{{guid: raw, indexerID: 7}}},
		"wrong scope":      {reference: reference, indexerID: 7, releases: []releaseCapability{{guid: "other", indexerID: 7}}},
		"ambiguous":        {reference: reference, indexerID: 7, releases: []releaseCapability{{guid: raw, indexerID: 7}, {guid: raw, indexerID: 7}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := resolveFreshReleaseGUID(input.reference, input.indexerID, input.releases); err == nil {
				t.Fatal("unsafe release selector was accepted")
			}
		})
	}

	got, err := resolveFreshReleaseGUID(reference, 7, []releaseCapability{{guid: raw, indexerID: 7}})
	if err != nil || got != raw {
		t.Fatalf("unique fresh resolution = %q, %v", got, err)
	}
}

func TestSanitizeToolResultCanonicalizesRawReleaseCandidateReference(t *testing.T) {
	const raw = "opaque/signed-path-capability-sentinel"
	result := &ToolResult{
		Text: "untrusted tool text repeated " + raw,
		ReleaseCandidates: []ReleaseCandidate{{
			Reference: raw,
			Title:     "untrusted candidate metadata repeated " + raw,
		}},
	}
	sanitizeToolResult(result)
	if got := result.ReleaseCandidates[0].Reference; got != releaseGUIDReference(raw) || strings.Contains(got, "capability-sentinel") {
		t.Fatalf("candidate boundary reference = %q", got)
	}
	if combined := result.Text + result.ReleaseCandidates[0].Title; strings.Contains(combined, raw) || strings.Contains(combined, "capability-sentinel") {
		t.Fatalf("ToolResult boundary leaked release capability: %s", combined)
	}
}
