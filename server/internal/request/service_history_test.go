package request

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// newHistoryTestService builds a Service whose user has Radarr, Sonarr and
// Chaptarr instances pointed at the given fake servers (any empty URL skips
// that service), so GetRequests' live-status overlay resolves real digests.
func newHistoryTestService(t *testing.T, radarrURL, sonarrURL, chaptarrURL string) (*Service, int64) {
	t.Helper()
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	res, err := database.Exec(
		"INSERT INTO users (username, password_hash, role) VALUES ('requester', '', 'user')",
	)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	uid, _ := res.LastInsertId()

	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	store := instance.NewStore(database, cipher)
	for serviceType, url := range map[string]string{
		"radarr": radarrURL, "sonarr": sonarrURL, "chaptarr": chaptarrURL,
	} {
		if url == "" {
			continue
		}
		inst := &instance.Instance{ServiceType: serviceType, Name: serviceType, URL: url, APIKey: "key"}
		if err := store.Create(inst); err != nil {
			t.Fatalf("create %s instance: %v", serviceType, err)
		}
		if grants, x := store.ListUserGrants(uid); x != nil {
			t.Fatal(x)
		} else {
			grants[serviceType] = append(grants[serviceType], inst.ID)
			if x = store.SetUserGrants(uid, grants); x != nil {
				t.Fatal(x)
			}
		}
		if err := store.SetUserDefault(uid, serviceType, inst.ID); err != nil {
			t.Fatalf("grant %s: %v", serviceType, err)
		}
	}

	return NewService(database, instance.NewRegistry(store), nil, nil), uid
}

