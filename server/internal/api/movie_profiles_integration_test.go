package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/instance"
)

func TestMovieProfileSettingsRoutes(t *testing.T) {
	h := newRBACRouterHarness(t, false)
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			fmt.Fprint(w, `[{"id":1,"name":"4K"},{"id":7,"name":"720p"},{"id":8,"name":"1080p"}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie":
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected Radarr call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer radarr.Close()
	store := instance.NewStore(h.database, h.cipher)
	movies := &instance.Instance{ServiceType: "radarr", Name: "Movies", URL: radarr.URL, APIKey: "fixture"}
	if err := store.Create(movies); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGrants(h.requesterID, map[string][]string{"radarr": {movies.ID}}); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf("/api/admin/users/%d/request-settings", h.requesterID)
	profiles := settings + "/radarr/" + movies.ID + "/profiles"
	put := func(path, token, body string, want int) {
		t.Helper()
		rec := serveRBACRequestWithBody(h.router, http.MethodPut, path, token, body)
		if rec.Code != want {
			t.Fatalf("PUT %s = %d %s, want %d", path, rec.Code, rec.Body.String(), want)
		}
	}
	put(profiles, h.requesterToken, `{"allowed_profile_ids":[7,8]}`, http.StatusForbidden)
	put(profiles, h.adminToken, `{}`, http.StatusBadRequest)
	put(profiles, h.adminToken, `{"allowed_profile_ids":[7,8]}`, http.StatusNoContent)
	put(settings, h.adminToken, `{"allow_quality_choice":true}`, http.StatusOK)
	rec := serveRBACRequest(h.router, http.MethodGet, settings, h.adminToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"radarr_profile_restrictions":true`) {
		t.Fatalf("editor capability = %d %s", rec.Code, rec.Body.String())
	}
	rec = serveRBACRequest(h.router, http.MethodGet, profiles, h.adminToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"allowed_profile_ids":[7,8]`) {
		t.Fatalf("editor view = %d %s", rec.Code, rec.Body.String())
	}
	options := "/api/requests/options?media_type=movie&instance_id=" + movies.ID
	rec = serveRBACRequest(h.router, http.MethodGet, options, h.requesterToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"720p"`) ||
		!strings.Contains(rec.Body.String(), `"1080p"`) || strings.Contains(rec.Body.String(), `"4K"`) {
		t.Fatalf("restricted options = %d %s", rec.Code, rec.Body.String())
	}
	rec = serveRBACRequestWithBody(h.router, http.MethodPost, "/api/requests", h.requesterToken,
		fmt.Sprintf(`{"media_type":"movie","tmdb_id":550,"instance_id":%q,"quality_profile_id":1}`, movies.ID))
	if rec.Code != http.StatusConflict {
		t.Fatalf("disallowed movie create = %d %s", rec.Code, rec.Body.String())
	}
	put(profiles, h.adminToken, `{"allowed_profile_ids":[]}`, http.StatusNoContent)
	rec = serveRBACRequest(h.router, http.MethodGet, options, h.requesterToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"4K"`) {
		t.Fatalf("unrestricted options after clear = %d %s", rec.Code, rec.Body.String())
	}
}
