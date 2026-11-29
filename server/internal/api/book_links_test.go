package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/instance"
)

// Exercise the real router, not just the link store: admin navigation and
// personal reads have different rules even for an administrator.
func TestBookLinkRoutesKeepTheSelectedInstance(t *testing.T) {
	h := newRBACRouterHarness(t, false)
	const ebook = `{"id":1,"authorId":8,"foreignBookId":"one","foreignEditionId":"ed:1","mediaType":"ebook","added":"2026-11-01T00:00:00Z","monitored":false,"statistics":{"bookFileCount":0}}`
	const audio = `{"id":2,"authorId":8,"foreignBookId":"two","foreignEditionId":"ed:2","mediaType":"audiobook","added":"2026-11-01T00:00:00Z","monitored":true,"statistics":{"bookFileCount":0}}`
	store := instance.NewStore(h.database, h.cipher)
	makeLibrary := func(rows string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/book" {
				t.Errorf("unexpected provider call %s %s", r.Method, r.URL.Path)
			}
			fmt.Fprint(w, rows)
		}))
		t.Cleanup(s.Close)
		i := &instance.Instance{ServiceType: "chaptarr", Name: "Library", URL: s.URL, APIKey: "test"}
		if err := store.Create(i); err != nil {
			t.Fatal(err)
		}
		if err := store.SetInstanceGrantUsers(i.ID, []int64{h.requesterID}); err != nil {
			t.Fatal(err)
		}
		return i.ID
	}
	full := makeLibrary("[" + ebook + "," + audio + "]")
	partial := makeLibrary("[" + ebook + "]")
	path := func(id string) string { return "/api/admin/instances/" + id + "/authors/8/book-links" }
	read := func(id string) string { return "/api/requests/book-links?foreign_id=one&instance_id=" + id }
	body := `{"revision":0,"ebook":"one","ebook_id":1,"audiobook":"two","audio_id":2,"copies":[` + ebook + `,` + audio + `]}`
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{"GET", read(full), "", 401},
		{"GET", read(full), h.adminToken, 403},
		{"GET", read(full), h.requesterToken, 200},
		{"POST", path(full), h.requesterToken, 403},
		{"POST", path(partial), h.adminToken, 409},
		{"POST", path(full), h.adminToken, 204},
		{"DELETE", path(full) + "/1", h.requesterToken, 403},
	} {
		resp := serveRBACRequestWithBody(h.router, tc.method, tc.path, tc.token, body)
		if resp.Code != tc.want {
			t.Fatalf("%s %s: %d want %d: %s", tc.method, tc.path, resp.Code, tc.want, resp.Body)
		}
	}
	for _, id := range []string{full, partial} {
		resp := serveRBACRequest(h.router, "GET", read(id), h.requesterToken)
		if resp.Code != 200 || resp.Header().Get("Cache-Control") != "no-store" || strings.Contains(resp.Body.String(), `"ed:2"`) != (id == full) {
			t.Fatalf("wrong instance projection: %s", resp.Body)
		}
	}
}
