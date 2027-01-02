package uptimekuma

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const pageJSON = `{
  "config": {"slug": "home", "title": "Home status"},
  "incidents": [
    {"id": 7, "style": "warning", "title": "New films tonight", "content": "From 20:30", "createdDate": "2026-12-30 17:05:00", "lastUpdatedDate": null},
    {"id": 5, "style": "info", "title": "Older note", "content": "", "createdDate": "2026-12-29T08:00:00.000Z", "lastUpdatedDate": "2026-12-29 09:30:00"}
  ],
  "publicGroupList": [
    {"id": 1, "name": "Right now", "monitorList": [{"id": 2, "name": "Plex", "type": "http"}, {"id": 4, "name": "Requests", "type": "group"}]},
    {"id": 2, "name": "Again", "monitorList": [{"id": 2, "name": "Plex", "type": "http"}]}
  ],
  "maintenanceList": []
}`

// kuma serves one status page the way Uptime Kuma does and counts reads.
type kuma struct {
	*httptest.Server
	page, beats atomic.Value
	reads       atomic.Int32
	failing     atomic.Bool
}

func newKuma(t *testing.T, page, beats string) *kuma {
	t.Helper()
	k := &kuma{}
	k.page.Store(page)
	k.beats.Store(beats)
	k.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if k.failing.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/api/status-page/home":
			k.reads.Add(1)
			_, _ = w.Write([]byte(k.page.Load().(string)))
		case "/api/status-page/heartbeat/home":
			_, _ = w.Write([]byte(k.beats.Load().(string)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(k.Close)
	return k
}

// summaryAt asks handler while address is the connected page.
func summaryAt(t *testing.T, handler *Handler, address string) Summary {
	t.Helper()
	handler.address = func() (string, error) { return address, nil }
	got, err := handler.summary()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func beats(plex, requests string) string {
	return `{"heartbeatList": {"2": [{"status": 0}, {"status": ` + plex + `}], "4": [{"status": ` + requests + `}]}, "uptimeList": {}}`
}

func TestSummaryReportsServicesAndIncidents(t *testing.T) {
	k := newKuma(t, pageJSON, beats("1", "1"))
	got := summaryAt(t, NewHandler(nil), k.URL+"/status/home")

	if !got.Configured || got.State != StateUp {
		t.Fatalf("summary = %+v, want configured and up", got)
	}
	// The latest heartbeat decides, and a check in two groups appears once.
	want := []Service{{Name: "Plex", State: StateUp}, {Name: "Requests", State: StateUp}}
	if len(got.Services) != 2 || got.Services[0] != want[0] || got.Services[1] != want[1] {
		t.Fatalf("services = %+v, want %+v", got.Services, want)
	}
	if len(got.Incidents) != 2 || got.Incidents[0].Title != "New films tonight" || got.Incidents[0].Style != "warning" {
		t.Fatalf("incidents = %+v", got.Incidents)
	}
	if at := got.Incidents[0].CreatedAt; at == nil || !at.Equal(time.Date(2026, 12, 30, 17, 5, 0, 0, time.UTC)) {
		t.Fatalf("created_at = %v, want the bare time read as UTC", at)
	}
	if got.Incidents[0].UpdatedAt != nil {
		t.Fatalf("updated_at = %v for an incident never edited", got.Incidents[0].UpdatedAt)
	}
	if at := got.Incidents[1].UpdatedAt; at == nil || at.Hour() != 9 {
		t.Fatalf("updated_at = %v, want 09:30 UTC", at)
	}
	body, _ := json.Marshal(got)
	if strings.Contains(string(body), strings.TrimPrefix(k.URL, "http://")) {
		t.Fatalf("the summary names the page's address: %s", body)
	}
}

func TestOverallState(t *testing.T) {
	for _, tc := range []struct{ name, plex, requests, want string }{
		{"everything works", "1", "1", StateUp},
		{"one is down", "0", "1", StatePartial},
		{"all are down", "0", "0", StateDown},
		{"a retried check is not an outage", "2", "1", StateUp},
		{"maintenance", "3", "1", StateMaintenance},
		{"an outage outranks maintenance", "3", "0", StatePartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKuma(t, pageJSON, beats(tc.plex, tc.requests))
			if got := summaryAt(t, NewHandler(nil), k.URL+"/status/home"); got.State != tc.want {
				t.Fatalf("state = %q, want %q", got.State, tc.want)
			}
		})
	}
	t.Run("no heartbeat yet", func(t *testing.T) {
		k := newKuma(t, pageJSON, `{"heartbeatList": {}}`)
		got := summaryAt(t, NewHandler(nil), k.URL+"/status/home")
		if got.State != StateUnknown || got.Services[0].State != StateUnknown {
			t.Fatalf("summary = %+v, want unknown rather than up", got)
		}
	})
}

func TestSummaryReadsMaintenanceAndTheOlderIncidentShape(t *testing.T) {
	k := newKuma(t, `{
	  "config": {"slug": "home"},
	  "incident": {"id": 3, "title": "Single", "content": "x", "style": "info", "createdDate": "2026-12-30 10:00:00"},
	  "publicGroupList": [{"monitorList": [{"id": 2, "name": "Plex"}]}],
	  "maintenanceList": [
	    {"id": 1, "title": "Disk swap", "description": "Back soon", "timezoneOffset": "+01:00", "status": "under-maintenance",
	     "timeslotList": [{"startDate": "2026-12-30 14:00:00", "endDate": "2026-12-30 16:00:00"}]},
	    {"id": 2, "title": "Until further notice", "description": "", "timezoneOffset": "+01:00", "status": "under-maintenance", "timeslotList": []}
	  ]}`, `{"heartbeatList": {"2": [{"status": 1}]}}`)
	got := summaryAt(t, NewHandler(nil), k.URL+"/status/home")

	if got.State != StateMaintenance || len(got.Incidents) != 1 || got.Incidents[0].Title != "Single" {
		t.Fatalf("summary = %+v", got)
	}
	if len(got.Maintenance) != 2 || got.Maintenance[0].EndsAt == nil ||
		!got.Maintenance[0].EndsAt.Equal(time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("maintenance = %+v, want an end at 15:00 UTC", got.Maintenance)
	}
	if got.Maintenance[1].EndsAt != nil {
		t.Fatalf("open-ended maintenance got an end: %v", got.Maintenance[1].EndsAt)
	}
}

func TestSummaryIsOffWithoutAnAddress(t *testing.T) {
	got := summaryAt(t, NewHandler(nil), "")
	if got.Configured || got.Services == nil || got.Incidents == nil || got.Maintenance == nil {
		t.Fatalf("summary = %+v, want an unconfigured summary with empty lists", got)
	}
}

func TestHandlerFailsClosedWhenInstancesCannotBeRead(t *testing.T) {
	rec := httptest.NewRecorder()
	NewHandler(func() (string, error) { return "", errors.New("database is locked") }).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "database") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestSummarySharesReadsAndRecoversFromAFailedOne(t *testing.T) {
	k := newKuma(t, pageJSON, beats("1", "1"))
	address := k.URL + "/status/home"
	handler := NewHandler(func() (string, error) { return address, nil })
	now := time.Now()
	handler.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = handler.summary() }()
	}
	wg.Wait()
	if n := k.reads.Load(); n != 1 {
		t.Fatalf("%d reads for callers that arrived together, want 1", n)
	}

	// An unreadable page is unknown: never "all fine", never an outage.
	k.failing.Store(true)
	now = now.Add(freshFor)
	if got := summaryAt(t, handler, address); !got.Configured || got.State != StateUnknown || len(got.Services) != 0 {
		t.Fatalf("summary of an unreadable page = %+v", got)
	}
	k.failing.Store(false)
	now = now.Add(failedFor)
	if got := summaryAt(t, handler, address); got.State != StateUp {
		t.Fatalf("state = %q after the page returned", got.State)
	}

	// A page that was just removed or replaced never answers from the cache.
	if summaryAt(t, handler, "").Configured {
		t.Fatal("a removed page still answers from the cache")
	}
	if got := summaryAt(t, handler, k.URL+"/status/other"); got.State != StateUnknown {
		t.Fatalf("another page answered with the first one's state: %+v", got)
	}
}

