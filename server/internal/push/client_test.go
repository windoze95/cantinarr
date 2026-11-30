package push

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// capturedRequest records what a mock gateway received.
type capturedRequest struct {
	method string
	path   string
	auth   string
	body   map[string]any
}

// newMockGateway returns an httptest server that records the last request into
// got and replies with the given status + body. It NEVER calls the real
// gateway.
func newMockGateway(t *testing.T, status int, respBody string, got *capturedRequest) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		got.body = map[string]any{}
		_ = json.Unmarshal(raw, &got.body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var redirectedRequests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedRequests.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("redirect destination received Authorization %q", got)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(destination.Close)

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL+"/credential-sink", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	client := NewClient(source.URL, "gateway-secret")
	if err := client.RegisterDevice(context.Background(), 42, "device-1", "ios", "token"); err == nil {
		t.Fatal("RegisterDevice accepted an upstream redirect")
	}
	if got := redirectedRequests.Load(); got != 0 {
		t.Fatalf("redirect destination received %d requests, want 0", got)
	}
}

func TestClientRegisterDevice(t *testing.T) {
	var got capturedRequest
	srv := newMockGateway(t, http.StatusOK, `{"id":"d1","created":true}`, &got)

	c := NewClient(srv.URL, "pgk_test")
	if err := c.RegisterDevice(context.Background(), 42, "device-1", "ios", "abc123"); err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}

	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	if got.path != "/v1/devices" {
		t.Errorf("path = %q, want /v1/devices", got.path)
	}
	if got.auth != "Bearer pgk_test" {
		t.Errorf("auth = %q, want Bearer pgk_test", got.auth)
	}
	// int64 user id must be sent as a string.
	if got.body["user_id"] != "42" {
		t.Errorf("user_id = %v, want \"42\"", got.body["user_id"])
	}
	if got.body["device_id"] != "device-1" || got.body["platform"] != "ios" || got.body["token"] != "abc123" {
		t.Errorf("unexpected body: %v", got.body)
	}
	// The gateway defaults the topic; we must not send one.
	if _, ok := got.body["topic"]; ok {
		t.Errorf("body should not include a topic: %v", got.body)
	}
}

func TestClientDeleteDevice(t *testing.T) {
	var got capturedRequest
	srv := newMockGateway(t, http.StatusNoContent, "", &got)

	c := NewClient(srv.URL, "pgk_test")
	if err := c.DeleteDevice(context.Background(), "device-1"); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}

	if got.method != http.MethodDelete {
		t.Errorf("method = %q, want DELETE", got.method)
	}
	if got.path != "/v1/devices" {
		t.Errorf("path = %q, want /v1/devices", got.path)
	}
	if got.auth != "Bearer pgk_test" {
		t.Errorf("auth = %q, want Bearer pgk_test", got.auth)
	}
	if got.body["device_id"] != "device-1" {
		t.Errorf("device_id = %v, want device-1", got.body["device_id"])
	}
}

func TestClientSend(t *testing.T) {
	var got capturedRequest
	srv := newMockGateway(t, http.StatusOK, `{"sent":1,"failed":0}`, &got)

	c := NewClient(srv.URL, "pgk_test")
	resp, err := c.Send(context.Background(), []string{"binding-a", "binding-b"}, "Title", "Body", map[string]any{"type": "request_decision"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if resp == nil || resp.Sent != 1 || resp.Failed != 0 {
		t.Errorf("response = %+v, want sent=1 failed=0", resp)
	}

	if got.method != http.MethodPost || got.path != "/v1/notifications" {
		t.Errorf("method/path = %q %q, want POST /v1/notifications", got.method, got.path)
	}
	to, _ := got.body["to"].(map[string]any)
	ids, _ := to["device_ids"].([]any)
	if len(to) != 1 || len(ids) != 2 || ids[0] != "binding-a" || ids[1] != "binding-b" {
		t.Errorf("unexpected relay targets: %v", to)
	}
	notif, _ := got.body["notification"].(map[string]any)
	if notif["title"] != "Title" || notif["body"] != "Body" {
		t.Errorf("notification = %v, want title/body Title/Body", notif)
	}
	opts, _ := got.body["options"].(map[string]any)
	if opts["priority"] != "high" {
		t.Errorf("priority = %v, want high", opts["priority"])
	}
}

func TestClientSendNon2xxIsError(t *testing.T) {
	var got capturedRequest
	srv := newMockGateway(t, http.StatusUnauthorized, `{"error":{"code":"unauthorized"}}`, &got)

	c := NewClient(srv.URL, "pgk_bad")
	resp, err := c.Send(context.Background(), []string{"device"}, "t", "b", nil)
	if err == nil {
		t.Fatal("expected error for non-2xx response, got nil")
	}
	if resp != nil {
		t.Errorf("response = %+v, want nil on error", resp)
	}
}

// TestClientUnauthorizedIsTyped pins the one status the manager acts on: a 401
// is a refused key and nothing else is, and the error text is unchanged.
func TestClientUnauthorizedIsTyped(t *testing.T) {
	var got capturedRequest
	const envelope = `{"error":{"code":"unauthorized","message":"invalid tenant key"}}`
	srv := newMockGateway(t, http.StatusUnauthorized, envelope, &got)

	_, err := NewClient(srv.URL, "pgk_stale").Send(context.Background(), []string{"device"}, "t", "b", nil)
	if err == nil {
		t.Fatal("expected an error for a 401 reply, got nil")
	}
	if !IsUnauthorized(err) {
		t.Errorf("IsUnauthorized(%v) = false, want true", err)
	}
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error %T is not a *StatusError", err)
	}
	if se.Status != http.StatusUnauthorized || se.Method != http.MethodPost || se.Path != "/v1/notifications" {
		t.Errorf("StatusError = %+v, want 401 POST /v1/notifications", se)
	}
	if want := "push gateway POST /v1/notifications returned status 401"; err.Error() != want {
		t.Errorf("error text = %q, want %q", err.Error(), want)
	}

	// A disabled tenant (403) and an outage (502) are failures, not a lost key.
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusForbidden, `{"error":{"code":"tenant_disabled"}}`},
		{http.StatusBadGateway, "upstream down"},
	} {
		srv := newMockGateway(t, tc.status, tc.body, &got)
		err := NewClient(srv.URL, "pgk_stale").RegisterDevice(context.Background(), 1, "dev-1", "ios", "tok")
		if err == nil {
			t.Fatalf("status %d: expected an error, got nil", tc.status)
		}
		if IsUnauthorized(err) {
			t.Errorf("status %d: IsUnauthorized = true, want false", tc.status)
		}
	}
	if IsUnauthorized(nil) || IsUnauthorized(errors.New("gateway unreachable")) {
		t.Error("IsUnauthorized reported a refused key for nil or a transport error")
	}
}
