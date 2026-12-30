package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/uptimekuma"
)

// TestUptimeKumaInstanceReachesEveryAccount walks the integration through the
// real router: only an admin connects or sees the instance, the page is read
// before it is saved, and a requester gets its services and incidents
// without ever learning its address.
func TestUptimeKumaInstanceReachesEveryAccount(t *testing.T) {
	kuma := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status-page/home":
			_, _ = w.Write([]byte(`{"config":{"slug":"home"},"incidents":[{"id":1,"title":"Hello","content":"","style":"info"}],
				"publicGroupList":[{"monitorList":[{"id":2,"name":"Plex"}]}],"maintenanceList":[]}`))
		case "/api/status-page/heartbeat/home":
			_, _ = w.Write([]byte(`{"heartbeatList":{"2":[{"status":1}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(kuma.Close)
	h := newRBACRouterHarness(t, false)
	host := strings.TrimPrefix(kuma.URL, "http://")
	connected := func() bool {
		t.Helper()
		rec := serveRBACRequest(h.router, http.MethodGet, "/api/config", h.requesterToken)
		if strings.Contains(rec.Body.String(), host) || strings.Contains(rec.Body.String(), "Household status") {
			t.Fatalf("requester config exposes the instance: %s", rec.Body.String())
		}
		var out struct {
			ServerStatus *bool `json:"server_status"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ServerStatus == nil {
			t.Fatalf("config = %d, %s (%v)", rec.Code, rec.Body.String(), err)
		}
		return *out.ServerStatus
	}
	status := func() uptimekuma.Summary {
		t.Helper()
		rec := serveRBACRequest(h.router, http.MethodGet, "/api/server-status", h.requesterToken)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), host) {
			t.Fatalf("server-status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out uptimekuma.Summary
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	create := func(token, address string) *httptest.ResponseRecorder {
		return serveRBACRequestWithBody(h.router, http.MethodPost, "/api/instances", token,
			`{"service_type":"uptimekuma","name":"Household status","url":"`+address+`"}`)
	}

	if rec := serveRBACRequest(h.router, http.MethodGet, "/api/server-status", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed-out server-status = %d, want 401", rec.Code)
	}
	if connected() || status().Configured {
		t.Fatal("a fresh server claims to have a status page")
	}
	if rec := create(h.requesterToken, kuma.URL+"/status/home"); rec.Code != http.StatusForbidden {
		t.Fatalf("requester create = %d, want 403", rec.Code)
	}

	// The site's root and a page that does not exist are both refused.
	for address, reason := range map[string]string{
		kuma.URL:                  "full address of a status page",
		kuma.URL + "/status/typo": "no published status page",
	} {
		if rec := create(h.adminToken, address); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), reason) {
			t.Fatalf("create %q = %d, body = %s", address, rec.Code, rec.Body.String())
		}
	}
	if connected() {
		t.Fatal("a refused address was saved")
	}

	rec := create(h.adminToken, kuma.URL+"/status/home/")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if got := status(); !connected() || got.State != uptimekuma.StateUp || len(got.Services) != 1 || len(got.Incidents) != 1 {
		t.Fatalf("requester sees %+v", got)
	}

	// The generic proxy must not become a way into the rest of Uptime Kuma.
	if rec := serveRBACRequest(h.router, http.MethodGet, "/api/instances/"+created.ID+"/metrics", h.adminToken); rec.Code != http.StatusForbidden {
		t.Fatalf("proxied read = %d, want 403", rec.Code)
	}

	if rec := serveRBACRequest(h.router, http.MethodDelete, "/api/instances/"+created.ID, h.adminToken); rec.Code >= 300 {
		t.Fatalf("delete = %d, body = %s", rec.Code, rec.Body.String())
	}
	if connected() || status().Configured {
		t.Fatal("a deleted instance still shows")
	}
}
