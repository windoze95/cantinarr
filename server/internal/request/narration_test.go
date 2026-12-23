package request

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/contentnotify"
)

func TestNarrationApprovalsBelongToReaderAndRecording(t *testing.T) {
	s, reader := newChaptarrBookTestService(t, "http://unused.invalid")
	inst := testInstanceID(t, s)
	sql := func(query string, args ...any) int64 {
		t.Helper()
		res, err := s.db.Exec(query, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	second := sql(`INSERT INTO users(username,password_hash,role) VALUES('second','','user')`)
	sql(`INSERT INTO user_instance_grants(user_id,instance_id) VALUES(?,?)`, second, inst)
	requireApproval(t, s)
	req := func(uid int64, edition string) *CreateResponse {
		t.Helper()
		out, err := s.CreateMediaRequest(uid, &CreateRequest{MediaType: "book", Title: "The Hobbit", ForeignID: "hc:2459845", BookFormat: "audiobook", InstanceID: inst, narration: &narrationChoice{Key: edition, ForeignEdition: edition, AuthorID: 1, BookID: 2, EditionID: 3, Label: "Recording"}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := req(reader, "hc:edition:123")
	same := req(second, "hc:edition:123")
	other := req(reader, "hc:edition:456")
	if first.RequestID == same.RequestID || first.RequestID == other.RequestID || first.RequestID != req(reader, "hc:edition:123").RequestID {
		t.Fatal("approval leaked across recordings or readers")
	}
	s.reconcileBookApprovals(context.Background())
	for _, out := range []*CreateResponse{first, same, other} {
		d, err := s.deliveryStates(out.RequestID)
		if err != nil || len(d) != 1 || d[0].State != "approval" {
			t.Fatalf("saved decision %d: %+v, %v", out.RequestID, d, err)
		}
	}
	var units int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT unit_key) FROM request_quota_items WHERE user_id=?`, reader).Scan(&units); err != nil || units != 2 {
		t.Fatalf("quota units %d: %v", units, err)
	}
	ctx := context.Background()
	if _, err := s.DeliveryAction(ctx, second, first.RequestID, "cancel", ""); err == nil {
		t.Fatal("cancelled another reader's recording")
	}
	if _, err := s.DeliveryAction(ctx, reader, first.RequestID, "cancel", ""); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.DeliveryByID(second, same.RequestID, false)
	if err != nil || remaining.Status != StatusPending {
		t.Fatalf("sibling decision changed: %+v, %v", remaining, err)
	}
	defaults, err := s.DeliveryStatus(reader, "book", "hc:2459845", inst, nil, false)
	if err != nil || len(defaults.Delivery) != 0 {
		t.Fatalf("format-wide receipt included exact intent: %+v, %v", defaults, err)
	}
}

func TestNarrationRequiresPositiveEditionAndFileEvidence(t *testing.T) {
	var fileEdition atomic.Int32
	var pinned atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/book/9":
			fmt.Fprintf(w, `{"id":9,"authorId":3,"foreignBookId":"work","mediaType":"audiobook","monitored":true,"anyEditionOk":%t,"statistics":{"bookFileCount":1}}`, !pinned.Load())
		case "/api/v1/edition":
			fmt.Fprint(w, `[{"id":8,"bookId":9,"readingFormatId":2,"foreignEditionId":"hc:edition:123","monitored":true,"manualAdd":true}]`)
		case "/api/v1/bookfile":
			fmt.Fprint(w, `[{"id":7,"bookId":9,"authorId":3,"size":40,"mediaType":"audiobook"}]`)
		case "/api/v1/rename":
			fmt.Fprintf(w, `[{"bookFileId":7,"bookId":9,"authorId":3,"editionId":%d}]`, fileEdition.Load())
		default:
			t.Errorf("unexpected call: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	l := narrationLibrary{client: chaptarr.NewClient(upstream.URL, "test")}
	n := narrationChoice{AuthorID: 3, ForeignEdition: "hc:edition:123"}
	for _, tc := range []struct {
		pin     bool
		edition int32
		status  string
	}{
		{false, 4, "unsupported"}, {true, 0, "unsupported"}, {true, 4, "unsupported"}, {true, 8, StatusAvailable},
	} {
		pinned.Store(tc.pin)
		fileEdition.Store(tc.edition)
		status, err := l.target(context.Background(), "work", 9, n)
		if err != nil || status != tc.status {
			t.Fatalf("pin=%v file=%d: %s, %v", tc.pin, tc.edition, status, err)
		}
	}
	live := contentnotify.Availability{Subject: contentnotify.Subject{InstanceID: "library", MediaType: "book", ForeignID: "work"}, Units: []contentnotify.Unit{{Format: "audiobook", BookID: 9}}}
	for _, book := range []int{0, 2, 9} {
		event := contentnotify.Import{InstanceID: "library", MediaType: "book", ForeignID: "work", Format: "audiobook", BookID: book}
		if importMatchesAvailability(event, live) != (book == 9) {
			t.Errorf("event on book %d matched wrong recording", book)
		}
	}
}

func TestNarrationWantedMustReadBackBeforeSearch(t *testing.T) {
	var wanted atomic.Int32
	var editionID atomic.Int32
	editionID.Store(8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/system/status":
			fmt.Fprint(w, `{"appName":"Chaptarr","version":"0.9.1000.0"}`)
		case "/api/v1/book/9":
			fmt.Fprint(w, `{"id":9,"title":"Work","authorId":3,"foreignBookId":"work","mediaType":"audiobook","monitored":false,"anyEditionOk":true}`)
		case "/api/v1/edition":
			fmt.Fprintf(w, `[{"id":%d,"bookId":9,"foreignEditionId":"hc:edition:123","readingFormatId":2,"narratorNames":["Reader"]},{"id":11,"bookId":9,"readingFormatId":2},{"id":4,"bookId":9,"readingFormatId":3},{"id":16,"bookId":9,"readingFormatId":2,"foreignEditionId":"hc:edition:456","narratorNames":["Same"]},{"id":17,"bookId":9,"readingFormatId":2,"foreignEditionId":"hc:edition:789","narratorNames":["Same"]}]`, editionID.Load())
		case "/api/v1/book/9/editions/wanted":
			var payload struct {
				EditionID        int
				SearchForNewBook *bool
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.EditionID != 12 || payload.SearchForNewBook == nil || *payload.SearchForNewBook {
				t.Errorf("unsafe wanted write: %+v, %v", payload, err)
			}
			wanted.Add(1)
			fmt.Fprint(w, `{"id":9,"existingCopy":true}`)
		case "/api/v1/bookfile":
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected write/search/read: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	inst := testInstanceID(t, s)
	ctx := context.Background()
	l, err := s.narrationLibrary(ctx, uid, inst)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := l.catalog(ctx, "work", 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Choices) != 4 || cat.Choices[0].Key == "" || slices.ContainsFunc(cat.Choices[1:], func(n narrationChoice) bool { return n.Key != "" || n.Status != "unsupported" }) {
		t.Fatalf("unsafe catalog: %+v", cat)
	}
	choice := cat.Choices[0]
	req := &CreateRequest{MediaType: "book", Title: cat.Title, BookFormat: "audiobook", narration: &choice}
	ids, _, err := s.saveDelivery(uid, req, inst, "work", "", "", []string{BookFormatAudiobook}, false)
	if err != nil {
		t.Fatal(err)
	}
	// Chaptarr refreshed the source edition row after the reader chose it.
	// Delivery must resolve the same durable release before handing it off.
	editionID.Store(12)
	s.dispatchRequest(ctx, ids[0])
	ds, err := s.deliveryStates(ids[0])
	if err != nil || len(ds) != 1 || ds[0].State != "attention" || wanted.Load() != 1 {
		t.Fatalf("accepted unpinned copy: %+v, %v", ds, err)
	}
	saved := narrationCatalog{}
	if err := s.narrationReceipts(uid, narrationInput{Instance: inst, Work: "work"}, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Choices) != 1 || saved.Choices[0].Status != "unchecked" || !saved.Choices[0].Receipt.CanCancel || saved.Choices[0].Key != "" {
		t.Fatalf("lost offline recovery: %+v", saved)
	}
}

func TestNarrationLostSearchReceiptNeverReplaysSearch(t *testing.T) {
	var posts atomic.Int32
	var listCommand atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/command":
			if r.Method == "POST" {
				posts.Add(1)
				var cmd struct {
					Name    string
					BookIDs []int
				}
				if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil || cmd.Name != "BookSearch" || !slices.Equal(cmd.BookIDs, []int{9}) {
					t.Errorf("wrong command: %+v, %v", cmd, err)
				}
				w.WriteHeader(502)
			} else if listCommand.Load() {
				fmt.Fprint(w, `[{"id":27,"name":"BookSearch","body":{"bookIds":[9]}}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case "/api/v1/book/9":
			fmt.Fprint(w, `{"id":9,"authorId":3,"foreignBookId":"work","mediaType":"audiobook","monitored":true,"anyEditionOk":false}`)
		case "/api/v1/edition":
			fmt.Fprint(w, `[{"id":8,"bookId":9,"readingFormatId":2,"foreignEditionId":"hc:edition:123","monitored":true,"manualAdd":true}]`)
		case "/api/v1/bookfile":
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	inst := testInstanceID(t, s)
	l, err := s.narrationLibrary(context.Background(), uid, inst)
	if err != nil {
		t.Fatal(err)
	}
	n := &narrationChoice{ForeignEdition: "hc:edition:123", AuthorID: 3, revision: l.revision}
	req := &CreateRequest{Title: "Work", MediaType: "book", InstanceID: inst, ForeignID: "work", BookFormat: "audiobook", narration: n}
	ids, _, err := s.saveDelivery(uid, req, inst, "work", "", "", []string{"audiobook"}, false)
	if err != nil {
		t.Fatal(err)
	}
	token, _, ok := s.claimDelivery(ids[0], "audiobook")
	if !ok {
		t.Fatal("lease unavailable")
	}
	r, _, err := s.loadRequest(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range []bool{false, false, true, false} {
		listCommand.Store(listed)
		err = s.searchNarration(context.Background(), l, r, ids[0], 9, token)
		if !listed && posts.Load() == 1 && err == errNarrationSearchUncertain {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("search sent %d times", posts.Load())
	}
	var command int
	if err := s.db.QueryRow(`SELECT search_command FROM request_narrations WHERE request_id=?`, ids[0]).Scan(&command); err != nil || command != 27 {
		t.Fatalf("saved command %d: %v", command, err)
	}
}
