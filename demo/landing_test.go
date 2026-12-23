package main

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestLandingPageConnectsToConfiguredDemo(t *testing.T) {
	const serverURL = "http://127.0.0.1:8484/demo%20path?next=a+b&mode=sample"
	originalURL := demoServerURL
	t.Cleanup(func() { demoServerURL = originalURL })
	demoServerURL = serverURL
	router := buildRouter()
	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("landing status = %d, want 200", page.Code)
	}
	rendered := page.Body.String()

	for _, want := range []string{
		`<html lang="en">`,
		`<link rel="icon" href="/static/favicon.png?v=transparent-1" type="image/png">`,
		`<img src="/static/lockup.svg?v=transparent-1" alt="Cantinarr" width="155" height="40" style="border-radius:0" />`,
		`<h1 id="demo-title">Try Cantinarr.</h1>`,
		`<code>` + html.EscapeString(serverURL) + `</code>`,
		`<dt>Household user</dt>`,
		`<dt>Demo administrator</dt>`,
		`These are separate sessions.`,
		`<h2 id="capabilities-title">Try a walkthrough.</h2>`,
		`Sonarr → Queue`,
		`Manual import`,
		`S01E04`,
		`S01E13`,
		`There is no playback`,
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered landing page is missing %q", want)
		}
	}

	type session struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		DeviceID     string `json:"device_id"`
		User         struct {
			ID   int
			Role string
		}
	}
	request := func(method, path, bearer string, body any) *httptest.ResponseRecorder {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal("could not encode request")
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(payload))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	redeem := func(token string) *httptest.ResponseRecorder {
		// Role and user ID supplied by the caller must have no effect.
		return request(http.MethodPost, "/api/auth/connect", "", map[string]any{
			"token": token, "device_name": "Landing role test", "role": "admin", "user_id": 1,
		})
	}
	connectToken := func(t *testing.T, link string) string {
		t.Helper()
		uri, err := url.Parse(link)
		if err != nil || uri.Scheme != "cantinarr" || uri.Host != "connect" {
			t.Fatal("invalid connect link format")
		}
		query, err := url.ParseQuery(uri.RawQuery)
		if err != nil || len(query) != 2 || len(query["token"]) != 1 ||
			len(query["server"]) != 1 || query.Get("token") == "" || query.Get("server") != serverURL {
			t.Fatal("connect query did not round-trip token and configured server")
		}
		return query.Get("token")
	}
	sessions := map[string]bool{}
	checkRole := func(t *testing.T, token string, userID int, role string, adminStatus int) {
		t.Helper()
		for range 2 {
			res := redeem(token)
			if res.Code != http.StatusOK {
				t.Fatalf("redemption status = %d, want 200", res.Code)
			}
			var s session
			if json.Unmarshal(res.Body.Bytes(), &s) != nil {
				t.Fatal("could not decode session")
			}
			if s.User.ID != userID || s.User.Role != role {
				t.Fatalf("redemption did not sign in as seeded %s", role)
			}
			for _, value := range []string{s.AccessToken, s.RefreshToken, s.DeviceID} {
				if value == "" || sessions[value] {
					t.Fatal("redemptions must issue distinct, nonempty sessions")
				}
				sessions[value] = true
			}
			res = request(http.MethodGet, "/api/admin/users", s.AccessToken, nil)
			if res.Code != adminStatus {
				t.Fatalf("admin-only endpoint status = %d, want %d", res.Code, adminStatus)
			}
		}
	}

	for _, tc := range []struct {
		label       string
		userID      int
		role        string
		adminStatus int
	}{
		{"Open in Cantinarr", 1, roleAdmin, http.StatusOK},
		{"Try as a household user", 2, roleUser, http.StatusForbidden},
	} {
		t.Run(tc.label, func(t *testing.T) {
			anchor := regexp.MustCompile(`<a\b[^>]*\bhref="([^"]+)"[^>]*>` + regexp.QuoteMeta(tc.label) + `</a>`)
			links := anchor.FindAllStringSubmatch(rendered, -1)
			if len(links) != 1 {
				t.Fatalf("found %d matching links, want one", len(links))
			}
			token := connectToken(t, html.UnescapeString(links[0][1]))
			if token == demoConnectTokenStr {
				t.Error("landing should use a separate credential from the legacy reviewer link")
			}
			checkRole(t, token, tc.userID, tc.role, tc.adminStatus)
			otherRole := roleUser
			if tc.role == roleUser {
				otherRole = roleAdmin
			}
			withUser(tc.userID, func(u *DemoUser) { u.Role = otherRole })
			t.Cleanup(func() { withUser(tc.userID, func(u *DemoUser) { u.Role = tc.role }) })
			if res := redeem(token); res.Code != http.StatusBadRequest {
				t.Fatalf("redemption after role change status = %d, want 400", res.Code)
			}
		})
	}
	t.Run("legacy reviewer link", func(t *testing.T) {
		checkRole(t, demoConnectTokenStr, 2, roleUser, http.StatusForbidden)
		withUser(2, func(u *DemoUser) { u.Role = roleAdmin })
		t.Cleanup(func() { withUser(2, func(u *DemoUser) { u.Role = roleUser }) })
		if res := redeem(demoConnectTokenStr); res.Code != http.StatusBadRequest {
			t.Fatalf("reviewer redemption after role change status = %d, want 400", res.Code)
		}
	})
	t.Run("invalid link", func(t *testing.T) {
		if res := redeem("invalid-demo-connect-fixture"); res.Code != http.StatusBadRequest {
			t.Fatalf("invalid redemption status = %d, want 400", res.Code)
		}
	})
	t.Run("generated invite", func(t *testing.T) {
		adminAccess, err := mintAccessToken(demoUsers[1], seedDeviceAdmin)
		if err != nil {
			t.Fatal("could not prepare administrator session")
		}
		res := request(http.MethodPost, "/api/admin/connect-token", adminAccess, map[string]string{
			"name": "landing-test-invite", "server_url": serverURL,
		})
		if res.Code != http.StatusCreated {
			t.Fatalf("generate invite status = %d, want 201", res.Code)
		}
		var invite struct{ Link string }
		if json.Unmarshal(res.Body.Bytes(), &invite) != nil {
			t.Fatal("could not decode invite")
		}
		token := connectToken(t, invite.Link)
		if res := redeem(token); res.Code != http.StatusOK {
			t.Fatalf("initial invite redemption status = %d, want 200", res.Code)
		}
		if res := redeem(token); res.Code != http.StatusBadRequest {
			t.Fatalf("repeated invite redemption status = %d, want 400", res.Code)
		}
	})
}

