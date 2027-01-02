package mediaaccess

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"golang.org/x/oauth2"
)

// Runs both sides over HTTP with the production PIN client, directory adapter,
// auth handlers, encrypted instance store and SQLite transactions. The simulated
// friend starts without a share, accepts one, loses it, and is finally unlinked.
func TestPlexSimulatedFriendLifecycle(t *testing.T) {
	e := newEnv(t)
	tv, plexServer := newFakePlexTV(t)
	instanceID := e.plexServer("Test Plex", plexServer.URL)
	s := auth.NewService(e.db, "simulation-secret")
	s.SetPlexBaseURL(plexServer.URL)
	e.svc.SetPlexAuth(s)
	if err := s.EnsureAdmin("simulation-password"); err != nil {
		t.Fatal(err)
	}
	admin, err := s.Login("admin", "simulation-password", "simulation", "")
	if err != nil {
		t.Fatal(err)
	}
	h := auth.NewHandler(s)
	r := chi.NewRouter()
	r.Post("/api/auth/plex/begin", h.PlexBegin)
	r.Post("/api/auth/plex/check", h.PlexCheck)
	r.Post("/api/auth/plex/exchange", h.PlexExchange)
	r.Group(func(r chi.Router) {
		r.Use(s.AuthMiddleware)
		r.Put("/api/admin/plex-auth", h.PlexConfigSave)
		r.Delete("/api/admin/users/{userID}/plex", h.PlexUnlink)
	})
	backend := httptest.NewServer(r)
	defer backend.Close()
	request := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(method, backend.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result map[string]any
		if json.NewDecoder(resp.Body).Decode(&result) != nil {
			t.Fatal("invalid response")
		}
		return resp.StatusCode, result
	}
	status, out := request("PUT", "/api/admin/plex-auth", admin.AccessToken, map[string]any{"enabled": true, "auto_create": true})
	if status != 200 {
		t.Fatal(status, out)
	}
	tv.approve(userToken)
	login := func() (int, map[string]any) {
		t.Helper()
		v := oauth2.GenerateVerifier()
		status, b := request("POST", "/api/auth/plex/begin", "", map[string]string{"client": "web", "challenge": oauth2.S256ChallengeFromVerifier(v)})
		if status != 200 {
			t.Fatal(status, b)
		}
		status, c := request("POST", "/api/auth/plex/check", "", map[string]any{"flow": b["flow"], "verifier": v})
		if status != 200 {
			t.Fatal(status, c)
		}
		encoded, _ := json.Marshal(c)
		if strings.Contains(string(encoded), userToken) {
			t.Fatal("Plex token escaped in check response")
		}
		return request("POST", "/api/auth/plex/exchange", "", map[string]any{"flow": b["flow"], "verifier": v, "code": c["code"]})
	}
	for _, share := range []string{"", `<SharedServer id="5" userID="2" email="Rey@Example.com" username="rey" accepted="0"/>`} {
		tv.mu.Lock()
		tv.shares = share
		tv.mu.Unlock()
		status, out = login()
		if status != 403 {
			t.Fatalf("friend/pending share qualified: %d %#v", status, out)
		}
	}
	tv.mu.Lock()
	tv.shares = `<SharedServer id="5" userID="2" email="Rey@Example.com" username="rey" accepted="1"/>`
	tv.mu.Unlock()
	status, out = login()
	if status != 200 {
		t.Fatal(status, out)
	}
	userID := int64(out["user"].(map[string]any)["id"].(float64))
	refresh := out["refresh_token"].(string)
	var grants int
	e.db.QueryRow("SELECT COUNT(*) FROM user_instance_grants WHERE user_id=? AND instance_id=?", userID, instanceID).Scan(&grants)
	if grants != 1 {
		t.Fatal("accepted share not adopted")
	}
	tv.mu.Lock()
	tv.shares = ""
	tv.mu.Unlock()
	status, out = login()
	if status != 200 {
		t.Fatal("existing identity depended on removed share", status, out)
	}
	if _, err = s.Refresh(refresh); err != nil {
		t.Fatal(err)
	}
	status, out = request("DELETE", "/api/admin/users/"+itoa(userID)+"/plex", admin.AccessToken, nil)
	if status != 200 {
		t.Fatal(status, out)
	}
	if _, err = s.Refresh(refresh); err == nil {
		t.Fatal("unlinked session survived")
	}
	status, out = login()
	if status != 403 {
		t.Fatal("removed share permitted new signup", status, out)
	}
	// Fresh ownership, even though the owner is absent from the share list.
	tv.approve(ownerToken)
	status, out = login()
	if status != 200 {
		t.Fatal("verified owner could not sign up", status, out)
	}
	if tv.count("POST /api/v2/shared_servers") != 0 || tv.count("DELETE /api/servers") != 0 || tv.count("PUT /api/servers") != 0 {
		t.Fatal("signup mutated Plex sharing")
	}
	if tv.count("DELETE /devices/") != 6 {
		t.Fatal("temporary tokens not cleaned up", tv.requests)
	}
}

