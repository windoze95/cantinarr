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
			_, _ = w.Write([]byte(`{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	svc, uid := newChaptarrBookTestService(t, upstream.URL)
	for n := 0; n < 2; n++ {
		out, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", BookFirstSearch: true, ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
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
					_, _ = w.Write([]byte(`{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc, uid := newChaptarrBookTestService(t, srv.URL)
			req := func() *CreateRequest {
				return &CreateRequest{MediaType: "book", BookFirstSearch: true, ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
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
					fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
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
				return &CreateRequest{MediaType: "book", BookFirstSearch: true, ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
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
			if queues.Add(1) == 2 {
				if _, e := svc.db.Exec(`DELETE FROM user_instance_grants WHERE user_id=?`, uid); e != nil {
					t.Error(e)
				}
			}
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid = newChaptarrBookTestService(t, srv.URL)
	out, err := svc.CreateMediaRequest(uid, &CreateRequest{MediaType: "book", BookFirstSearch: true, ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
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

func TestLegacyMonitoredInterestWithZeroAllowance(t *testing.T) {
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
			fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid := newChaptarrBookTestService(t, srv.URL)
	admin := createTestAdmin(t, svc)
	quotaLimit(t, svc, admin, uid, "book", "ebook", 0)
	req := func() *CreateRequest {
		return &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
	}
	preview, err := svc.PreviewRequest(uid, req())
	if err != nil || !preview.Fits {
		t.Fatalf("legacy free preview: %+v %v", preview, err)
	}
	out, err := svc.createAndDispatchForTest(uid, req())
	if err != nil || out.Status != StatusRequested || commands.Load() != 0 || quotaUsed(t, svc, uid, "book", "ebook") != 0 {
		t.Fatalf("legacy interest: %+v err=%v commands=%d", out, err, commands.Load())
	}
}

// A legacy mixed request has no consent to search the already monitored
// sibling. A later reader cannot replay the command on the revived format.
func TestLegacyMixedBookInterestAndRevivalReceipts(t *testing.T) {
	for _, receipt := range []string{
		`{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[72]}}`,
		`{}`,
		`{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`,
		`{"id":45,"name":"BookSearch","status":"failed","body":{"bookIds":[72]}}`,
	} {
		t.Run(receipt, func(t *testing.T) {
			var commands, monitors atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/book":
					fmt.Fprintf(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null},{"id":72,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"audiobook","monitored":%t,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`, monitors.Load() > 0)
				case "/api/v1/book/monitor":
					monitors.Add(1)
					fmt.Fprint(w, `{}`)
				case "/api/v1/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				case "/api/v1/command":
					var body struct {
						Name    string
						BookIDs []int
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != "BookSearch" || len(body.BookIDs) != 1 || body.BookIDs[0] != 72 {
						t.Errorf("wrong command: %+v", body)
					}
					commands.Add(1)
					fmt.Fprint(w, receipt)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc, uid := newChaptarrBookTestService(t, srv.URL)
			admin := createTestAdmin(t, svc)
			quotaLimit(t, svc, admin, uid, "book", "ebook", 0)
			quotaLimit(t, svc, admin, uid, "book", "audiobook", 1)
			req := &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatBoth}
			preview, err := svc.PreviewRequest(uid, req)
			if err != nil || !preview.Fits {
				t.Fatalf("legacy mixed preview %+v %v", preview, err)
			}
			out, err := svc.createAndDispatchForTest(uid, req)
			if err != nil || commands.Load() != 1 || monitors.Load() != 1 || quotaUsed(t, svc, uid, "book", "ebook") != 0 || quotaUsed(t, svc, uid, "book", "audiobook") != 1 {
				t.Fatalf("legacy mixed %+v err=%v commands=%d monitors=%d", out, err, commands.Load(), monitors.Load())
			}
			var state, code, phase string
			if err := svc.db.QueryRow(`SELECT state,code,book_search_phase FROM request_dispatch WHERE request_id=? AND format='audiobook'`, out.RequestID).Scan(&state, &code, &phase); err != nil {
				t.Fatal(err)
			}
			valid := receipt == `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[72]}}`
			if valid && (state != "complete" || phase != "accepted") {
				t.Fatalf("valid receipt: %s %s %s", state, code, phase)
			}
			if !valid && (state != "attention" || code != "book_search_uncertain" || phase != "claimed") {
				t.Fatalf("invalid receipt: %s %s %s", state, code, phase)
			}
			svc = NewService(svc.db, svc.registry, nil, nil)
			second := addDeliverySubscriber(t, svc, out.InstanceID)
			quotaLimit(t, svc, admin, second, "book", "audiobook", 0)
			secondReq := &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatAudiobook, BookFirstSearch: true}
			preview, err = svc.PreviewRequest(second, secondReq)
			if err != nil || !preview.Fits {
				t.Fatalf("second reader preview %+v %v", preview, err)
			}
			if _, err := svc.createAndDispatchForTest(second, secondReq); err != nil {
				t.Fatal(err)
			}
			if commands.Load() != 1 || quotaUsed(t, svc, second, "book", "audiobook") != 0 {
				t.Fatal("replayed or charged shared search")
			}
		})
	}
}

// A zero-cost preview cannot silently become a charged acquisition.
func TestBookPreviewCostChangeRequiresReconfirmation(t *testing.T) {
	var monitored atomic.Bool
	monitored.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "GET" {
			t.Errorf("unexpected write %s", r.URL.Path)
			http.Error(w, "unexpected", 500)
			return
		}
		fmt.Fprintf(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":%t,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`, monitored.Load())
	}))
	defer srv.Close()
	svc, uid := newChaptarrBookTestService(t, srv.URL)
	req := &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook}
	preview, err := svc.PreviewRequest(uid, req)
	if err != nil || !preview.Fits {
		t.Fatalf("preview %+v %v", preview, err)
	}
	monitored.Store(false)
	req.BookQuotaMax = map[string]int{"ebook": 0}
	if _, err = svc.CreateMediaRequest(uid, req); err == nil {
		t.Fatal("stale zero cost accepted")
	}
	if quotaUsed(t, svc, uid, "book", "ebook") != 0 || quotaRows(t, svc, "request_dispatch") != 0 {
		t.Fatal("stale quote charged or saved")
	}
}

func TestBookSearchChecksPolicyAfterQueueRead(t *testing.T) {
	var svc *Service
	var uid, admin int64
	var queues, commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/queue":
			if queues.Add(1) == 2 {
				quotaLimit(t, svc, admin, uid, "book", "ebook", 0)
			}
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid = newChaptarrBookTestService(t, srv.URL)
	admin = createTestAdmin(t, svc)
	quotaLimit(t, svc, admin, uid, "book", "ebook", 1)
	out, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook, BookFirstSearch: true})
	if err != nil || commands.Load() != 0 {
		t.Fatalf("policy bypass %+v %v commands=%d", out, err, commands.Load())
	}
	if len(out.Delivery) != 1 || out.Delivery[0].Code != "book_search_policy" {
		t.Fatalf("policy outcome %+v", out.Delivery)
	}
	var phase string
	svc.db.QueryRow(`SELECT book_search_phase FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&phase)
	if phase != "" {
		t.Fatal("claim left behind without command")
	}
}

func TestBookSearchOwnerTransferChecksNewPolicy(t *testing.T) {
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
			fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, owner := newChaptarrBookTestService(t, srv.URL)
	admin := createTestAdmin(t, svc)
	quotaLimit(t, svc, admin, owner, "book", "ebook", 1)
	req := func() *CreateRequest {
		return &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook, BookFirstSearch: true}
	}
	out, err := svc.CreateMediaRequest(owner, req())
	if err != nil {
		t.Fatal(err)
	}
	successor := addDeliverySubscriber(t, svc, out.InstanceID)
	quotaLimit(t, svc, admin, successor, "book", "ebook", 0)
	if _, err = svc.db.Exec(`INSERT INTO user_request_settings(user_id,require_approval) VALUES(?,1)`, successor); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.CreateMediaRequest(successor, req()); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.DeliveryAction(context.Background(), owner, out.RequestID, "cancel", ""); err != nil {
		t.Fatal(err)
	}
	var state string
	svc.db.QueryRow(`SELECT state FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&state)
	if state != "approval" {
		t.Fatalf("transfer bypassed approval: %s", state)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 0 {
		t.Fatal("search before new approval")
	}
	if _, err = svc.ApproveRequest(admin, out.RequestID, nil); err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	var code, phase string
	svc.db.QueryRow(`SELECT code,book_search_phase FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&code, &phase)
	if commands.Load() != 0 || quotaUsed(t, svc, successor, "book", "ebook") != 0 || code != "book_search_policy" || phase != "" {
		t.Fatalf("new owner quota bypass commands=%d code=%s phase=%s", commands.Load(), code, phase)
	}
}

func TestNewAddDroppedSearchIsDurable(t *testing.T) {
	var added, monitored bool
	var commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/book":
			if added {
				fmt.Fprintf(w, `[{"id":22,"title":"New","foreignBookId":"new","mediaType":"ebook","monitored":%t,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`, monitored)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case r.URL.Path == "/api/v1/book/lookup":
			fmt.Fprint(w, `[{"title":"New","foreignBookId":"new","author":{"authorName":"A","foreignAuthorId":"a"},"editions":[]}]`)
		case r.URL.Path == "/api/v1/qualityprofile":
			fmt.Fprint(w, `[{"id":1,"name":"Any"}]`)
		case r.URL.Path == "/api/v1/metadataprofile":
			fmt.Fprint(w, `[{"id":1,"name":"Standard"}]`)
		case r.URL.Path == "/api/v1/rootfolder":
			fmt.Fprint(w, `[{"id":1,"path":"/books","accessible":true}]`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/book":
			added = true
			fmt.Fprint(w, `{"id":22,"title":"New","foreignBookId":"new","monitored":false}`)
		case r.URL.Path == "/api/v1/book/monitor":
			monitored = true
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/api/v1/command":
			commands.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid := newChaptarrBookTestService(t, srv.URL)
	req := func(explicit bool) *CreateRequest {
		return &CreateRequest{MediaType: "book", ForeignID: "new", Title: "New", BookFormat: BookFormatEbook, BookFirstSearch: explicit}
	}
	out, err := svc.createAndDispatchForTest(uid, req(false))
	if err != nil {
		t.Fatal(err)
	}
	var phase, code string
	if err = svc.db.QueryRow(`SELECT book_search_phase,code FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&phase, &code); err != nil || phase != "claimed" || code != "book_search_uncertain" {
		t.Fatalf("phase=%s code=%s err=%v", phase, code, err)
	}
	svc = NewService(svc.db, svc.registry, nil, nil)
	second := addDeliverySubscriber(t, svc, out.InstanceID)
	if _, err = svc.createAndDispatchForTest(second, req(true)); err != nil {
		t.Fatal(err)
	}
	if commands.Load() != 1 || quotaUsed(t, svc, second, "book", "ebook") != 0 {
		t.Fatal("duplicate search or charge")
	}
	admin := createTestAdmin(t, svc)
	result, err := svc.DeliveryAction(context.Background(), admin, out.RequestID, "retry", "")
	if err != nil || len(result.Delivery) != 1 || result.Delivery[0].Code != "book_search_uncertain" {
		t.Fatalf("retry promised unsafe delivery: %+v %v", result, err)
	}
}

func TestSharedMonitoredSearchConsentWithdrawal(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			var commands []int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/book":
					fmt.Fprint(w, `[{"id":71,"title":"Fixture","foreignBookId":"fixture","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null},{"id":72,"title":"Fixture","foreignBookId":"fixture","mediaType":"audiobook","monitored":false,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
				case "/api/v1/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				case "/api/v1/book/monitor":
					fmt.Fprint(w, `{}`)
				case "/api/v1/command":
					var body struct{ BookIDs []int }
					_ = json.NewDecoder(r.Body).Decode(&body)
					commands = append(commands, body.BookIDs...)
					fmt.Fprintf(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[%d]}}`, body.BookIDs[0])
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc, a := newChaptarrBookTestService(t, srv.URL)
			explicit := func() *CreateRequest {
				return &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "ebook", BookFirstSearch: true}
			}
			legacy := func() *CreateRequest {
				return &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "both"}
			}
			var first *CreateResponse
			var err error
			var b int64
			if !reverse {
				first, err = svc.CreateMediaRequest(a, explicit())
				if err != nil {
					t.Fatal(err)
				}
				b = addDeliverySubscriber(t, svc, first.InstanceID)
				_, err = svc.CreateMediaRequest(b, legacy())
			} else {
				first, err = svc.CreateMediaRequest(a, legacy())
				if err != nil {
					t.Fatal(err)
				}
				b = addDeliverySubscriber(t, svc, first.InstanceID)
				_, err = svc.CreateMediaRequest(b, explicit())
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reverse {
				if _, err = svc.DeliveryAction(context.Background(), a, first.RequestID, "cancel", ""); err != nil {
					t.Fatal(err)
				}
			}
			svc.SweepDispatch(context.Background())
			if !reverse {
				if len(commands) != 1 || commands[0] != 72 || quotaUsed(t, svc, a, "book", "ebook") != 0 {
					t.Fatalf("legacy acquired withdrawn consent commands=%v usage=%d", commands, quotaUsed(t, svc, a, "book", "ebook"))
				}
			} else {
				if len(commands) != 2 || !((commands[0] == 71 && commands[1] == 72) || (commands[0] == 72 && commands[1] == 71)) {
					t.Fatalf("explicit intent lost: %v", commands)
				}
			}
		})
	}
}

func TestSameReaderLegacyReservationUpgradePreservesPreviewCost(t *testing.T) {
	var commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture","foreignBookId":"fixture","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null},{"id":72,"title":"Fixture","foreignBookId":"fixture","mediaType":"audiobook","monitored":false,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/book/monitor":
			fmt.Fprint(w, `{}`)
		case "/api/v1/command":
			commands.Add(1)
			var body struct{ BookIDs []int }
			_ = json.NewDecoder(r.Body).Decode(&body)
			fmt.Fprintf(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[%d]}}`, body.BookIDs[0])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid := newChaptarrBookTestService(t, srv.URL)
	out, err := svc.CreateMediaRequest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "both"})
	if err != nil {
		t.Fatal(err)
	}
	req := &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "ebook", BookFirstSearch: true}
	preview, err := svc.PreviewRequest(uid, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range preview.Allowances {
		if a.BookFormat == "ebook" && a.RequestedUnits != 0 {
			t.Fatalf("preview=%+v", a)
		}
	}
	req.BookQuotaMax = map[string]int{"ebook": 0}
	again, err := svc.CreateMediaRequest(uid, req)
	if err != nil {
		t.Fatal(err)
	}
	if again.RequestID != out.RequestID {
		t.Fatalf("duplicate request %d != %d", again.RequestID, out.RequestID)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 2 || quotaUsed(t, svc, uid, "book", "ebook") != 1 {
		t.Fatalf("commands=%d ebook usage=%d", commands.Load(), quotaUsed(t, svc, uid, "book", "ebook"))
	}
}

func TestSharedConsentApprovalAfterQueueReadRecovers(t *testing.T) {
	var svc *Service
	var b int64
	var queues, commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture","foreignBookId":"fixture","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/queue":
			if queues.Add(1) == 2 {
				if _, e := svc.db.Exec(`INSERT INTO user_request_settings(user_id,require_approval) VALUES(?,1)`, b); e != nil {
					t.Error(e)
				}
			}
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			fmt.Fprint(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var a int64
	svc, a = newChaptarrBookTestService(t, srv.URL)
	out, err := svc.CreateMediaRequest(a, &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "ebook"})
	if err != nil {
		t.Fatal(err)
	}
	b = addDeliverySubscriber(t, svc, out.InstanceID)
	second, err := svc.CreateMediaRequest(b, &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "ebook", BookFirstSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 0 {
		t.Fatal("search before approval")
	}
	admin := createTestAdmin(t, svc)
	if _, err = svc.DeliveryAction(context.Background(), admin, second.RequestID, "retry", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ApproveRequest(admin, second.RequestID, nil); err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 1 {
		t.Fatalf("expected one search after approval, got %d", commands.Load())
	}
}

func TestLostSearchClaimDoesNotReserveLegacyBothAfterCancelRestart(t *testing.T) {
	var commands []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture","foreignBookId":"hc:100","goodreadsWorkId":"200","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null},{"id":72,"title":"Fixture","foreignBookId":"hc:100","goodreadsWorkId":"200","mediaType":"audiobook","monitored":false,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/book/lookup":
			fmt.Fprint(w, `[{"title":"Fixture","foreignBookId":"gr:200","hardcoverBookId":"100","goodreadsWorkId":"200","author":{"authorName":"A","foreignAuthorId":"a"},"editions":[]}]`)
		case "/api/v1/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/book/monitor":
			fmt.Fprint(w, `{}`)
		case "/api/v1/command":
			var body struct{ BookIDs []int }
			_ = json.NewDecoder(r.Body).Decode(&body)
			commands = append(commands, body.BookIDs...)
			if body.BookIDs[0] == 71 {
				w.WriteHeader(http.StatusCreated)
				return
			}
			fmt.Fprintf(w, `{"id":45,"name":"BookSearch","status":"queued","body":{"bookIds":[%d]}}`, body.BookIDs[0])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, a := newChaptarrBookTestService(t, srv.URL)
	out, err := svc.createAndDispatchForTest(a, &CreateRequest{MediaType: "book", ForeignID: "hc:100", Title: "Fixture", BookFormat: "ebook", BookFirstSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.DeliveryAction(context.Background(), a, out.RequestID, "cancel", ""); err != nil {
		t.Fatal(err)
	}
	svc = NewService(svc.db, svc.registry, nil, nil)
	b := addDeliverySubscriber(t, svc, out.InstanceID)
	_, err = svc.CreateMediaRequest(b, &CreateRequest{MediaType: "book", ForeignID: "gr:200", Title: "Fixture", BookFormat: "both"})
	if err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if len(commands) != 2 || commands[0] != 71 || commands[1] != 72 || quotaUsed(t, svc, b, "book", "ebook") != 0 || quotaUsed(t, svc, b, "book", "audiobook") != 1 {
		t.Fatalf("commands=%v usage ebook=%d audio=%d", commands, quotaUsed(t, svc, b, "book", "ebook"), quotaUsed(t, svc, b, "book", "audiobook"))
	}
}

func TestApprovalRequiredDuringMonitorRetainsUnstartedSearch(t *testing.T) {
	var svc *Service
	var uid int64
	var monitored bool
	var commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprintf(w, `[{"id":71,"title":"Fixture","foreignBookId":"fixture","mediaType":"ebook","monitored":%t,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`, monitored)
		case "/api/v1/book/monitor":
			monitored = true
			if _, e := svc.db.Exec(`INSERT INTO user_request_settings(user_id,require_approval) VALUES(?,1)`, uid); e != nil {
				t.Error(e)
			}
			fmt.Fprint(w, `{}`)
		case "/api/v1/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			fmt.Fprint(w, `{"id":42,"name":"BookSearch","status":"queued","body":{"bookIds":[71]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid = newChaptarrBookTestService(t, srv.URL)
	out, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture", Title: "Fixture", BookFormat: "ebook"})
	if err != nil {
		t.Fatal(err)
	}
	if !monitored || commands.Load() != 0 {
		t.Fatalf("monitored=%v commands=%d", monitored, commands.Load())
	}
	admin := createTestAdmin(t, svc)
	if _, err = svc.DeliveryAction(context.Background(), admin, out.RequestID, "retry", ""); err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if _, err = svc.ApproveRequest(admin, out.RequestID, nil); err != nil {
		t.Fatal(err)
	}
	svc.SweepDispatch(context.Background())
	if commands.Load() != 1 {
		t.Fatalf("expected exact resume, count=%d", commands.Load())
	}
}

func TestLinkedExplicitSearchSharesReservationBeforeLostCommand(t *testing.T) {
	var commands atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			fmt.Fprint(w, `[{"id":71,"title":"Fixture","foreignBookId":"hc:100","goodreadsWorkId":"200","mediaType":"ebook","monitored":true,"statistics":{"bookFileCount":0},"lastSearchTime":null}]`)
		case "/api/v1/book/lookup":
			fmt.Fprint(w, `[{"title":"Fixture","foreignBookId":"gr:200","hardcoverBookId":"100","goodreadsWorkId":"200","editions":[]}]`)
		case "/api/v1/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v1/command":
			commands.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, order := range [][]string{{"hc:100", "gr:200"}, {"gr:200", "hc:100"}} {
		commands.Store(0)
		svc, a := newChaptarrBookTestService(t, srv.URL)
		req := func(id string) *CreateRequest {
			return &CreateRequest{MediaType: "book", ForeignID: id, Title: "Fixture", BookFormat: "ebook", BookFirstSearch: true}
		}
		first, err := svc.CreateMediaRequest(a, req(order[0]))
		if err != nil {
			t.Fatal(err)
		}
		b := addDeliverySubscriber(t, svc, first.InstanceID)
		second, err := svc.CreateMediaRequest(b, req(order[1]))
		if err != nil {
			t.Fatal(err)
		}
		if first.RequestID != second.RequestID {
			t.Fatalf("duplicate pending acquisition %s:first=%d second=%d", order[0], first.RequestID, second.RequestID)
		}
		svc.SweepDispatch(context.Background())
		if commands.Load() != 1 || quotaUsed(t, svc, a, "book", "ebook") != 1 || quotaUsed(t, svc, b, "book", "ebook") != 0 {
			t.Fatalf("order=%v commands=%d first=%d second=%d", order, commands.Load(), quotaUsed(t, svc, a, "book", "ebook"), quotaUsed(t, svc, b, "book", "ebook"))
		}
	}
}