func jsonServer(t *testing.T, routes map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func statusOf(t *testing.T, requests []RequestLog, title string) string {
	t.Helper()
	for _, r := range requests {
		if r.Title == title {
			return r.Status
		}
	}
	t.Fatalf("no history row titled %q in %+v", title, requests)
	return ""
}

// TestGetRequestsOverlaysLiveStatus covers the history overlay: stored
// statuses are recomputed from the live libraries (a fulfilled request reads
// available, a title deleted from the arr reads unavailable), while pending
// stays pending and denied only upgrades when the title has since landed.
func TestGetRequestsOverlaysLiveStatus(t *testing.T) {
	radarrSrv := jsonServer(t, map[string]string{
		"/api/v3/movie": `[
			{"id":1,"tmdbId":100,"title":"Imported","hasFile":true,"monitored":true},
			{"id":2,"tmdbId":101,"title":"Still Missing","hasFile":false,"monitored":true},
			{"id":3,"tmdbId":103,"title":"Landed Anyway","hasFile":true,"monitored":true}
		]`,
	})
	// Series 500: 2 of 9 episodes on disk across seasons -> partial, even
	// though its only monitored season is complete (the percentOfEpisodes trap).
	episodes := []map[string]any{}
	for n := 1; n <= 9; n++ {
		season := 1
		if n > 7 {
			season = 2
		}
		episodes = append(episodes, map[string]any{"id": n, "seasonNumber": season, "episodeNumber": n, "hasFile": n > 7, "airDateUtc": "2020-01-01T00:00:00Z"})
	}
	episodeJSON, _ := json.Marshal(episodes)
	sonarrSrv := jsonServer(t, map[string]string{
		"/api/v3/episode": string(episodeJSON),
		"/api/v3/series": `[
			{"id":7,"tvdbId":500,"title":"Gappy Show","monitored":true,"seasons":[
				{"seasonNumber":1,"monitored":false,"statistics":{"episodeFileCount":0,"episodeCount":0,"totalEpisodeCount":7}},
				{"seasonNumber":2,"monitored":true,"statistics":{"episodeFileCount":2,"episodeCount":2,"totalEpisodeCount":2}}
			],"statistics":{"episodeFileCount":2,"episodeCount":2,"totalEpisodeCount":9,"percentOfEpisodes":100}}
		]`,
	})

	s, uid := newHistoryTestService(t, radarrSrv.URL, sonarrSrv.URL, "")
	installTVFixture(t, s, &fakeSonarrTV{lookupJSON: `[{"title":"Gappy Show","tvdbId":500,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`}, 200)

	seed := []struct {
		title  string
		tmdbID int
		tvdbID int
		media  string
		status string
	}{
		{"Imported", 100, 0, "movie", StatusRequested},        // file landed -> available
		{"Still Missing", 101, 0, "movie", StatusRequested},   // monitored, no file -> requested
		{"Deleted In Arr", 102, 0, "movie", StatusAvailable},  // gone from library -> unavailable
		{"Landed Anyway", 103, 0, "movie", StatusDenied},      // denied but present -> available
		{"Denied Absent", 104, 0, "movie", StatusDenied},      // denied and absent -> stays denied
		{"Awaiting Approval", 105, 0, "movie", StatusPending}, // pending always stays
		{"Gappy Show", 200, 500, "tv", StatusRequested},       // 2/9 episodes -> partial
	}
	for _, row := range seed {
		r := &resolvedRequest{userID: uid, tmdbID: row.tmdbID, tvdbID: row.tvdbID, mediaType: row.media}
		if _, err := s.insertRequest(r, row.title, row.status); err != nil {
			t.Fatalf("seed %s: %v", row.title, err)
		}
	}

	requests, err := s.GetRequests(uid)
	if err != nil {
		t.Fatalf("GetRequests: %v", err)
	}
	want := map[string]string{
		"Imported":          StatusAvailable,
		"Still Missing":     StatusRequested,
		"Deleted In Arr":    StatusUnavailable,
		"Landed Anyway":     StatusAvailable,
		"Denied Absent":     StatusDenied,
		"Awaiting Approval": StatusPending,
		"Gappy Show":        StatusPartial,
	}
	for title, wantStatus := range want {
		if got := statusOf(t, requests, title); got != wantStatus {
			t.Errorf("%s = %s, want %s", title, got, wantStatus)
		}
	}
}

// TestGetRequestsKeepsStoredStatusWhenArrUnreachable pins the fail-open rule:
// when the user's arr source can't be resolved, history rows keep their stored
// statuses instead of all collapsing to unavailable.
func TestGetRequestsKeepsStoredStatusWhenArrUnreachable(t *testing.T) {
	s, uid := newHistoryTestService(t, "", "", "") // no instances at all
	r := &resolvedRequest{userID: uid, tmdbID: 100, mediaType: "movie"}
	if _, err := s.insertRequest(r, "Frozen", StatusRequested); err != nil {
		t.Fatalf("seed: %v", err)
	}
	requests, err := s.GetRequests(uid)
	if err != nil {
		t.Fatalf("GetRequests: %v", err)
	}
	if got := statusOf(t, requests, "Frozen"); got != StatusRequested {
		t.Errorf("status without arr source = %s, want stored requested", got)
	}
}

// TestGetRequestsBookRowsUsePinnedLiveProjection covers book history rows: a
// requested format whose file landed reads available, one of two reads partial,
// and a canonical title absent from its pinned instance reads unavailable.
func TestGetRequestsBookRowsUsePinnedLiveProjection(t *testing.T) {
	chaptarrSrv := jsonServer(t, map[string]string{
		"/api/v1/book": `[
			{"id":1,"title":"Read Me","foreignBookId":"book-1","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"A"},"statistics":{"bookFileCount":1}},
			{"id":2,"title":"Half Here","foreignBookId":"book-2","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"B"},"statistics":{"bookFileCount":1}},
			{"id":3,"title":"Half Here","foreignBookId":"book-2","monitored":true,"mediaType":"audiobook",
			 "author":{"authorName":"B"},"statistics":{"bookFileCount":0}},
			{"id":4,"title":"On the Way","foreignBookId":"book-3","monitored":true,"mediaType":"audiobook",
			 "author":{"authorName":"C"},"statistics":{"bookFileCount":0}},
			{"id":5,"title":"Being Watched","foreignBookId":"book-4","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"D"},"statistics":{"bookFileCount":0}},
			{"id":6,"title":"Unknown Format","foreignBookId":"book-5","monitored":true,"mediaType":"paperback",
			 "author":{"authorName":"E"},"statistics":{"bookFileCount":0}}
		]`,
		"/api/v1/queue": `{"totalRecords":1,"records":[{"id":6,"bookId":4,"status":"downloading","trackedDownloadStatus":"ok"}]}`,
	})
	s, uid := newHistoryTestService(t, "", "", chaptarrSrv.URL)
	_, instanceID, err := s.resolveChaptarr(uid, "")
	if err != nil || instanceID == "" {
		t.Fatalf("resolve Chaptarr: id=%q err=%v", instanceID, err)
	}

	seed := []struct {
		title     string
		foreignID string
		format    string
		status    string
	}{
		{"Read Me", "book-1", BookFormatEbook, StatusRequested},        // downloaded -> available
		{"Half Here", "book-2", "both", StatusRequested},               // one of two -> partial
		{"On the Way", "book-3", BookFormatAudiobook, StatusRequested}, // healthy queue -> downloading
		{"Being Watched", "book-4", BookFormatEbook, StatusAvailable},  // monitored, no file -> requested
		{"Unknown Format", "book-5", BookFormatEbook, StatusRequested}, // cannot map format -> unknown
		{"Not Matched", "book-9", BookFormatEbook, StatusRequested},    // absent -> unavailable
	}
	for _, row := range seed {
		r := &resolvedRequest{userID: uid, mediaType: "book", foreignID: row.foreignID, bookFormat: row.format, instanceID: instanceID}
		if _, err := s.insertRequest(r, row.title, row.status); err != nil {
			t.Fatalf("seed %s: %v", row.title, err)
		}
	}
	legacy := &resolvedRequest{userID: uid, mediaType: "book", foreignID: "book-1", bookFormat: BookFormatEbook}
	if _, err := s.insertRequest(legacy, "Legacy Unscoped", StatusRequested); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	requests, err := s.GetRequests(uid)
	if err != nil {
		t.Fatalf("GetRequests: %v", err)
	}
	want := map[string]string{
		"Read Me":         StatusAvailable,
		"Half Here":       StatusPartial,
		"On the Way":      StatusDownloading,
		"Being Watched":   StatusRequested,
		"Unknown Format":  StatusUnavailable,
		"Not Matched":     StatusUnavailable,
		"Legacy Unscoped": StatusRequested,
	}
	for title, wantStatus := range want {
		if got := statusOf(t, requests, title); got != wantStatus {
			t.Errorf("%s = %s, want %s", title, got, wantStatus)
		}
	}
	for _, request := range requests {
		if request.Title == "Unknown Format" && request.StatusKnown {
			t.Fatalf("unresolved history = %+v, want status_known false", request)
		}
		if request.Title == "Read Me" && !request.StatusKnown {
			t.Fatalf("resolved history = %+v, want status_known true", request)
		}
	}
}

// TestGetUserBookStatusOverlaysOwnership covers the book status endpoint's
// live overlay: a requested format whose file landed reads available (and the
// collapsed status follows), a pending request keeps showing pending, and a
// book with no matching library record keeps its stored state.
func TestGetUserBookStatusOverlaysOwnership(t *testing.T) {
	chaptarrSrv := jsonServer(t, map[string]string{
		"/api/v1/book": `[
			{"id":1,"title":"Read Me","foreignBookId":"book-1","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"A"},"statistics":{"bookFileCount":1}},
			{"id":2,"title":"Half Here","foreignBookId":"book-2","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"B"},"statistics":{"bookFileCount":1}},
			{"id":3,"title":"Half Here","foreignBookId":"book-2","monitored":true,"mediaType":"audiobook",
			 "author":{"authorName":"B"},"statistics":{"bookFileCount":0}},
			{"id":4,"title":"Pending But Here","foreignBookId":"book-3","monitored":true,"mediaType":"ebook",
			 "author":{"authorName":"C"},"statistics":{"bookFileCount":1}}
		]`,
		"/api/v1/queue": `{"totalRecords":0,"records":[]}`,
	})
	s, uid := newHistoryTestService(t, "", "", chaptarrSrv.URL)

	seed := []struct {
		foreignID string
		format    string
		status    string
	}{
		{"book-1", BookFormatEbook, StatusRequested},
		{"book-2", "both", StatusRequested},
		{"book-3", BookFormatEbook, StatusPending},
		{"book-9", BookFormatEbook, StatusRequested},
	}
	for _, row := range seed {
		r := &resolvedRequest{userID: uid, mediaType: "book", foreignID: row.foreignID, bookFormat: row.format}
		if _, err := s.insertRequest(r, row.foreignID, row.status); err != nil {
			t.Fatalf("seed %s: %v", row.foreignID, err)
		}
	}

	cases := []struct {
		foreignID  string
		wantStatus string
		wantEbook  string
	}{
		{"book-1", StatusAvailable, StatusAvailable},
		{"book-2", StatusPartial, StatusAvailable},
		{"book-3", StatusAvailable, StatusAvailable}, // live truth outranks stale approval state
		{"book-9", StatusUnavailable, StatusUnavailable},
	}
	for _, c := range cases {
		st, err := s.GetUserBookStatus(uid, c.foreignID)
		if err != nil {
			t.Fatalf("GetUserBookStatus(%s): %v", c.foreignID, err)
		}
		if st.Status != c.wantStatus {
			t.Errorf("%s status = %s, want %s", c.foreignID, st.Status, c.wantStatus)
		}
		if got := st.BookFormats[BookFormatEbook]; got != c.wantEbook {
			t.Errorf("%s ebook format = %s, want %s", c.foreignID, got, c.wantEbook)
		}
	}
}

// A monitored work is shared library state, not proof this reader requested it.
func TestBookStatusMonitoredOnlyIsRequesterScoped(t *testing.T) {
	srv := jsonServer(t, map[string]string{
		"/api/v1/book": `[
            {"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"ebook","statistics":{"bookFileCount":0}},
            {"id":72,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"audiobook","statistics":{"bookFileCount":1}}
        ]`,
		"/api/v1/queue": `{"totalRecords":0,"records":[]}`,
	})
	s, uid := newHistoryTestService(t, "", "", srv.URL)
	verify := func(want bool) {
		t.Helper()
		st, err := s.GetUserBookStatus(uid, "fixture-book")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			BookMonitoredOnly map[string]bool `json:"book_monitored_only"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.BookMonitoredOnly[BookFormatEbook] != want || wire.BookMonitoredOnly[BookFormatAudiobook] {
			t.Fatalf("monitored-only = %v, want ebook=%v and no audiobook marker", wire.BookMonitoredOnly, want)
		}
		// Existing clients retain their historical wire states.
		if st.BookFormats[BookFormatEbook] != StatusRequested || st.BookFormats[BookFormatAudiobook] != StatusAvailable {
			t.Fatalf("legacy formats = %v", st.BookFormats)
		}
	}
	verify(true)
	other, err := s.db.Exec("INSERT INTO users(username,password_hash,role) VALUES('fixture-other','', 'user')")
	if err != nil {
		t.Fatal(err)
	}
	otherID, _ := other.LastInsertId()
	id, err := s.insertRequest(&resolvedRequest{userID: otherID, mediaType: "book", foreignID: "fixture-book", bookFormat: BookFormatEbook}, "Fixture Book", StatusRequested)
	if err != nil {
		t.Fatal(err)
	}
	verify(true)
	if _, err := s.db.Exec("INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES(?,?,?)", id, uid, BookFormatEbook); err != nil {
		t.Fatal(err)
	}
	verify(false)
}

// The normal request entry point must save the reader's tag interest while
// leaving the already monitored record intact. No acquisition call is needed.
func TestMonitoredBookReaderRequestRegistersWithoutLibraryMutation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
			http.Error(w, "write forbidden", 405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/book":
			_, _ = w.Write([]byte(`[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"ebook","statistics":{"bookFileCount":0}}]`))
		case "/api/v1/queue":
			_, _ = w.Write([]byte(`{"totalRecords":0,"records":[]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, uid := newChaptarrBookTestService(t, srv.URL)
	if _, err := svc.db.Exec("UPDATE service_instances SET tag_requests=1 WHERE service_type='chaptarr'"); err != nil {
		t.Fatal(err)
	}
	before, err := svc.GetUserBookStatus(uid, "fixture-book")
	if err != nil || !before.BookMonitoredOnly[BookFormatEbook] {
		t.Fatalf("before = %+v err=%v", before, err)
	}
	resp, err := svc.createAndDispatchForTest(uid, &CreateRequest{MediaType: "book", ForeignID: "fixture-book", Title: "Fixture Book", BookFormat: BookFormatEbook})
	if err != nil || resp.Status != StatusRequested {
		t.Fatalf("request=%+v err=%v", resp, err)
	}
	var count int
	if err := svc.db.QueryRow("SELECT COUNT(*) FROM request_tag_jobs j JOIN request_log r ON r.id=j.request_id WHERE r.foreign_id=? AND j.user_id=? AND j.format=?", "fixture-book", uid, BookFormatEbook).Scan(&count); err != nil || count != 1 {
		t.Fatalf("tag jobs=%d err=%v", count, err)
	}
	after, err := svc.GetUserBookStatus(uid, "fixture-book")
	if err != nil || after.BookMonitoredOnly[BookFormatEbook] {
		t.Fatalf("after = %+v err=%v", after, err)
	}
}

// A pending format must not hide the other monitored format, and a cancelled
// delivery must not count as current reader interest.
func TestMonitoredFormatInterestTransitions(t *testing.T) {
	for _, first := range []string{BookFormatEbook, BookFormatAudiobook} {
		t.Run(first, func(t *testing.T) {
			srv := jsonServer(t, map[string]string{
				"/api/v1/book":  `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"ebook","statistics":{"bookFileCount":0}},{"id":72,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"audiobook","statistics":{"bookFileCount":0}}]`,
				"/api/v1/queue": `{"totalRecords":0,"records":[]}`,
			})
			s, uid := newChaptarrBookTestService(t, srv.URL)
			other := BookFormatAudiobook
			if first == other {
				other = BookFormatEbook
			}
			var instanceID string
			if err := s.db.QueryRow("SELECT id FROM service_instances").Scan(&instanceID); err != nil {
				t.Fatal(err)
			}
			id, err := s.insertRequest(&resolvedRequest{userID: uid, mediaType: "book", foreignID: "fixture-book", instanceID: instanceID, bookFormat: first}, "Fixture Book", StatusPending)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec("INSERT INTO request_dispatch(request_id,format,state) VALUES(?,?,'approval')", id, first); err != nil {
				t.Fatal(err)
			}
			st, err := s.GetUserBookStatusForInstance(uid, "fixture-book", instanceID)
			if err != nil || st.BookMonitoredOnly[first] || !st.BookMonitoredOnly[other] || st.BookFormats[first] != StatusPending {
				t.Errorf("pending: %+v err=%v", st, err)
			}
			if first == BookFormatEbook {
				if _, err = s.DeliveryAction(context.Background(), uid, id, "cancel", ""); err != nil {
					t.Fatal(err)
				}
			} else {
				if err = s.DenyRequest(createTestAdmin(t, s), id, "Fixture denial"); err != nil {
					t.Fatal(err)
				}
			}
			st, err = s.GetUserBookStatusForInstance(uid, "fixture-book", instanceID)
			if err != nil || !st.BookMonitoredOnly[first] || !st.BookMonitoredOnly[other] {
				t.Errorf("ended: %+v err=%v", st, err)
			}
			if _, err = s.CreateMediaRequest(uid, &CreateRequest{MediaType: "book", Title: "Fixture Book", BookFormat: first, ForeignID: "fixture-book", InstanceID: instanceID}); err != nil {
				t.Fatal(err)
			}
			again, err := s.GetUserBookStatusForInstance(uid, "fixture-book", instanceID)
			if err != nil || again.BookMonitoredOnly[first] || !again.BookMonitoredOnly[other] {
				t.Fatalf("resubmitted: %+v %v", again, err)
			}
		})
	}
}

func TestMonitoredFormatWithdrawalAndRejoin(t *testing.T) {
	for _, ownerLeaves := range []bool{false, true} {
		t.Run(fmt.Sprint(ownerLeaves), func(t *testing.T) {
			srv := jsonServer(t, map[string]string{
				"/api/v1/book":  `[{"id":71,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"ebook","statistics":{"bookFileCount":0}},{"id":72,"title":"Fixture Book","foreignBookId":"fixture-book","monitored":true,"mediaType":"audiobook","statistics":{"bookFileCount":0}}]`,
				"/api/v1/queue": `{"totalRecords":0,"records":[]}`,
			})
			s, owner := newChaptarrBookTestService(t, srv.URL)
			var instanceID string
			if err := s.db.QueryRow("SELECT id FROM service_instances").Scan(&instanceID); err != nil {
				t.Fatal(err)
			}
			subscriber := addDeliverySubscriber(t, s, instanceID)
			id, err := s.insertRequest(&resolvedRequest{userID: owner, mediaType: "book", foreignID: "fixture-book", instanceID: instanceID, bookFormat: BookFormatBoth}, "Fixture Book", StatusPending)
			if err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{BookFormatEbook, BookFormatAudiobook} {
				if _, err = s.db.Exec("INSERT INTO request_dispatch(request_id,format,state) VALUES(?,?,'approval')", id, format); err != nil {
					t.Fatal(err)
				}
			}
			for who, format := range map[int64]string{owner: BookFormatBoth, subscriber: BookFormatAudiobook} {
				if _, err = s.db.Exec("INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES(?,?,?)", id, who, format); err != nil {
					t.Fatal(err)
				}
			}
			departing, remaining := subscriber, owner
			if ownerLeaves {
				departing, remaining = owner, subscriber
			}
			before, err := s.GetUserBookStatusForInstance(subscriber, "fixture-book", instanceID)
			if err != nil || !before.BookMonitoredOnly[BookFormatEbook] || before.BookMonitoredOnly[BookFormatAudiobook] {
				t.Fatalf("subscriber before: %+v %v", before, err)
			}
			if _, err = s.DeliveryAction(context.Background(), departing, id, "cancel", ""); err != nil {
				t.Fatal(err)
			}
			after, err := s.GetUserBookStatusForInstance(departing, "fixture-book", instanceID)
			if err != nil || !after.BookMonitoredOnly[BookFormatEbook] || !after.BookMonitoredOnly[BookFormatAudiobook] {
				t.Fatalf("departing after: %+v %v", after, err)
			}
			kept, err := s.GetUserBookStatusForInstance(remaining, "fixture-book", instanceID)
			if err != nil || kept.BookMonitoredOnly[BookFormatAudiobook] {
				t.Fatalf("remaining: %+v %v", kept, err)
			}
			rejoined, err := s.CreateMediaRequest(departing, &CreateRequest{MediaType: "book", Title: "Fixture Book", BookFormat: BookFormatAudiobook, ForeignID: "fixture-book", InstanceID: instanceID})
			if err != nil || rejoined.RequestID == 0 {
				t.Fatalf("rejoin: %+v %v", rejoined, err)
			}
			again, err := s.GetUserBookStatusForInstance(departing, "fixture-book", instanceID)
			if err != nil || again.BookMonitoredOnly[BookFormatAudiobook] {
				t.Fatalf("rejoined: %+v %v", again, err)
			}
			delivery, err := s.DeliveryStatus(departing, "book", "fixture-book", instanceID, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range delivery.Delivery {
				if d.Format == BookFormatAudiobook && d.State == "cancelled" {
					t.Fatalf("rejoin still shows ended interest: %+v", delivery)
				}
			}
			if err = s.DenyRequest(createTestAdmin(t, s), rejoined.RequestID, "Fixture denial after rejoin"); err != nil {
				t.Fatal(err)
			}
			afterDenial, err := s.GetUserBookStatusForInstance(departing, "fixture-book", instanceID)
			if err != nil || !afterDenial.BookMonitoredOnly[BookFormatAudiobook] {
				t.Fatalf("rejoined then denied: %+v %v", afterDenial, err)
			}

		})
	}
}