func TestPlexLegacyPINRequiresInitiatingSessionAndAdminImportsRecordIdentity(t *testing.T) {
	e := newEnv(t)
	tv, server := newFakePlexTV(t)
	instanceID := e.plexServer("Test Plex", server.URL)
	s := auth.NewService(e.db, "simulation-secret")
	e.svc.SetPlexAuth(s)
	e.svc.SetUserCreator(s)
	e.svc.SetPlexBaseURL(server.URL)
	if err := s.EnsureAdmin("simulation-password"); err != nil {
		t.Fatal(err)
	}
	session, err := s.Login("admin", "simulation-password", "simulation", "")
	if err != nil {
		t.Fatal(err)
	}
	claims := &auth.Claims{UserID: session.User.ID, DeviceID: session.DeviceID}
	start, err := e.svc.PlexSignInBegin(context.Background(), claims.UserID, claims)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RevokeDevice(claims.DeviceID); err != nil {
		t.Fatal(err)
	}
	tv.approve(userToken)
	if _, err = e.svc.PlexSignInCheck(context.Background(), claims.UserID, start.PinID, "admin"); err == nil {
		t.Fatal("revoked initiating session linked identity")
	}
	tv.mu.Lock()
	tv.shares = `<SharedServer id="5" userID="2" email="rey@example.com" username="rey" accepted="1"/>`
	tv.mu.Unlock()
	rows, err := e.svc.ImportAccounts(context.Background(), claims.UserID, instanceID, "http://localhost", []string{"rey@example.com"})
	if err != nil || len(rows) != 1 || !rows[0].Linked || rows[0].PlexIdentityError != "" {
		t.Fatal(rows, err)
	}
	var id int64
	if e.db.QueryRow("SELECT plex_account_id FROM plex_identities WHERE user_id=?", rows[0].UserID).Scan(&id) != nil || id != 2 {
		t.Fatal("fresh import did not establish numeric identity")
	}
	// A namesake has no authority over another account selected from Plex.
	tv.mu.Lock()
	tv.shares = `<SharedServer id="6" userID="3" email="different@example.com" username="rey" accepted="1"/>`
	tv.mu.Unlock()
	rows, err = e.svc.ImportAccounts(context.Background(), claims.UserID, instanceID, "http://localhost", []string{"different@example.com"})
	if err != nil || len(rows) != 1 || rows[0].Error != "username_conflict" {
		t.Fatal("import took over a namesake", rows, err)
	}
}

