package discordnotify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/httpx"
	"github.com/windoze95/cantinarr-server/internal/httpx/httpxtest"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// The signing secret from the Standard Webhooks specification's examples.
const testSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

type webhookRequest struct {
	header http.Header
	body   []byte
}

// receiver records every delivery and answers with the next reply, then 200.
func receiver(t *testing.T, replies ...func(http.ResponseWriter)) (*httptest.Server, *[]webhookRequest) {
	t.Helper()
	requests := []webhookRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, webhookRequest{header: r.Header.Clone(), body: body})
		if len(requests) <= len(replies) {
			replies[len(requests)-1](w)
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func replyWith(code int, retryAfter string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(code)
	}
}

// verify is an independent implementation of the Standard Webhooks check.
func verify(secret string, r webhookRequest) bool {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%s.%s", r.header.Get("webhook-id"), r.header.Get("webhook-timestamp"), r.body)
	expected := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	for _, signature := range strings.Fields(r.header.Get("webhook-signature")) {
		if hmac.Equal([]byte(signature), []byte(expected)) {
			return true
		}
	}
	return false
}

func webhookReceipt(t *testing.T, s *Service) Delivery {
	t.Helper()
	got, err := s.GetWebhook()
	if err != nil || len(got.Recent) == 0 {
		t.Fatalf("no webhook receipt: %+v %v", got, err)
	}
	return got.Recent[0]
}

func TestWebhookDeliversLaterTVEpisodeDuringActiveDownload(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t)
	events := map[string]bool{RequestAvailable: true}
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: server.URL, Secret: testSecret, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
	id, source := watchTVRequest(t, s)

	deliverAfterWindow := func() {
		t.Helper()
		now := s.now().Add(61 * time.Second)
		s.now = func() time.Time { return now }
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	arrive(t, s, source, id, episodes(1, 10, 1)...)
	deliverAfterWindow()
	if len(*requests) != 1 {
		t.Fatalf("initial batch: got %d webhook requests", len(*requests))
	}
	source.downloading[id] = true
	next := episodes(1, 10, 2)
	arrive(t, s, source, id, next...)
	deliverAfterWindow()
	if len(*requests) != 2 {
		t.Fatalf("later episode: got %d webhook requests, want 2", len(*requests))
	}
	var body struct {
		Data struct {
			Units []map[string]string `json:"units"`
		} `json:"data"`
	}
	got := (*requests)[1]
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{{"key": next[0].Key, "label": next[0].Label}}
	if !verify(testSecret, got) || !reflect.DeepEqual(body.Data.Units, want) {
		t.Fatalf("later webhook units or signature: got %v, want %v", body.Data.Units, want)
	}
}

