package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/unifiedpush"
)

type registrationFixture struct {
	t        *testing.T
	h        *Handler
	c        *auth.Claims
	choice   registrationChoice
	sub      maintenanceRequest
	proof    string
	messages []map[string]any
	status   int
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	db, err := dbOpen(t)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO users(id,username,password_hash,role) VALUES(1,'viewer','','user');
		INSERT INTO devices(id,user_id,device_name) VALUES('phone',1,'phone'),('tablet',1,'tablet')`)
	m := NewManager(db, testCipher(t), "", "", "", "", nil)
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	f := &registrationFixture{t: t, h: NewHandler(db, m, nil), status: 201,
		c:      &auth.Claims{UserID: 1, DeviceID: "phone"},
		choice: registrationChoice{Binding: id, Transport: "unifiedpush", Maintenance: strings.Repeat("b", 64), Retirement: strings.Repeat("c", 64)},
		sub: maintenanceRequest{Binding: id, Endpoint: "https://ntfy.example.test/upABCDEFGHIJKL?up=1", Sequence: 1,
			Public: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), Auth: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{4}, 16))}}
	m.sendDirect = func(d unifiedpush.Destination, ctx context.Context, sub unifiedpush.Subscription, public, private string, data []byte, ttl int) (int, error) {
		if sub.Topic != "upABCDEFGHIJKL" || public == "" || private == "" {
			t.Fatal("invalid direct publisher inputs")
		}
		var envelope map[string]any
		if err := json.Unmarshal(data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope["kind"] == "proof" {
			f.proof = envelope["nonce"].(string)
		} else {
			f.messages = append(f.messages, envelope)
		}
		return f.status, nil
	}
	return f
}

func (f *registrationFixture) call(method string, body any, key string, code int) string {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "/", bytes.NewReader(data))
	rec := httptest.NewRecorder()
	if key == "" {
		r = r.WithContext(context.WithValue(r.Context(), auth.ClaimsKey, f.c))
		f.h.Registration(rec, r)
	} else {
		r.Header.Set("Authorization", "Push "+key)
		f.h.Maintain(rec, r)
	}
	if rec.Code != code {
		f.t.Fatalf("%s: got %d (%s), want %d", method, rec.Code, rec.Body.String(), code)
	}
	return rec.Body.String()
}

func (f *registrationFixture) configure() {
	f.t.Helper()
	err := f.h.saveDirectConfig(directSettings{Destination: unifiedpush.Destination{Origin: "https://ntfy.example.test"}, Enabled: true})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *registrationFixture) confirm() {
	f.t.Helper()
	f.call("POST", maintenanceRequest{Binding: f.choice.Binding, Nonce: f.proof}, f.choice.Maintenance, 204)
}

func TestDirectRouteRequiresProofAndKeepsActiveDevice(t *testing.T) {
	f := newRegistrationFixture(t)
	f.call("PUT", f.choice, "", 422) // disabled by default
	f.configure()
	mustExec(t, f.h.db, `INSERT INTO push_bindings(id,device_id,slot,transport) VALUES('old','phone','active','android'),('other','tablet','active','ios')`)
	reply := f.call("PUT", f.choice, "", 202)
	if !strings.Contains(reply, `"active_binding":"old"`) {
		t.Fatal("voluntary switch dropped the working route")
	}
	f.call("PUT", f.sub, f.choice.Retirement, 403)
	f.call("PUT", f.sub, f.choice.Maintenance, 202)
	f.call("PUT", f.sub, f.choice.Maintenance, 429)
	f.call("POST", maintenanceRequest{Binding: f.choice.Binding, Nonce: "unconfirmed"}, f.choice.Maintenance, 409)
	if f.proof == "" {
		t.Fatal("no encrypted challenge requested")
	}
	var sealed, hashed string
	if err := f.h.db.QueryRow(`SELECT credential,proof_hash FROM push_bindings WHERE id=?`, f.choice.Binding).Scan(&sealed, &hashed); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "enc:v1:") || strings.Contains(sealed, f.sub.Auth) || hashed != digest(f.proof) {
		t.Fatal("plaintext registration or challenge")
	}
	f.confirm()
	status, err := f.h.status(f.c)
	if err != nil || status.ActiveID != f.choice.Binding || status.PendingID != "" {
		t.Fatalf("activation failed: %+v %v", status, err)
	}
	if _, err := f.h.mgr.registerLegacy(1, "phone", "android", "late"); !errors.Is(err, errStaleBinding) {
		t.Fatalf("late registration: %v", err)
	}
	reply = f.call("GET", nil, "", 200)
	for _, secret := range []string{f.choice.Maintenance, f.choice.Retirement, f.sub.Auth, f.sub.Endpoint, f.proof} {
		if strings.Contains(reply, secret) {
			t.Fatal("registration secret in reply")
		}
	}
	if _, err = f.h.sendTestPush(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(f.messages) != 1 || f.messages[0]["binding"] != f.choice.Binding {
		t.Fatalf("unexpected direct delivery count %d", len(f.messages))
	}
	f.call("DELETE", f.sub, f.choice.Retirement, 204)
	f.call("DELETE", f.sub, f.choice.Retirement, 204)
	var active int
	if err = f.h.db.QueryRow(`SELECT count(*) FROM push_bindings WHERE device_id='tablet' AND slot='active'`).Scan(&active); err != nil || active != 1 {
		t.Fatal("cleanup affected sibling device")
	}
}

func TestConfirmationRechecksMastersRevocationAndExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		code         int
	}{
		{"muted account", `INSERT INTO notification_prefs(user_id,push_enabled) VALUES(1,0)`, 409},
		{"muted server", `INSERT INTO settings(key,value) VALUES('push_notification_policy','{"enabled":false,"categories":{}}')`, 409},
		{"revoked device", `UPDATE devices SET revoked_at=CURRENT_TIMESTAMP WHERE id='phone'`, 403},
		{"expired proof", `UPDATE push_bindings SET proof_until=unixepoch()-1`, 409},
		{"expired binding", `UPDATE push_bindings SET expires=unixepoch()-1`, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.configure()
			f.call("PUT", f.choice, "", 202)
			f.call("PUT", f.sub, f.choice.Maintenance, 202)
			mustExec(t, f.h.db, tc.change)
			f.call("POST", maintenanceRequest{Binding: f.choice.Binding, Nonce: f.proof}, f.choice.Maintenance, tc.code)
			var n int
			if err := f.h.db.QueryRow(`SELECT count(*) FROM push_bindings WHERE slot='active'`).Scan(&n); err != nil || n != 0 {
				t.Fatal("unconfirmed route became active")
			}
		})
	}
}

func TestDirectDowntimeRotationAndDisable(t *testing.T) {
	f := newRegistrationFixture(t)
	f.configure()
	f.call("PUT", f.choice, "", 202)
	f.status = http.StatusServiceUnavailable
	f.call("PUT", f.sub, f.choice.Maintenance, 503)
	mustExec(t, f.h.db, `UPDATE push_device_state SET last_probe=0`)
	f.status = 201
	f.call("PUT", f.sub, f.choice.Maintenance, 202)
	f.confirm()
	f.call("PUT", f.sub, f.choice.Maintenance, 204) // idempotent renewal; no new challenge
	mustExec(t, f.h.db, `UPDATE push_device_state SET last_probe=0`)
	f.sub.Sequence++
	f.sub.Auth = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{5}, 16))
	f.call("PUT", f.sub, f.choice.Maintenance, 202)
	f.sub.Sequence--
	mustExec(t, f.h.db, `UPDATE push_device_state SET last_probe=0`)
	f.call("PUT", f.sub, f.choice.Maintenance, 409)
	if err := f.h.saveDirectConfig(directSettings{}); err != nil {
		t.Fatal(err)
	}
	f.call("POST", maintenanceRequest{Binding: f.choice.Binding, Nonce: f.proof}, f.choice.Maintenance, 403)
}

func TestChangedSubscriptionStopsDeliveryBeforeAnotherProof(t *testing.T) {
	for _, tc := range []struct {
		name    string
		invalid bool
		pending bool
		code    int
	}{
		{name: "proof throttled", code: 429},
		{name: "unsupported replacement", invalid: true, code: 422},
		{name: "voluntary switch pending", pending: true, code: 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.configure()
			f.call("PUT", f.choice, "", 202)
			f.call("PUT", f.sub, f.choice.Maintenance, 202)
			f.confirm()
			if tc.pending {
				mustExec(t, f.h.db, `INSERT INTO push_bindings(id,device_id,slot,transport) VALUES('replacement','phone','candidate','android')`)
			}
			f.sub.Sequence++
			f.sub.Auth = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{5}, 16))
			if tc.invalid {
				f.sub.Public = ""
			}
			f.call("PUT", f.sub, f.choice.Maintenance, tc.code)
			status, err := f.h.status(f.c)
			if err != nil || status.ActiveID != "" || (tc.pending && status.PendingID != "replacement") {
				t.Fatalf("obsolete subscription survived or replacement changed: %+v, %v", status, err)
			}
			if !tc.invalid && !tc.pending {
				mustExec(t, f.h.db, `UPDATE push_device_state SET last_probe=0`)
				f.call("PUT", f.sub, f.choice.Maintenance, 202)
				f.confirm()
			}
		})
	}
}

func TestCancelDuringDirectProof(t *testing.T) {
	f := newRegistrationFixture(t)
	f.configure()
	f.call("PUT", f.choice, "", 202)
	started := make(chan string, 1)
	f.h.mgr.sendDirect = func(_ unifiedpush.Destination, ctx context.Context, _ unifiedpush.Subscription, _, _ string, data []byte, _ int) (int, error) {
		var payload struct{ Nonce string }
		if err := json.Unmarshal(data, &payload); err != nil {
			return 0, err
		}
		started <- payload.Nonce
		<-ctx.Done()
		return 0, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw, _ := json.Marshal(f.sub)
	request := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Push "+f.choice.Maintenance)
	done := make(chan int, 1)
	go func() { w := httptest.NewRecorder(); f.h.Maintain(w, request); done <- w.Code }()
	nonce := <-started
	f.call("DELETE", registrationChoice{Revision: 1}, "", 200)
	cancel()
	if <-done != 503 {
		t.Fatal("canceled publisher reported success")
	}
	f.call("POST", maintenanceRequest{Binding: f.choice.Binding, Nonce: nonce}, f.choice.Maintenance, 403)
	f.call("DELETE", f.sub, f.choice.Retirement, 204)
}

func TestFirebaseRefreshAndStaleGatewayPrune(t *testing.T) {
	f := newRegistrationFixture(t)
	_, url := newMockGatewayServer(t)
	f.h.mgr.gatewayURL = url
	f.h.mgr.explicitKey = "fixture"
	f.choice.Transport = "android"
	f.choice.Token = "initial-token"
	f.call("PUT", f.choice, "", 200)
	bindingForPhone := func() binding {
		t.Helper()
		b, err := scanBinding(f.h.db.QueryRow(selectBindings + ` AND b.device_id='phone' AND b.slot='active'`))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	old := bindingForPhone()
	update := maintenanceRequest{Binding: f.choice.Binding, Token: "replacement-token", Sequence: 2}
	f.call("PUT", update, f.choice.Maintenance, 204)
	current := bindingForPhone()
	if current.RelayAlias == old.RelayAlias || current.RelayAlias == f.choice.Binding || current.Credential == old.Credential {
		t.Fatal("token rotation reused the retired relay registration")
	}
	update.Token = f.choice.Token
	update.Sequence = 1
	f.call("PUT", update, f.choice.Maintenance, 409)
	f.h.mgr.mergeRelay(context.Background(), &SendResponse{},
		&SendResponse{Results: []SendResult{{DeviceID: old.GatewayRow, Pruned: true}}},
		map[string]binding{old.GatewayRow: old})
	if b := bindingForPhone(); b.RelayAlias != current.RelayAlias {
		t.Fatal("late rejection pruned the current token")
	}
	f.call("DELETE", update, f.choice.Retirement, 204)
	f.call("PUT", update, f.choice.Maintenance, 403)
}

func TestMixedRoutesDoNotWaitForDirectAcceptance(t *testing.T) {
	f := newRegistrationFixture(t)
	f.configure()
	f.call("PUT", f.choice, "", 202)
	f.call("PUT", f.sub, f.choice.Maintenance, 202)
	f.confirm()
	mustExec(t, f.h.db, `INSERT INTO push_bindings(id,device_id,slot,transport,relay_alias,gateway_row)
		VALUES('legacy-ios','tablet','active','ios','tablet-alias','gateway-row')`)
	mustExec(t, f.h.db, `INSERT INTO devices(id,user_id,device_name) VALUES('google-phone',1,'Android');
		INSERT INTO push_bindings(id,device_id,slot,transport,relay_alias,gateway_row,maintenance)
		VALUES('managed-android','google-phone','active','android','google-alias','google-row','scoped')`)
	relayRequest := make(chan struct{})
	seen := map[string]bool{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			To   map[string][]string `json:"to"`
			Data map[string]any      `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		ids := req.To["device_ids"]
		if len(req.To) != 1 || len(ids) != 1 || seen[ids[0]] {
			t.Error("wrong relay audience")
			w.WriteHeader(400)
			return
		}
		row := "gateway-row"
		switch ids[0] {
		case "google-alias":
			row = "google-row"
			if req.Data["push_binding"] != "managed-android" {
				t.Error("FCM route is missing the managed binding")
			}
		case "tablet-alias":
			if _, stamped := req.Data["push_binding"]; stamped {
				t.Error("legacy APNs payload changed")
			}
		default:
			t.Error("unknown device targeted")
		}
		seen[ids[0]] = true
		if len(seen) == 2 {
			close(relayRequest)
		}
		writeJSON(w, 200, SendResponse{Sent: 1, Results: []SendResult{{DeviceID: row, OK: true}}})
	}))
	defer gateway.Close()
	f.h.mgr.sendDirect = func(_ unifiedpush.Destination, ctx context.Context, _ unifiedpush.Subscription, _, _ string, _ []byte, _ int) (int, error) {
		select {
		case <-relayRequest:
			return 503, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := f.h.mgr.dispatch(ctx, NewClient(gateway.URL, "fixture"), []int64{1}, "Synthetic", "Test", nil, SendOptions{}, func(ids []int64) []int64 { return ids })
	if err != nil || ctx.Err() != nil || response.Sent != 2 || response.Failed != 1 {
		t.Fatalf("mixed results: %#v, %v", response, err)
	}
}
