package request

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

func TestReadDestinationRootsRejectsUnverifiedCatalogs(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"unsuccessful response with plausible body", 503, `[{"id":1,"path":"/movies"}]`},
		{"missing catalog", 200, `null`},
		{"trailing JSON", 200, `[{"id":1,"path":"/movies"}]{}`},
		{"duplicate ID", 200, `[{"id":1,"path":"/a"},{"id":1,"path":"/b"}]`},
		{"duplicate path", 200, `[{"id":1,"path":"/a"},{"id":2,"path":"/a"}]`},
		{"blank path", 200, `[{"id":1,"path":" "}]`},
		{"invalid ID", 200, `[{"id":0,"path":"/a"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			if roots, err := readMovieRoots(radarr.NewClient(server.URL, "fixture")); roots != nil || err != errDestinationUnreadable {
				t.Fatalf("accepted unverified catalog: %v (%v)", roots, err)
			}
			if roots, err := readTVRoots(sonarr.NewClient(server.URL, "fixture")); roots != nil || err != errDestinationUnreadable {
				t.Fatalf("accepted unverified Sonarr catalog: %v (%v)", roots, err)
			}
		})
	}
}

func TestDestinationPolicyKeepsProviderPathsAndSelectsOnlyAtIntake(t *testing.T) {
	win := destinationRoot{7, `C:\Fixture\Movies\`}
	network := destinationRoot{8, `\\nas\media\Archive`}
	fallback := destinationRoot{1, `/fixture/default`}
	cfg := destinationConfig{Service: "radarr", InstanceID: "one", Policy: destinationPolicy{
		Scope: destinationRestricted, Choose: true, Revision: 1, Allowed: []destinationRoot{network, win},
	}}
	roots := []destinationRoot{fallback, win, network}
	automatic, err := cfg.automatic(roots)
	if err != nil || automatic != win {
		t.Fatalf("automatic should use first eligible provider root: %v (%v)", automatic, err)
	}
	cfg.Default = &fallback
	automatic, err = cfg.automatic(roots)
	if err != nil || automatic != win {
		t.Fatalf("healthy excluded default should use stable eligible root: %v (%v)", automatic, err)
	}
	saved := savedDestination{InstanceID: "one", Original: network, Effective: network, Source: "requester", Scope: destinationRestricted}
	cfg.Default = &win
	if err := cfg.checkRoot(saved, roots); err != nil {
		t.Fatalf("new default invalidated deliberately saved network path: %v", err)
	}
	if !movieAtRoot(&radarr.MovieLocation{Path: network.Path + `\Movie`}, network) ||
		movieAtRoot(&radarr.MovieLocation{Path: network.Path + `-other\Movie`}, network) {
		t.Fatal("lost-response reconciliation did not verify an exact root")
	}
	if err := cfg.checkRoot(saved, []destinationRoot{{18, network.Path}, win}); err != errDestinationMissing {
		t.Fatalf("recreated root accepted: %v", err)
	}
	if _, err := cfg.automatic([]destinationRoot{fallback, network}); err != errDestinationMissing {
		t.Fatalf("missing configured default silently substituted: %v", err)
	}
	cfg.Generation++
	if err := cfg.checkRoot(saved, roots); err != errDestinationChanged {
		t.Fatalf("repointed instance reused destination evidence: %v", err)
	}
}