// An OIDC provider names a Plex account by number. Only Plex's own accepted
// shares turn that into a link, and nothing that already exists changes.
func TestPlexClaimLinksOnlyAcceptedShares(t *testing.T) {
	const (
		accepted = `<SharedServer id="5" userID="2" email="Rey@Example.com" username="rey" accepted="1"/>`
		pending  = `<SharedServer id="5" userID="2" email="Rey@Example.com" username="rey" accepted="0"/>`
	)
	setup := func(t *testing.T, shares string) (*env, *fakePlexTV, *Handler, string, *int) {
		e := newEnv(t)
		tv, server := newFakePlexTV(t)
		tv.shares = shares
		instanceID := e.plexServer("Test Plex", server.URL)
		e.svc.SetPlexAuth(auth.NewService(e.db, "simulation-secret"))
		h := NewHandler(e.svc, nil)
		changes := 0
		h.SetConfigChangedObserver(func() { changes++ })
		return e, tv, h, instanceID, &changes
	}
	identity := func(e *env, userID int64) (id int64) {
		e.db.QueryRow("SELECT plex_account_id FROM plex_identities WHERE user_id=?", userID).Scan(&id)
		return id
	}
	unchanged := func(t *testing.T, tv *fakePlexTV) {
		t.Helper()
		if tv.count("POST /api/v2/shared_servers") != 0 || tv.count("DELETE /api/servers") != 0 || tv.count("PUT /api/servers") != 0 {
			t.Fatal("a claim changed Plex sharing", tv.requests)
		}
	}

	t.Run("accepted share", func(t *testing.T) {
		e, tv, h, instanceID, changes := setup(t, accepted)
		friend := e.user("friend")
		h.OnPlexClaim(friend, 2)
		row := e.row(friend, instanceID)
		if row == nil || row.RemoteUserID != "rey@example.com" || row.ManageAccess || row.CreatedByCantinarr {
			t.Fatalf("link = %+v", row)
		}
		var grants int
		e.db.QueryRow("SELECT COUNT(*) FROM user_instance_grants WHERE user_id=? AND instance_id=?", friend, instanceID).Scan(&grants)
		if grants != 1 || identity(e, friend) != 2 || *changes != 1 {
			t.Fatalf("grants=%d identity=%d changes=%d", grants, identity(e, friend), *changes)
		}
		// Later sign-ins have nothing left to do and do not ask Plex again.
		before := tv.count("GET ")
		h.OnPlexClaim(friend, 2)
		if tv.count("GET ") != before || *changes != 1 {
			t.Fatal("a linked user's sign-in called Plex again")
		}
		unchanged(t, tv)
	})
	t.Run("no accepted share", func(t *testing.T) {
		for _, shares := range []string{"", pending} {
			e, tv, h, instanceID, changes := setup(t, shares)
			friend := e.user("friend")
			h.OnPlexClaim(friend, 2)
			if e.row(friend, instanceID) != nil || identity(e, friend) != 0 || *changes != 0 {
				t.Fatalf("linked without an accepted share: %q", shares)
			}
			unchanged(t, tv)
		}
	})
	t.Run("account of another user", func(t *testing.T) {
		e, tv, h, instanceID, changes := setup(t, accepted)
		friend, other := e.user("friend"), e.user("other")
		h.OnPlexClaim(friend, 2)
		h.OnPlexClaim(other, 2)
		if e.row(other, instanceID) != nil || identity(e, other) != 0 || identity(e, friend) != 2 || *changes != 1 {
			t.Fatal("a claim took over another user's Plex account")
		}
		unchanged(t, tv)
	})
	t.Run("different linked identity", func(t *testing.T) {
		e, tv, h, instanceID, _ := setup(t, accepted)
		friend := e.user("friend")
		if _, err := e.db.Exec("INSERT INTO plex_identities(plex_account_id,user_id,email,username) VALUES (9,?,'','')", friend); err != nil {
			t.Fatal(err)
		}
		h.OnPlexClaim(friend, 2)
		if e.row(friend, instanceID) != nil || identity(e, friend) != 9 {
			t.Fatal("a claim replaced a linked Plex identity")
		}
		unchanged(t, tv)
	})
	t.Run("removed by hand", func(t *testing.T) {
		e, tv, h, instanceID, _ := setup(t, accepted)
		friend := e.user("friend")
		h.OnPlexClaim(friend, 2)
		if err := e.svc.UnlinkAccount(friend, instanceID); err != nil {
			t.Fatal(err)
		}
		h.OnPlexClaim(friend, 2)
		if e.row(friend, instanceID) != nil {
			t.Fatal("a claim restored a link an administrator removed")
		}
		unchanged(t, tv)
	})
	t.Run("access withdrawn later", func(t *testing.T) {
		e, tv, h, instanceID, _ := setup(t, accepted)
		friend := e.user("friend")
		h.OnPlexClaim(friend, 2)
		grants := func() (n int) {
			e.db.QueryRow("SELECT COUNT(*) FROM user_instance_grants WHERE user_id=? AND instance_id=?", friend, instanceID).Scan(&n)
			return n
		}
		if grants() != 1 {
			t.Fatal("the claim gave no access")
		}
		if err := e.store.SetUserGrants(friend, map[string][]string{"plex": {}}); err != nil {
			t.Fatal(err)
		}
		e.svc.OnGrantsChanged([]int64{friend})
		h.OnPlexClaim(friend, 2)
		if grants() != 0 {
			t.Fatal("the next sign-in gave back access an administrator withdrew")
		}
		unchanged(t, tv)
	})
	// Plex can take a while to answer. What an administrator decides meanwhile
	// wins, and Plex is not asked again for a link that may no longer be made.
	for name, decide := range map[string]func(exec func(string, ...any), friend, other int64, instanceID string){
		"link removed by hand": func(exec func(string, ...any), friend, _ int64, instanceID string) {
			exec("INSERT INTO user_media_server_unlinks(user_id,instance_id) VALUES (?,?)", friend, instanceID)
		},
		"account confirmed for another user": func(exec func(string, ...any), _, other int64, _ string) {
			exec("INSERT INTO plex_identities(plex_account_id,user_id,email,username) VALUES (2,?,'','')", other)
		},
		"friend confirmed as another account": func(exec func(string, ...any), friend, _ int64, _ string) {
			exec("INSERT INTO plex_identities(plex_account_id,user_id,email,username) VALUES (9,?,'','')", friend)
		},
		"server access withdrawn": func(exec func(string, ...any), friend, _ int64, instanceID string) {
			exec("DELETE FROM user_instance_grants WHERE user_id=? AND instance_id=?", friend, instanceID)
		},
		"server disconnected": func(exec func(string, ...any), _, _ int64, instanceID string) {
			exec("DELETE FROM service_instances WHERE id=?", instanceID)
		},
		"friend removed": func(exec func(string, ...any), friend, _ int64, _ string) {
			exec("DELETE FROM users WHERE id=?", friend)
		},
	} {
		t.Run(name+" while Plex answers", func(t *testing.T) {
			e, tv, h, instanceID, changes := setup(t, accepted)
			friend, other := e.user("friend"), e.user("other")
			if name == "server access withdrawn" {
				if err := e.store.AddUserGrant(friend, instanceID); err != nil {
					t.Fatal(err)
				}
			}
			asked := 0
			tv.onShares = sync.OnceFunc(func() {
				decide(func(query string, args ...any) {
					if _, err := e.db.Exec(query, args...); err != nil {
						t.Error(err)
					}
				}, friend, other, instanceID)
				asked = tv.count("GET ")
			})
			h.OnPlexClaim(friend, 2)
			var grants int
			e.db.QueryRow("SELECT COUNT(*) FROM user_instance_grants WHERE user_id=?", friend).Scan(&grants)
			if e.row(friend, instanceID) != nil || grants != 0 || *changes != 0 {
				t.Errorf("the claim overruled the decision: link=%+v grants=%d changes=%d", e.row(friend, instanceID), grants, *changes)
			}
			if asked == 0 || tv.count("GET ") != asked {
				t.Errorf("Plex was asked %d more times after the decision", tv.count("GET ")-asked)
			}
			unchanged(t, tv)
		})
	}
	t.Run("signing in twice asks Plex once", func(t *testing.T) {
		e, tv, h, _, _ := setup(t, pending)
		var work sync.WaitGroup
		e.svc.background = func(fn func()) { work.Add(1); go func() { defer work.Done(); fn() }() }
		friend := e.user("friend")
		reading, answer := make(chan struct{}, 9), make(chan struct{})
		tv.onShares = func() { reading <- struct{}{}; <-answer }
		h.OnPlexClaim(friend, 2)
		<-reading
		for range 8 {
			h.OnPlexClaim(friend, 2)
		}
		time.Sleep(100 * time.Millisecond)
		close(answer)
		work.Wait()
		if n := tv.count("GET /api/servers/m1/shared_servers"); n != 1 {
			t.Fatalf("%d reads for sign-ins that overlapped, want 1", n)
		}
		// A later sign-in looks again, so a share accepted since is found.
		h.OnPlexClaim(friend, 2)
		work.Wait()
		if n := tv.count("GET /api/servers/m1/shared_servers"); n != 2 {
			t.Fatalf("%d reads after a later sign-in, want 2", n)
		}
	})
	t.Run("a linked server is not read for another one", func(t *testing.T) {
		e, tv, h, _, _ := setup(t, accepted)
		friend := e.user("friend")
		h.OnPlexClaim(friend, 2)
		_, second := newFakePlexTV(t)
		e.plexServer("Second Plex", second.URL)
		before := tv.count("GET ")
		h.OnPlexClaim(friend, 2)
		if n := tv.count("GET ") - before; n != 0 {
			t.Fatalf("%d calls for a server that is already linked", n)
		}
	})
}