func TestWebhookPayloadCarriesEveryEvent(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t)
	enableWebhook(t, s, server.URL, everyEvent())
	execSQL(t, s, `INSERT INTO service_instances(id,service_type,name,url,api_key) VALUES('books','chaptarr','Books','http://chaptarr:8789',''),('albums','lidarr','Music','http://lidarr:8686','')`)
	movie, show, book, album := seed(t, s, "movie"), seed(t, s, "tv"), seed(t, s, "book"), seed(t, s, "music")
	release := "f1d1e3b6-0000-4000-8000-000000000001"
	execSQL(t, s, `UPDATE request_log SET tvdb_id=81189,approved_by=1 WHERE id=?`, show)
	execSQL(t, s, `UPDATE request_log SET tmdb_id=0,foreign_id='hc:4521',instance_id='books',book_format='ebook' WHERE id=?`, book)
	execSQL(t, s, `UPDATE request_log SET tmdb_id=0,foreign_id=?,instance_id='albums',approved_by=1 WHERE id=?`, release, album)
	execSQL(t, s, `INSERT INTO issues(id,title,tmdb_id,media_type,reporter_id,source) VALUES(3,'A title',550,'movie',1,'user')`)
	poster := "https://image.tmdb.org/t/p/w500/poster.jpg"
	shelf := Subject{RequestID: book, Title: "A book", MediaType: "book", ForeignID: "hc:4521", InstanceID: "books", Library: "Books"}
	f := &posterSource{poster: poster, fakeSource: fakeSource{views: map[int64]Availability{book: {Subject: shelf}}}}
	s.SetSource(f)
	s.RequestCreated(movie, true)
	s.RequestCreated(book, false)
	s.NotifyUser(1, "request_decision", map[string]any{"request_id": show, "decision": "approved"})
	s.NotifyUser(1, "request_decision", map[string]any{"request_id": album, "decision": "denied"})
	execSQL(t, s, `INSERT INTO request_dispatch(request_id,state,code,last_attempt_at,attempts) VALUES(?,'attention','retry_limit',100,5)`, movie)
	s.NotifyUser(1, "request_updated", map[string]any{"request_id": movie, "delivery_state": "attention"})
	for _, kind := range []string{IssueCreated, IssueComment, IssueResolved, IssueReopened} {
		s.ReportChanged(kind, 3, 1, 1)
	}
	c, _ := s.readDestination(s.db, destinationWebhook)
	if err := s.recordAvailability(c, book, f.views[book], "", false); err != nil {
		t.Fatal(err)
	}
	f.views[book] = Availability{Subject: shelf, Units: []Unit{{Key: "ebook", Label: "eBook ready", Format: "ebook", ForeignID: "hc:4521"}}}
	if err := s.recordAvailability(c, book, f.views[book], "", false); err != nil {
		t.Fatal(err)
	}
	created := s.now()
	s.now = func() time.Time { return created.Add(61 * time.Second) }
	for range 12 {
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(pairs ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i].(string)] = pairs[i+1]
		}
		return out
	}
	request := func(id int64, title, media string, extra map[string]any) map[string]any {
		data := map[string]any{"title": title, "media_type": media, "requesters": []any{"requester"}, "request_ids": []any{float64(id)}}
		if media != "music" {
			data["poster_url"] = poster
		}
		for key, value := range extra {
			data[key] = value
		}
		return data
	}
	report := map[string]any{"title": "A title", "media_type": "movie", "reporter": "requester", "issue_id": float64(3), "poster_url": poster, "ids": ids("tmdb", float64(550)), "url": "https://cantinarr.example/#/issues/3"}
	want := map[string]map[string]any{
		"request.pending":       request(movie, "A title", "movie", map[string]any{"ids": ids("tmdb", float64(550)), "url": "https://cantinarr.example/#/approvals"}),
		"request.auto_approved": request(book, "A title", "book", map[string]any{"library": "Books", "ids": ids("hardcover_book", "4521"), "url": "https://cantinarr.example/#/detail/book/hc:4521?instance_id=books&source=chaptarr"}),
		"request.approved":      request(show, "A title", "tv", map[string]any{"ids": ids("tmdb", float64(550), "tvdb", float64(81189)), "url": "https://cantinarr.example/#/detail/tv/550"}),
		"request.denied":        request(album, "A title", "music", map[string]any{"library": "Music", "ids": ids("musicbrainz_release_group", release), "url": "https://cantinarr.example/#/detail/album/" + release + "?instance_id=albums"}),
		"request.failed":        request(movie, "A title", "movie", map[string]any{"ids": ids("tmdb", float64(550)), "url": "https://cantinarr.example/#/approvals"}),
		"request.available": request(book, "A book", "book", map[string]any{"library": "Books", "ids": ids("hardcover_book", "4521"), "url": "https://cantinarr.example/#/detail/book/hc:4521?instance_id=books&source=chaptarr",
			"units": []any{map[string]any{"key": "ebook", "label": "eBook ready", "format": "ebook"}}}),
		"issue.created": report, "issue.comment": report, "issue.resolved": report, "issue.reopened": report,
	}
	if len(*requests) != len(want) {
		t.Fatalf("delivered %d of %d events", len(*requests), len(want))
	}
	for _, r := range *requests {
		var envelope struct {
			Type      string         `json:"type"`
			Timestamp string         `json:"timestamp"`
			Data      map[string]any `json:"data"`
		}
		if err := json.Unmarshal(r.body, &envelope); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, envelope.Timestamp)
		if err != nil || !at.Equal(created) || r.header.Get("content-type") != "application/json" {
			t.Fatalf("%s envelope: %s %v", envelope.Type, envelope.Timestamp, err)
		}
		if !reflect.DeepEqual(envelope.Data, want[envelope.Type]) {
			t.Errorf("%s data:\n got %v\nwant %v", envelope.Type, envelope.Data, want[envelope.Type])
		}
		delete(want, envelope.Type)
	}
	if len(want) != 0 {
		t.Fatalf("missing events: %v", want)
	}
}