func TestValidateRejectsWhatIsNotAStatusPage(t *testing.T) {
	k := newKuma(t, pageJSON, beats("1", "1"))
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/away") {
			http.Redirect(w, r, k.URL+"/api/status-page/home", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"status": "ok"}`))
	}))
	t.Cleanup(other.Close)

	if err := Validate(context.Background(), k.URL+"/status/home/"); err != nil {
		t.Fatalf("a good address was refused: %v", err)
	}
	for name, address := range map[string]string{
		"an unknown page": k.URL + "/status/elsewhere",
		"another service": other.URL + "/status/home",
		"a redirect":      other.URL + "/status/away",
		"nothing answers": "http://127.0.0.1:1/status/home",
	} {
		err := Validate(context.Background(), address)
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatalf("%s: the error names the host: %v", name, err)
		}
	}
	for _, address := range []string{
		"", "status.example.com/status/home", "ftp://x/status/home", "https://x/", "https://x/status/",
		"https://x/status/a/b", "https://x/status/../api", "https://user:pw@x/status/home",
	} {
		if err := Validate(context.Background(), address); !errors.Is(err, ErrAddress) {
			t.Fatalf("Validate(%q) = %v, want ErrAddress", address, err)
		}
	}
	if base, slug, err := split("https://x.example/kuma/status/home"); err != nil || base != "https://x.example/kuma" || slug != "home" {
		t.Fatalf("split with a path prefix = %q, %q, %v", base, slug, err)
	}
}

// The administrator can remove or replace the page while it is being read, or
// while requests wait for that read. Nobody gets the former page after that,
// and it is not read again.
func TestHandlerDropsAPageThatChangedWhileItWasRead(t *testing.T) {
	for _, next := range []string{"", "other"} {
		t.Run("next="+next, func(t *testing.T) {
			former := newKuma(t, pageJSON, beats("1", "1"))
			other := newKuma(t, strings.ReplaceAll(pageJSON, `"Plex"`, `"Music"`), beats("1", "1"))
			reading, answer := make(chan struct{}, 9), make(chan struct{})
			slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reading <- struct{}{}
				<-answer
				former.Config.Handler.ServeHTTP(w, r)
			}))
			t.Cleanup(slow.Close)

			var address atomic.Value
			address.Store(slow.URL + "/status/home")
			handler := NewHandler(func() (string, error) { return address.Load().(string), nil })
			bodies := make(chan string, 4)
			get := func() {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				bodies <- rec.Body.String()
			}
			go get()
			<-reading
			for range 3 {
				go get()
			}
			time.Sleep(50 * time.Millisecond)
			if next == "" {
				address.Store("")
			} else {
				address.Store(other.URL + "/status/home")
			}
			close(answer)
			for range 4 {
				if body := <-bodies; strings.Contains(body, "Plex") {
					t.Errorf("the former page was served: %s", body)
				}
			}
			if n := former.reads.Load(); n != 1 {
				t.Errorf("the former page was read %d times, want 1", n)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if got := rec.Body.String(); strings.Contains(got, "Music") != (next != "") {
				t.Errorf("next read = %s", got)
			}
		})
	}
}