// The whole path as production wires it: a browser sign-in at an OIDC provider
// creates the account, and the claim links the Plex share off the request.
func TestOIDCSignInLinksClaimedPlexShare(t *testing.T) {
	e := newEnv(t)
	var work sync.WaitGroup
	e.svc.background = func(fn func()) { work.Add(1); go func() { defer work.Done(); fn() }() }
	tv, plexServer := newFakePlexTV(t)
	tv.shares = `<SharedServer id="5" userID="2" email="Rey@Example.com" username="rey" accepted="1"/>`
	instanceID := e.plexServer("Test Plex", plexServer.URL)
	s := auth.NewService(e.db, "simulation-secret")
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.SetOIDCCipher(cipher)
	e.svc.SetPlexAuth(s)
	s.SetPlexClaimObserver(NewHandler(e.svc, nil).OnPlexClaim)
	if err := s.EnsureAdmin("simulation-password"); err != nil {
		t.Fatal(err)
	}
	admin, err := s.Login("admin", "simulation-password", "simulation", "")
	if err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, nonce string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/token":
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": issuer, "aud": "client", "sub": "subject-1", "preferred_username": "friend", "plex_id": "2", "nonce": nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})
			token.Header["kid"] = "current"
			signed, _ := token.SignedString(key)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "provider-access", "token_type": "Bearer", "id_token": signed})
		case "/jwks":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "current", Algorithm: "RS256", Use: "sig"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()
	issuer = idp.URL

	h := auth.NewHandler(s)
	r := chi.NewRouter()
	r.Post("/api/auth/oidc/begin", h.OIDCBegin)
	r.Get("/api/auth/oidc/start", h.OIDCStart)
	r.Get("/api/auth/oidc/callback", h.OIDCCallback)
	r.Post("/api/auth/oidc/exchange", h.OIDCExchange)
	r.With(s.AuthMiddleware).Put("/api/admin/oidc", h.OIDCConfigSave)
	backend := httptest.NewServer(r)
	defer backend.Close()
	if _, err := e.db.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES ('server_settings',?)`, `{"external_url":"`+backend.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, backend.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+admin.AccessToken)
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if json.NewDecoder(resp.Body).Decode(&out) != nil || resp.StatusCode != http.StatusOK {
			t.Fatal(method, path, resp.StatusCode, out)
		}
		return out
	}
	follow := func(target string) *url.URL {
		t.Helper()
		resp, err := browser.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		next, err := resp.Location()
		if err != nil {
			t.Fatal(target, resp.StatusCode, err)
		}
		return next
	}

	send("PUT", "/api/admin/oidc", map[string]any{"enabled": true, "issuer": issuer, "client_id": "client", "auto_create": true, "plex_claim": "plex_id"})
	verifier := oauth2.GenerateVerifier()
	begin := send("POST", "/api/auth/oidc/begin", map[string]string{"client": "web", "challenge": oauth2.S256ChallengeFromVerifier(verifier)})
	provider := follow(begin["start_url"].(string)).Query()
	nonce = provider.Get("nonce")
	back := follow(backend.URL + "/api/auth/oidc/callback?" + url.Values{"state": {provider.Get("state")}, "code": {"provider-code"}}.Encode())
	_, query, _ := strings.Cut(back.Fragment, "?")
	handoff, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	session := send("POST", "/api/auth/oidc/exchange", map[string]string{"code": handoff.Get("code"), "flow": handoff.Get("flow"), "verifier": verifier})
	work.Wait()

	userID := int64(session["user"].(map[string]any)["id"].(float64))
	row := e.row(userID, instanceID)
	if row == nil || row.RemoteUserID != "rey@example.com" || row.ManageAccess {
		t.Fatalf("link = %+v, logs: %s", row, e.logs)
	}
	var plexID int64
	if err := e.db.QueryRow("SELECT plex_account_id FROM plex_identities WHERE user_id=?", userID).Scan(&plexID); err != nil || plexID != 2 {
		t.Fatal(plexID, err)
	}
}