func TestWebhookSignaturesFollowStandardWebhooks(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t)
	events := map[string]bool{RequestPending: true}
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: server.URL, Secret: testSecret, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
	s.RequestCreated(seed(t, s, "movie"), true)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := (*requests)[0]
	if !verify(testSecret, r) || !strings.HasPrefix(r.header.Get("webhook-id"), "msg_") || r.header.Get("webhook-timestamp") != strconv.FormatInt(s.now().Unix(), 10) {
		t.Fatalf("signature: %v", r.header)
	}
	if verify(strings.Replace(testSecret, "MfKQ", "MfKR", 1), r) {
		t.Fatal("a different secret verified")
	}
	if verify(testSecret, webhookRequest{header: r.header, body: bytes.Replace(r.body, []byte("A title"), []byte("B title"), 1)}) {
		t.Fatal("a changed body verified")
	}
	if got, _ := s.GetWebhook(); !got.HasSecret || !got.HasURL || webhookReceipt(t, s).Detail != "Delivered to the webhook." {
		t.Fatalf("settings: %+v", got)
	}
	// Removing the webhook forgets both credentials; without a secret nothing
	// is signed.
	if err := s.SaveWebhook(WebhookUpdate{}, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetWebhook(); got.HasSecret || got.HasURL || got.Enabled {
		t.Fatalf("remove: %+v", got)
	}
	enableWebhook(t, s, server.URL, events)
	s.RequestCreated(seed(t, s, "tv"), true)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r = (*requests)[1]; r.header.Get("webhook-signature") != "" || r.header.Get("webhook-id") == "" || r.header.Get("webhook-timestamp") == "" {
		t.Fatalf("unsigned delivery: %v", r.header)
	}
}

func TestWebhookRetriesKeepTheMessageID(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t, replyWith(503, "5"))
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: server.URL, Secret: testSecret, Events: &map[string]bool{RequestPending: true}}, false); err != nil {
		t.Fatal(err)
	}
	s.RequestCreated(seed(t, s, "movie"), true)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, _ := s.readDestination(s.db, destinationWebhook)
	if d := webhookReceipt(t, s); d.Status != "pending" || d.NextAttemptAt != s.now().Unix()+5 || c.NotBefore != d.NextAttemptAt {
		t.Fatalf("retry: %+v not_before=%d", d, c.NotBefore)
	}
	start := s.now()
	s.now = func() time.Time { return start.Add(5 * time.Second) }
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, second := (*requests)[0], (*requests)[1]
	if d := webhookReceipt(t, s); d.Status != "sent" || d.Attempts != 2 {
		t.Fatalf("recovery: %+v", d)
	}
	if first.header.Get("webhook-id") != second.header.Get("webhook-id") || first.header.Get("webhook-timestamp") == second.header.Get("webhook-timestamp") ||
		!bytes.Equal(first.body, second.body) || !verify(testSecret, first) || !verify(testSecret, second) {
		t.Fatalf("retry identity:\n%v\n%v", first.header, second.header)
	}
}

