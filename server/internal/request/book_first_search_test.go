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
		name, bookExtra, other, queue    string
		files, want                      int
		commandFails                     bool
		changedMonitored, changedHistory bool
	}{
		{name: "explicit null", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1},
		{name: "prior search", bookExtra: `,"lastSearchTime":"2026-01-01T00:00:00Z"`, queue: `{"totalRecords":0,"records":[]}`},
		{name: "old server unknown history", queue: `{"totalRecords":0,"records":[]}`},
		{name: "file already present", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, files: 1},
		{name: "in queue", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[{"id":9,"bookId":71}]}`},
		{name: "incomplete queue", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[]}`},
		{name: "unknown queue identity", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":1,"records":[{"id":9,"bookId":0}]}`},
		{name: "ambiguous queue target first", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":2,"records":[{"id":9,"bookId":71},{"id":10,"bookId":0}]}`},
		{name: "ambiguous queue target last", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":2,"records":[{"id":10,"bookId":0},{"id":9,"bookId":71}]}`},
		{name: "lost response with monitor changed", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1, commandFails: true, changedMonitored: true},
		{name: "lost response with timestamp removed", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1, commandFails: true, changedHistory: true},
		{name: "lost response never replayed", bookExtra: `,"lastSearchTime":null`, queue: `{"totalRecords":0,"records":[]}`, want: 1, commandFails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var commands atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "GET" && r.URL.Path == "/api/v1/book":
					monitored, extra := true, tc.bookExtra
					if commands.Load() > 0 {
						if tc.changedMonitored {
							monitored = false
						}
						if tc.changedHistory {
							extra = ""
						}
					}
					fmt.Fprintf(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":%t,"statistics":{"bookFileCount":%d}%s}]`, monitored, tc.files, extra)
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
			req := func() *CreateRequest {
				return &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
			}
			if tc.name == "ambiguous queue target first" || tc.name == "ambiguous queue target last" {
				admin := createTestAdmin(t, svc)
				quotaLimit(t, svc, admin, uid, "book", "ebook", 0)
				preview, err := svc.PreviewRequest(uid, req())
				if err != nil || preview.Fits {
					t.Fatalf("ambiguous queue preview=%+v err=%v", preview, err)
				}
				_, err = svc.CreateMediaRequest(uid, req())
				quotaMustExceed(t, err)
				if commands.Load() != 0 || quotaRows(t, svc, "request_dispatch") != 0 {
					t.Fatal("ambiguous queue bypassed zero allowance")
				}
				quotaLimit(t, svc, admin, uid, "book", "ebook", 1)
			}
			out, err := svc.createAndDispatchForTest(uid, req())
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "ambiguous queue target first" || tc.name == "ambiguous queue target last" {
				if len(out.Delivery) != 1 || out.Delivery[0].State == "complete" {
					t.Fatalf("ambiguous queue accepted: %+v", out.Delivery)
				}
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

func TestMonitoredBookFirstSearchQuotaApprovalOrder(t *testing.T) {
	for _, sweepFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(sweepFirst), func(t *testing.T) {
			var commands atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/book":
					fmt.Fprint(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
				case "/api/v1/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				case "/api/v1/command":
					commands.Add(1)
					fmt.Fprint(w, `{"id":45}`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc, uid := newChaptarrBookTestService(t, srv.URL)
			admin := createTestAdmin(t, svc)
			if err := svc.SetGlobalSettings(GlobalSettings{RequireApproval: true, DefaultSeasonScope: SeasonScopeAll}); err != nil {
				t.Fatal(err)
			}
			req := func() *CreateRequest {
				return &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
			}
			quotaLimit(t, svc, admin, uid, "book", "ebook", 0)
			preview, err := svc.PreviewRequest(uid, req())
			if err != nil || preview.Fits {
				t.Fatalf("zero preview %+v %v", preview, err)
			}
			_, err = svc.CreateMediaRequest(uid, req())
			quotaMustExceed(t, err)
			quotaLimit(t, svc, admin, uid, "book", "ebook", 1)
			preview, err = svc.PreviewRequest(uid, req())
			if err != nil || !preview.Fits {
				t.Fatalf("preview %+v %v", preview, err)
			}
			requested := 0
			for _, a := range preview.Allowances {
				if a.MediaType == "book" && a.BookFormat == "ebook" {
					requested = a.RequestedUnits
				}
			}
			if requested != 1 {
				t.Fatalf("preview=%d", requested)
			}
			out, err := svc.CreateMediaRequest(uid, req())
			if err != nil || out.Status != StatusPending {
				t.Fatalf("create %+v %v", out, err)
			}
			res, err := svc.db.Exec(`INSERT INTO users(username,password_hash,role) VALUES('reader2','','user')`)
			if err != nil {
				t.Fatal(err)
			}
			second, _ := res.LastInsertId()
			if _, err = svc.db.Exec(`INSERT INTO user_instance_grants(user_id,instance_id) VALUES(?,?)`, second, out.InstanceID); err != nil {
				t.Fatal(err)
			}
			quotaLimit(t, svc, admin, second, "book", "ebook", 0)
			preview, err = svc.PreviewRequest(second, req())
			if err != nil || !preview.Fits {
				t.Fatalf("shared preview %+v %v", preview, err)
			}
			if _, err = svc.CreateMediaRequest(second, req()); err != nil {
				t.Fatal(err)
			}
			if quotaUsed(t, svc, uid, "book", "ebook") != 1 || quotaUsed(t, svc, second, "book", "ebook") != 0 {
				t.Fatal("shared quota accounting")
			}
			if sweepFirst {
				svc.reconcileBookApprovals(context.Background())
			}
			if commands.Load() != 0 {
				t.Fatal("searched without approval")
			}
			if _, err = svc.ApproveRequest(admin, out.RequestID, nil); err != nil {
				t.Fatal(err)
			}
			svc.SweepDispatch(context.Background())
			if commands.Load() != 1 || quotaUsed(t, svc, uid, "book", "ebook") != 1 || quotaUsed(t, svc, second, "book", "ebook") != 0 {
				t.Fatalf("approved searches=%d", commands.Load())
			}
		})
	}
}

func TestMonitoredBookSearchRevokedGrantDoesNotClaim(t *testing.T) {
	var commands, queues atomic.Int32
	var svc *Service
	var uid int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/queue":
			if queues.Add(1) == 1 {
				if _, e := svc.db.Exec(`DELETE FROM user_instance_grants WHERE user_id=?`, uid); e != nil {
					t.Error(e)
				}
			}
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			fmt.Fprint(w, `{"id":45}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid = newChaptarrBookTestService(t, srv.URL)
	out, err := svc.CreateMediaRequest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
	if err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	var phase string
	if err := svc.db.QueryRow(`SELECT book_search_phase FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if commands.Load() != 0 || phase != "" {
		t.Fatalf("revoked command=%d phase=%s", commands.Load(), phase)
	}
	if _, err = svc.db.Exec(`INSERT INTO user_instance_grants(user_id,instance_id) VALUES(?,?)`, uid, out.InstanceID); err != nil {
		t.Fatal(err)
	}
	svc = NewService(svc.db, svc.registry, nil, nil)
	if _, err = svc.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 1 {
		t.Fatalf("restored access commands=%d", commands.Load())
	}
}

func TestMonitoredBookFirstSearchOmittedHistoryNeedsPositiveCapability(t *testing.T) {
	var books []chaptarr.Book
	if err := json.Unmarshal([]byte(`[{"id":71,"statistics":{"bookFileCount":0}},{"id":72,"lastSearchTime":null}]`), &books); err != nil {
		t.Fatal(err)
	}
	if bookFirstSearchEligible(books, books[0]) {
		t.Fatal("missing history plus null is not capability proof")
	}
}
