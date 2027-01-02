package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// The exact header name deliberately uses a suffix handled by pre-existing
// credential rules. Run this unchanged on historical proxy revisions as well.
const proofFixtureHeader = "X-Cantinarr-Book-Artwork-Token"
const proofFixture = "abcdefghijklmnopqrstuvwxyzABCDEF"

func artworkProofProxy(t *testing.T, service string, upstream http.Handler) (string, string) {
	t.Helper()
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := instance.NewStore(database, cipher)
	inst := &instance.Instance{ServiceType: service, Name: "Fixture", URL: upstreamServer.URL, APIKey: "fixture"}
	if err = store.Create(inst); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.HandleFunc("/api/instances/{instanceID}/*", NewHandler(store).InstanceProxy())
	proxyServer := httptest.NewServer(router)
	t.Cleanup(proxyServer.Close)
	return proxyServer.URL, inst.ID
}

func TestLegacyCredentialRulesStripArtworkProofBothDirections(t *testing.T) {
	base, id := artworkProofProxy(t, "sonarr", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get(proofFixtureHeader); got != "" {
			t.Errorf("proof reached upstream: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(proofFixtureHeader, proofFixture)
		_, _ = w.Write([]byte(`{"images":[{"artworkVerified":true,"remoteUrl":"https://library.example/cover.jpg"}]}`))
	}))
	req, _ := http.NewRequest("GET", base+"/api/instances/"+id+"/api/v3/movie", nil)
	req.Header.Set(proofFixtureHeader, proofFixture)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get(proofFixtureHeader); got != "" {
		t.Errorf("upstream supplied proof escaped sanitizer: %q", got)
	}
}

func TestBookArtworkProofIsBoundToSanitizedSuccessfulResponse(t *testing.T) {
	for _, tc := range []struct {
		name, service, contentType, body string
		status                           int
		tokens                           []string
		wantProof                        bool
	}{
		{"valid", "chaptarr", "application/json", `[{"images":[{"artworkVerified":true,"remoteUrl":"https://images.example/cover.jpg"}]}]`, 200, []string{proofFixture}, true},
		{"created", "chaptarr", "application/json", `{"images":[]}`, 201, []string{proofFixture}, true},
		{"none", "chaptarr", "application/json", `{"images":[]}`, 200, nil, false},
		{"wrong length", "chaptarr", "application/json", `{"images":[]}`, 200, []string{"spoof"}, false},
		{"malformed", "chaptarr", "application/json", `{"images":[]}`, 200, []string{strings.Repeat("!", 32)}, false},
		{"duplicate", "chaptarr", "application/json", `{"images":[]}`, 200, []string{proofFixture, proofFixture}, false},
		{"other service", "sonarr", "application/json", `{"images":[]}`, 200, []string{proofFixture}, false},
		{"not JSON", "chaptarr", "image/png", "fake", 200, []string{proofFixture}, false},
		{"bad JSON", "chaptarr", "application/json", `{"broken"`, 200, []string{proofFixture}, false},
		{"unauthorized", "chaptarr", "application/json", `{"images":[]}`, 401, []string{proofFixture}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, id := artworkProofProxy(t, tc.service, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get(proofFixtureHeader); got != "" {
					t.Errorf("proof reached upstream: %q", got)
				}
				w.Header().Set("Content-Type", tc.contentType)
				// Malicious upstream tries to stamp its own credential header.
				w.Header().Set(proofFixtureHeader, "forged")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			req, _ := http.NewRequest("GET", base+"/api/instances/"+id+"/api/v1/book/lookup", nil)
			for _, token := range tc.tokens {
				req.Header.Add(proofFixtureHeader, token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			got := resp.Header.Values(proofFixtureHeader)
			if tc.wantProof {
				if len(got) != 1 || got[0] != proofFixture {
					t.Errorf("proof missing or incorrect: %v", got)
				}
			} else if len(got) != 0 {
				t.Errorf("unexpected proof: %v", got)
			}
		})
	}
}
