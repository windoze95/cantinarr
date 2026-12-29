package request

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Only a fictional loopback catalog and command sink are used.
func TestMonitoredUnsearchedBookRequestStartsOneSearch(t *testing.T) {
	var searches atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/book":
			// The API omits null timestamps. Another record proves the
			// field is supported on this library's response.
			_, _ = w.Write([]byte(`[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0}},{"id":72,"title":"Other Fixture","foreignBookId":"other-fixture","mediaType":"ebook","lastSearchTime":"2026-01-01T00:00:00Z","monitored":true,"statistics":{"bookFileCount":0}}]`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/queue":
			_, _ = w.Write([]byte(`{"totalRecords":0,"records":[]}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/command":
			var body struct {
				Name    string `json:"name"`
				BookIDs []int  `json:"bookIds"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != "BookSearch" || len(body.BookIDs) != 1 || body.BookIDs[0] != 71 {
				t.Errorf("unexpected command: %+v %v", body, err)
				http.Error(w, "unexpected", 400)
				return
			}
			searches.Add(1)
			_, _ = w.Write([]byte(`{"id":45}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	svc, uid := newChaptarrBookTestService(t, upstream.URL)
	for n := 0; n < 2; n++ {
		out, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
		if err != nil || out.Status != StatusRequested {
			t.Fatalf("request %d: %+v %v", n, out, err)
		}
		// The second submission sees the same mocked stale book timestamp.
		// A durable prior command marker, not a refreshed timestamp, prevents replay.
		svc = NewService(svc.db, svc.registry, nil, nil)
	}
	if got := searches.Load(); got != 1 {
		t.Fatalf("search commands = %d, want exactly one", got)
	}
}

func TestMonitoredBookFirstSearchRequiresKnownZeroFiles(t *testing.T) {
	for _, payload := range []string{
		`{"lastSearchTime":null}`,
		`{"statistics":{},"lastSearchTime":null}`,
		`{"statistics":{"bookFileCount":null},"lastSearchTime":null}`,
		`{"statistics":{"bookFileCount":-1},"lastSearchTime":null}`,
	} {
		var book chaptarr.Book
		if err := json.Unmarshal([]byte(payload), &book); err != nil {
			t.Fatal(err)
		}
		if bookFirstSearchEligible([]chaptarr.Book{book}, book) {
			t.Fatalf("unknown count accepted: %s", payload)
		}
	}
}

func TestMonitoredBookFirstSearchGuards(t *testing.T) {
	cases := []struct {
		name, bookExtra, other, queue string
		files, want                   int
		commandFails                  bool
	}{
		{name: "explicit null", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1},
		{name: "prior search", bookExtra: `,"lastSearchTime":"2026-01-01T00:00:00Z"`, queue: `{"totalRecords":0,"records":[]}`},
		{name: "old server unknown history", queue: `{"totalRecords":0,"records":[]}`},
		{name: "file already present", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, files: 1},
		{name: "in queue", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[{"id":9,"bookId":71}]}`},
		{name: "incomplete queue", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[]}`},
		{name: "unknown queue identity", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[{"id":9,"bookId":0}]}`},
		{name: "lost response never replayed", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1, commandFails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var commands atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "GET" && r.URL.Path == "/api/v1/book":
					fmt.Fprintf(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":%d}%s}]`, tc.files, tc.bookExtra)
				case r.Method == "GET" && r.URL.Path == "/api/v1/queue":
					_, _ = w.Write([]byte(tc.queue))
				case r.Method == "POST" && r.URL.Path == "/api/v1/command":
					commands.Add(1)
					if tc.commandFails {
						http.Error(w, "fictional unconfirmed response", 500)
						return
					}
					_, _ = w.Write([]byte(`{"id":45}`))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc, uid := newChaptarrBookTestService(t, srv.URL)
			out, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
			if err != nil {
				t.Fatal(err)
			}
			if tc.commandFails {
				if len(out.Delivery) != 1 || out.Delivery[0].Code != "book_search_uncertain" || out.Delivery[0].State != "attention" {
					t.Fatalf("lost response: %+v", out.Delivery)
				}
				svc = NewService(svc.db, svc.registry, nil, nil)
				if _, err := svc.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
					t.Fatal(err)
				}
				svc.SweepDispatch(context.Background())
				state, err := svc.deliveryStates(out.RequestID)
				if err != nil || len(state) != 1 || state[0].Code != "book_search_uncertain" {
					t.Fatalf("retry: %+v %v", state, err)
				}
			}
			if got := int(commands.Load()); got != tc.want {
				t.Fatalf("commands=%d want=%d", got, tc.want)
			}
		})
	}
}