func TestLandingPageWalkthroughsAllowNarrowCards(t *testing.T) {
	// The unbroken queue name must wrap inside both the stacked phone card
	// and the two-column tablet card without clipping the copyable text.
	if !strings.Contains(demoLandingTemplate, `<strong>Classic.Science.Theater.S01.Review.Pack-DEMO</strong>`) {
		t.Fatal("missing the full blocked download name")
	}
	css, _, _ := strings.Cut(demoLandingTemplate, "</style>")
	_, phone, _ := strings.Cut(css, "@media (max-width: 600px)")
	for _, check := range []struct{ scope, selector, declaration string }{
		{css, ".walkthroughs", "repeat(2, minmax(0, 1fr))"},
		{phone, ".walkthroughs", "grid-template-columns: minmax(0, 1fr)"},
		{css, ".walkthrough", "min-width: 0"},
		{css, ".walkthrough", "overflow-wrap: anywhere"},
		{css, ".account", "grid-template-columns: minmax(0, 1fr) auto"},
	} {
		_, after, _ := strings.Cut(check.scope, check.selector+" {")
		rule, _, _ := strings.Cut(after, "}")
		if !strings.Contains(rule, check.declaration) {
			t.Errorf("%s needs %q for narrow layouts", check.selector, check.declaration)
		}
	}
}

func TestLandingPageServesBrandAssets(t *testing.T) {
	for _, test := range []struct {
		path        string
		contentType string
		want        []byte
	}{
		{path: "/static/lockup.svg", contentType: "image/svg+xml", want: demoLockup},
		{path: "/static/logo.png", contentType: "image/png", want: demoLogo},
		{path: "/static/favicon.png", contentType: "image/png", want: demoFavicon},
		{path: "/static/fonts/schibsted-var.woff2", contentType: "font/woff2", want: demoFont},
		{path: "/static/fonts/SchibstedGrotesk-OFL.txt", contentType: "text/plain; charset=utf-8", want: demoFontLicense},
	} {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			res := httptest.NewRecorder()

			buildRouter().ServeHTTP(res, req)

			if res.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d", test.path, res.Code, http.StatusOK)
			}
			if got := res.Header().Get("Content-Type"); got != test.contentType {
				t.Fatalf("GET %s Content-Type = %q, want %q", test.path, got, test.contentType)
			}
			if !bytes.Equal(res.Body.Bytes(), test.want) {
				t.Fatalf("GET %s did not return the embedded brand asset", test.path)
			}
		})
	}
}