func TestWebhookDeliveryVerdicts(t *testing.T) {
	for _, tc := range []struct {
		code       int
		retryAfter string
		want       string
		wait       int64
	}{
		{200, "", "sent", 0}, {204, "", "sent", 0}, {408, "", "pending", 60}, {429, "9", "pending", 9}, {500, "", "pending", 60},
		{503, "120", "pending", 120}, {400, "", "failed", 0}, {401, "", "failed", 0}, {404, "", "failed", 0}, {410, "", "failed", 0},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			s := fixture(t)
			server, requests := receiver(t, replyWith(tc.code, tc.retryAfter))
			enableWebhook(t, s, server.URL, map[string]bool{RequestPending: true})
			s.RequestCreated(seed(t, s, "movie"), true)
			for range 2 {
				if err := s.deliverOne(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			d := webhookReceipt(t, s)
			if len(*requests) != 1 || d.Status != tc.want || (tc.wait > 0 && d.NextAttemptAt != s.now().Unix()+tc.wait) || strings.Contains(d.Detail, server.URL) {
				t.Fatalf("calls=%d receipt=%+v", len(*requests), d)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		s := fixture(t)
		server, _ := receiver(t)
		enableWebhook(t, s, server.URL+"/hook?token=secret_hook_token", map[string]bool{RequestPending: true})
		server.Close()
		s.RequestCreated(seed(t, s, "movie"), true)
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
		if d := webhookReceipt(t, s); d.Status != "pending" || d.NextAttemptAt != s.now().Unix()+60 || strings.Contains(d.Detail, "secret_hook_token") || strings.Contains(d.Detail, "127.0.0.1") {
			t.Fatalf("network error: %+v", d)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		s := fixture(t)
		target, hits := receiver(t)
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
		defer redirect.Close()
		enableWebhook(t, s, redirect.URL, map[string]bool{RequestPending: true})
		s.RequestCreated(seed(t, s, "movie"), true)
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
		if d := webhookReceipt(t, s); len(*hits) != 0 || d.Status != "failed" {
			t.Fatalf("redirect followed: %d %+v", len(*hits), d)
		}
	})
}

func TestWebhookRetryRechecksSharedBookUnitsAndRequester(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t, replyWith(503, "5"), replyWith(503, "5"))
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: server.URL, Secret: testSecret, Events: &map[string]bool{RequestAvailable: true}}, false); err != nil {
		t.Fatal(err)
	}
	book := seed(t, s, "book")
	execSQL(t, s, `INSERT INTO users(id,username,password_hash) VALUES(2,'listener','')`)
	execSQL(t, s, `INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES(?,1,'ebook'),(?,2,'audiobook')`, book, book)
	view := Availability{Subject: Subject{RequestID: book, MediaType: "book", Title: "A book", InstanceID: "books"}, Units: []Unit{
		{Key: "ebook", Label: "Text edition", Format: "ebook"}, {Key: "audio", Label: "Audio edition", Format: "audiobook"},
	}}
	f := &fakeSource{views: map[int64]Availability{book: view}, blocked: map[int64]bool{}}
	s.SetSource(f)
	observeForAll(t, s, book, view)
	start := s.now()
	attempt := func(elapsed time.Duration) {
		t.Helper()
		s.now = func() time.Time { return start.Add(elapsed) }
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	attempt(time.Minute)
	f.blocked[1] = true
	attempt(65 * time.Second)
	f.blocked[2] = true
	attempt(70 * time.Second)
	if len(*requests) != 2 || webhookReceipt(t, s).Status != "cancelled" {
		t.Fatal("sent without a current recipient")
	}
	first, second := (*requests)[0], (*requests)[1]
	if !verify(testSecret, first) || !verify(testSecret, second) || first.header.Get("webhook-id") != second.header.Get("webhook-id") || first.header.Get("webhook-timestamp") == second.header.Get("webhook-timestamp") {
		t.Fatal("retry changed identity or failed per-attempt verification")
	}
	for i, r := range *requests {
		var event struct {
			Timestamp time.Time
			Data      struct {
				Units      []Unit
				Requesters []string
			}
		}
		if err := json.Unmarshal(r.body, &event); err != nil || !event.Timestamp.Equal(start) {
			t.Fatal("retry changed the event time")
		}
		if i == 0 && (len(event.Data.Units) != 2 || !reflect.DeepEqual(event.Data.Requesters, []string{"requester"})) {
			t.Fatal("first send lost an eligible format or requester")
		}
		if i == 1 && (len(event.Data.Units) != 1 || event.Data.Units[0].Format != "audiobook" || len(event.Data.Requesters) != 0) {
			t.Fatal("retry retained a revoked format or requester")
		}
	}
}

func TestWebhookInvalidSecretCannotSendUnsigned(t *testing.T) {
	server, requests := receiver(t)
	got := sendWebhook(context.Background(), configuration{Webhook: server.URL, Secret: "invalid"}, "msg_test", map[string]any{}, time.Unix(100, 0))
	if got.Status != "failed" || len(*requests) != 0 {
		t.Fatal("sent with an invalid signing secret")
	}
}

func TestWebhookTransportClassFollowsTheProxySwitch(t *testing.T) {
	proxy := httpxtest.New(t)
	httpx.SetOutboundProxy(proxy.URL())
	t.Cleanup(func() { httpx.SetOutboundProxy(nil) })
	proxy.SetResponse(200, "")
	server, requests := receiver(t)
	payload := map[string]any{"type": "notification.test", "data": map[string]any{}}
	// An admin-typed endpoint is internal by default and never proxied.
	got := sendWebhook(context.Background(), configuration{destination: destinationWebhook, Webhook: server.URL}, "msg_1", payload, time.Now())
	if got.Status != "sent" || len(*requests) != 1 || len(proxy.Hits()) != 0 {
		t.Fatalf("internal: %+v proxied=%d", got, len(proxy.Hits()))
	}
	// Route through the outbound proxy declares it an internet host. The shared
	// fake proxy supports HTTP targets only.
	got = sendWebhook(context.Background(), configuration{destination: destinationWebhook, Webhook: "http://hooks.example.test/in", UseProxy: true}, "msg_2", payload, time.Now())
	if got.Status != "sent" || len(proxy.Hits()) != 1 {
		t.Fatalf("external: %+v proxied=%d", got, len(proxy.Hits()))
	}
}

func TestGenericWebhookValidation(t *testing.T) {
	s := fixture(t)
	for _, endpoint := range []string{"", "ftp://example.com/hook", "example.com/hook", "https:///hook", "https://example.com/hook#fragment", "javascript:alert(1)", "https://example.com/" + strings.Repeat("a", 2048)} {
		if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: endpoint}, false); err == nil {
			t.Errorf("accepted URL %q", endpoint)
		}
	}
	key := func(n int) string { return "whsec_" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, n)) }
	for _, secret := range []string{strings.TrimPrefix(testSecret, "whsec_"), "whsec_", "whsec_not base64!", key(16), key(23), key(65)} {
		if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: "https://example.com/hook", Secret: secret}, false); err == nil {
			t.Errorf("accepted secret %q", secret)
		}
	}
	on := true
	for _, endpoint := range []string{"https://example.com/hook", "http://192.168.1.20:8080/in?token=abc", " http://receiver:9000/ "} {
		if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: endpoint, Secret: key(64), UseProxy: &on}, false); err != nil {
			t.Errorf("rejected URL %q: %v", endpoint, err)
		}
	}
	if got, _ := s.GetWebhook(); !got.Enabled || !got.HasURL || !got.HasSecret || !got.UseProxy || got.GroupingMinutes != 1 {
		t.Fatalf("saved: %+v", got)
	}
	// An older client omits use_proxy; the saved choice is kept.
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true}, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetWebhook(); !got.UseProxy || !got.HasSecret {
		t.Fatalf("omitted fields were reset: %+v", got)
	}
}

func TestWebhookHandlerNeverReturnsTheURLOrSecret(t *testing.T) {
	s := fixture(t)
	server, requests := receiver(t)
	endpoint := server.URL + "/in?token=secret_hook_token"
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: endpoint, Secret: testSecret}, false); err != nil {
		t.Fatal(err)
	}
	var stored string
	s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, settingsKeys[destinationWebhook]).Scan(&stored)
	if !secrets.IsEncrypted(stored) || strings.Contains(stored, "secret_hook_token") {
		t.Fatal("plaintext webhook stored")
	}
	for _, method := range []string{"GET", "PUT", "POST", "DELETE"} {
		target := "/api/admin/webhook-notifications"
		if method == "POST" {
			target += "/test"
		}
		w := httptest.NewRecorder()
		s.WebhookHandler(w, httptest.NewRequest(method, target, strings.NewReader(`{"enabled":true}`)))
		if w.Code != 200 || strings.Contains(w.Body.String(), "secret_hook_token") || strings.Contains(w.Body.String(), strings.TrimPrefix(testSecret, "whsec_")) {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
	// The test used the saved URL and secret and carried no request data.
	var test struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if len(*requests) != 1 || json.Unmarshal((*requests)[0].body, &test) != nil || test.Type != "notification.test" || len(test.Data) != 0 || !verify(testSecret, (*requests)[0]) {
		t.Fatalf("test delivery: %s", (*requests)[0].body)
	}
	for _, body := range []string{`{"url":"` + endpoint + `","oops":1}`, `{} {}`, `{"url":"ftp://` + "secret_hook_token" + `"}`, strings.Repeat("x", 17000)} {
		w := httptest.NewRecorder()
		s.WebhookHandler(w, httptest.NewRequest("PUT", "/api/admin/webhook-notifications", strings.NewReader(body)))
		if w.Code != 400 || strings.Contains(w.Body.String(), "secret_hook_token") {
			t.Fatalf("unsafe malformed-body response: %d %s", w.Code, w.Body.String())
		}
	}
}
