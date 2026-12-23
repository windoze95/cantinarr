package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// Run each walkthrough with fresh seeds and no listening sockets.
func TestDemoAdminReview(t *testing.T) {
	for _, name := range []string{"notifications", "binding", "ai", "recovery", "queue-removal", "watch", "read-only-smoke"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestDemoAdminReviewChild$")
			cmd.Env = append(os.Environ(), "DEMO_ADMIN_REVIEW="+name)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func TestDemoAdminReviewChild(t *testing.T) {
	name := os.Getenv("DEMO_ADMIN_REVIEW")
	if name == "" {
		t.Skip("run by TestDemoAdminReview")
	}
	router := buildRouter()
	admin, user := demoTestLogin(t, router, "admin"), demoTestLogin(t, router, "user")
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		res := demoTestRequest(t, router, method, path, token, []byte(body))
		if res.Code != status {
			t.Fatalf("%s %s returned %d (want %d): %s", method, path, res.Code, status, res.Body)
		}
		return res.Body.String()
	}
	mustContain := func(body string, values ...string) {
		t.Helper()
		for _, value := range values {
			if !strings.Contains(body, value) {
				t.Fatalf("missing %q in %s", value, body)
			}
		}
	}
	mustHide := func(body string, values ...string) {
		t.Helper()
		for _, value := range values {
			if strings.Contains(body, value) {
				t.Fatalf("response disclosed %q: %s", value, body)
			}
		}
	}
	asJSON := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	switch name {
	case "notifications":
		for _, tc := range []struct {
			name, secret, fields, present string
		}{
			{"discord", "demo-private-discord", `"webhook_url":"https://discord.com/api/webhooks/123/demo-private-discord"`, "has_webhook"},
			{"telegram", "123:demo_private_telegram", `"bot_token":"123:demo_private_telegram","chat_id":"-100123"`, "has_bot_token"},
			{"webhook", "https://example.invalid/private/demo", `"url":"https://example.invalid/private/demo","signing_secret":"whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="`, "has_url"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := "/api/admin/" + tc.name + "-notifications"
				payload := `{"enabled":true,"grouping_minutes":5,"events":{"request_available":true},` + tc.fields + `}`
				request("PUT", path, user, payload, 403)
				initial := request("GET", path, admin, "", 200)
				mustContain(request("POST", path+"/test", admin, payload, 200), "Simulated test only")
				if after := request("GET", path, admin, "", 200); initial != after {
					t.Fatal("a test changed saved settings")
				}
				mustHide(request("PUT", path, admin, payload, 200), tc.secret, "whsec_")
				saved := request("GET", path, admin, "", 200)
				mustContain(saved, `"`+tc.present+`":true`, `"request_available":true`, `"grouping_minutes":5`)
				mustHide(saved, tc.secret, "whsec_")
				request("PUT", path, admin, `{"enabled":false,"grouping_minutes":3}`, 400)
				request("PUT", path, admin, `{"enabled":false,"events":{"unknown":true}}`, 400)
				if after := request("GET", path, admin, "", 200); saved != after {
					t.Fatal("invalid update changed saved settings")
				}
				mustContain(request("DELETE", path, admin, "", 200), `"`+tc.present+`":false`, `"grouping_minutes":5`)
				request("POST", path+"/test", admin, "{}", 400)
				request("DELETE", path+"?reset=true", admin, "", 204)
				mustContain(request("GET", path, admin, "", 200), `"grouping_minutes":1`)
			})
		}
		const prefs = "/api/notifications/preferences"
		mustContain(request("PUT", prefs, user, `{"requester_only":true,"new_movie":true}`, 200), `"requester_only":true`)
		mustContain(request("PUT", prefs, user, `{"new_episode":true}`, 200), `"requester_only":true`, `"push_enabled":true`)
		mustContain(request("GET", prefs, admin, "", 200), `"requester_only":false`)
		request("PUT", "/api/admin/push-notifications", admin, `{"enabled":false,"categories":{"new_episode":false}}`, 200)
		mustContain(request("PUT", prefs, user, `{"server_policy":{"enabled":true}}`, 200), `"server_policy":{"categories":`, `"new_episode":false`, `"enabled":false`)
		mustContain(request("POST", "/api/notifications/test", user, "{}", 409), `"code":"push_disabled_by_server"`)
		request("PUT", "/api/auth/discord-notifications", user, `{"enabled":true,"discord_ids":["123456789012345678"],"events":{"request_available":true}}`, 200)
		mustContain(request("GET", "/api/auth/discord-notifications", user, "", 200), `"123456789012345678"`)
	case "binding":
		const policy = "/api/admin/push-notifications/unifiedpush"
		const binding = "/api/devices/push-registration"
		const settings = `{"enabled":true,"origin":"https://ntfy.example.invalid","private_address":""}`
		request("PUT", policy, user, settings, 403)
		request("PUT", policy, admin, `{"enabled":true,"origin":"https://user:password@ntfy.example.invalid"}`, 422)
		mustContain(request("PUT", policy, admin, settings, 200), `"enabled":true`)
		mustContain(request("GET", "/api/admin/setup-status", admin, "", 200), `"key":"push"`, "simulated Android registration")
		mustContain(request("GET", binding, user, "", 200), `"unifiedpush":true`, `"revision":0`, `"relay":false`)
		id, key, retire := strings.Repeat("a", 32), strings.Repeat("b", 64), strings.Repeat("c", 64)
		choice := asJSON(map[string]any{"revision": 0, "transport": "unifiedpush", "binding": id, "maintenance": key, "retirement": retire})
		mustHide(request("PUT", binding, user, choice, 202), key, retire)
		request("PUT", binding, user, choice, 202)
		request("PUT", binding, admin, choice, 409)
		request("DELETE", binding, user, `{"revision":0}`, 409)
		maintain := func(method, path, auth, body string, status int) string {
			t.Helper()
			req := httptest.NewRequest(method, binding+path, strings.NewReader(body))
			req.Header.Set("Authorization", "Push "+auth)
			out := httptest.NewRecorder()
			router.ServeHTTP(out, req)
			if out.Code != status {
				t.Fatalf("%s %s returned %d (want %d): %s", method, path, out.Code, status, out.Body)
			}
			return out.Body.String()
		}
		auth := base64.RawURLEncoding.EncodeToString(make([]byte, 16))
		subscription := asJSON(map[string]any{
			"binding": id, "sequence": 1, "endpoint": "https://ntfy.example.invalid/upabcdefghijkl?up=1",
			"p256dh": notifDemoPublicKey, "auth": auth,
		})
		confirmation := asJSON(map[string]string{"binding": id, "nonce": "demo-confirm"})
		maintain("POST", "/confirm", key, confirmation, 409)
		maintain("PUT", "/subscription", retire, subscription, 403)
		mustHide(maintain("PUT", "/subscription", key, strings.ReplaceAll(subscription, "ntfy.example.invalid", "other.example.invalid"), 422), auth, "other.example.invalid")
		maintain("PUT", "/subscription", key, subscription, 409)
		subscription = strings.Replace(subscription, `"sequence":1`, `"sequence":2`, 1)
		mustContain(maintain("PUT", "/subscription", key, subscription, 202), `"verification_pending"`)
		maintain("POST", "/confirm", key, confirmation, 204)
		mustContain(request("GET", binding, user, "", 200), `"active":"unifiedpush"`)
		mustHide(request("GET", binding, admin, "", 200), id)
		mustContain(request("POST", "/api/notifications/test", user, "{}", 503), "No notification was delivered")
		bindingBody := asJSON(map[string]string{"binding": id})
		maintain("DELETE", "/binding", key, bindingBody, 204)
		mustContain(request("GET", binding, user, "", 200), `"active_binding":"`+id+`"`)
		maintain("DELETE", "/binding", retire, bindingBody, 204)
		mustHide(request("GET", binding, user, "", 200), id)
		request("DELETE", binding, user, `{"revision":1}`, 200)
		mustContain(request("GET", binding, user, "", 200), `"managed":true`, `"revision":2`)
	case "ai":
		const credentials = "/api/admin/credentials"
		const settings = "/api/ai/settings"
		mustContain(request("GET", credentials, admin, "", 200), "claude-opus-5-5", "gemini-3.8-flash", "gpt-6.1-sol", "supports_proxy_opt_in")
		mustHide(request("GET", settings, user, "", 200), "local_openai", "supports_proxy_opt_in")
		request("PUT", credentials, user, `{"ai_model_fallback_enabled":"true"}`, 403)
		request("PUT", credentials, admin, `{"ai_model_fallback_enabled":"true"}`, 400)
		request("PUT", credentials, admin, `{"ai_model_fallback_enabled":"sometimes"}`, 400)
		request("PUT", credentials, admin, `{"local_openai_base_url":"https://private:secret@example.invalid/v1"}`, 400)
		request("PUT", credentials, admin, `{"ai_provider":"grok","ai_model":"demo-retired","grok_key":"demo-not-an-api-key","ai_model_fallback_enabled":"true"}`, 200)
		mustHide(request("GET", credentials, admin, "", 200), "demo-not-an-api-key")
		mustContain(request("GET", settings, user, "", 200), `"model_fallback_enabled":true`)
		chat := request("POST", "/api/ai/chat", user, `{"messages":[{"role":"user","content":"Hello"}]}`, 200)
		mustContain(chat, `"replacement_model":"grok-build-latest"`, `"status":"used"`, "[DONE]")
		mustContain(request("GET", settings, user, "", 200), `"model":"demo-retired"`)
		request("PUT", settings, user, `{"provider":"anthropic","model_fallback_enabled":true}`, 400)
		personal := request("PUT", settings, user, `{"provider":"gemini","model":"demo-retired","api_key":"demo-personal-placeholder","model_fallback_enabled":true}`, 200)
		mustHide(personal, "demo-personal-placeholder")
		mustContain(request("POST", "/api/ai/chat", user, `{"messages":[{"role":"user","content":"Hello"}]}`, 200),
			`"source":"personal"`, `"replacement_model":"gemini-flash-latest"`)
		request("PUT", settings, user, `{"provider":"gemini","model":"demo-retired","model_fallback_enabled":false}`, 200)
		request("POST", "/api/ai/chat", user, `{"messages":[{"role":"user","content":"Hello"}]}`, 503)
		request("DELETE", settings, user, "", 204)
		request("DELETE", credentials+"/grok_key", admin, "", 204)
		mustContain(request("GET", "/api/ai/available", user, "", 200), `"available":false`)
		request("POST", "/api/ai/chat", user, `{"messages":[{"role":"user","content":"Hello"}]}`, 503)
	case "recovery":
		for _, provider := range []string{"/api/tautulli/" + instTautulli, "/api/watch-history/" + instTracearr} {
			for _, route := range []string{"/activity", "/history", "/stats"} {
				request("GET", provider+route, admin, "", 200)
				request("GET", provider+route, user, "", 403)
			}
		}
		const issue = "/api/issues/7"
		const sonarr = "/api/instances/" + instSonarr + "/api/v3"
		const anime = "/api/instances/" + instSonarrAnime + "/api/v3"
		const radarr = "/api/instances/" + instRadarr + "/api/v3"
		const approve = "/api/admin/agent-actions/2/approve"
		mustContain(request("GET", radarr+"/queue", admin, "", 200), `"id":4211`, "stalled with no connections")
		request("POST", approve, user, "{}", 403)
		request("POST", approve, admin, `{"override":{"media_type":"movie","queue_id":12,"action":"blocklist_search"}}`, 400)
		mustContain(request("POST", approve, admin, "{}", 200), `"status":"executed"`)
		mustContain(request("GET", "/api/issues/2", admin, "", 200), `"status":"resolved"`, "simulated replacement")
		mustHide(request("GET", radarr+"/queue", admin, "", 200), `"id":4211`)
		before := request("GET", radarr+"/history", admin, "", 200)
		mustContain(before, `"downloadId":"demo-metropolis-replacement"`, `"eventType":"downloadFolderImported"`)
		request("POST", approve, admin, "{}", 200)
		if after := request("GET", radarr+"/history", admin, "", 200); before != after {
			t.Fatal("repeated approval changed the repair history")
		}
		const queue = "/queue/details?seriesId=2"
		const candidates = "/manualimport?downloadId=" + arrSReviewedDownload + "&filterExistingFiles=false"
		const history = "/history?downloadId=" + arrSReviewedDownload + "&eventType=3&pageSize=1"
		mustContain(request("GET", issue, admin, "", 200), `"status":"needs_admin"`, "S01E04 and S01E13")
		request("GET", issue, user, "", 403)
		request("GET", sonarr+candidates, user, "", 403)
		request("POST", "/api/admin/issues/7/resolve", user, "{}", 403)
		mustContain(request("GET", sonarr+queue, admin, "", 200), `"episodeId":90002104`, `"episodeId":90002113`)
		mustContain(request("GET", sonarr+history, admin, "", 200), `"totalRecords":0`)
		if body := request("GET", anime+candidates, admin, "", 200); strings.TrimSpace(body) != "[]" {
			t.Fatalf("sibling leaked candidates: %s", body)
		}
		var rows []struct {
			Path     string
			Episodes []struct{ ID int }
		}
		raw := request("GET", sonarr+candidates, admin, "", 200)
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 2 {
			t.Fatalf("bad candidates: %s", raw)
		}
		file := func(index int, path string) map[string]any {
			return map[string]any{"path": path, "seriesId": 2, "episodeIds": []int{rows[index].Episodes[0].ID}, "downloadId": arrSReviewedDownload}
		}
		first, second := file(0, rows[0].Path), file(1, rows[1].Path)
		submit := func(base string, token string, status int, files ...map[string]any) string {
			t.Helper()
			return request("POST", base+"/command", token, asJSON(map[string]any{
				"name": "ManualImport", "importMode": "move", "files": files,
			}), status)
		}
		submit(sonarr, user, 403, first)
		submit(anime, admin, 400, first)
		submit(sonarr, admin, 400, first, file(1, "/unreviewed.mkv"))
		mustContain(request("GET", sonarr+history, admin, "", 200), `"totalRecords":0`)
		var command struct{ ID int }
		if err := json.Unmarshal([]byte(submit(sonarr, admin, 201, first)), &command); err != nil || command.ID <= 0 {
			t.Fatal("missing command ID")
		}
		commandPath := "/command/" + strconv.Itoa(command.ID)
		mustContain(request("GET", sonarr+commandPath, admin, "", 200), `"status":"completed"`)
		request("GET", anime+commandPath, admin, "", 404)
		partial := request("GET", issue, admin, "", 200)
		mustContain(partial, `"status":"needs_admin"`, "1 of 2")
		mustHide(partial, "arr_state_cleared")
		mustHide(request("GET", sonarr+queue, admin, "", 200), `"episodeId":90002104`)
		submit(sonarr, admin, 400, first)
		submit(sonarr, admin, 201, second)
		mustContain(request("GET", issue, admin, "", 200), `"status":"resolved"`, `"resolution_kind":"arr_state_cleared"`, "2 of 2")
		mustContain(request("GET", sonarr+history+"&page=1", admin, "", 200), `"totalRecords":2`, `"droppedPath":"`+rows[1].Path+`"`, `"episodeId":90002113`)
		mustContain(request("GET", sonarr+history+"&page=2", admin, "", 200), `"totalRecords":2`, `"droppedPath":"`+rows[0].Path+`"`, `"episodeId":90002104`)
		mustContain(request("GET", sonarr+"/episode?seriesId=2&includeEpisodeFile=true", admin, "", 200), `"episodeFileId":200000000`, `"episodeFileId":200000001`)

		var releases []struct {
			GUID      string `json:"guid"`
			IndexerID int    `json:"indexerId"`
		}
		raw = request("GET", sonarr+"/release?episodeId=90002104", admin, "", 200)
		if err := json.Unmarshal([]byte(raw), &releases); err != nil || len(releases) == 0 {
			t.Fatalf("bad releases: %s", raw)
		}
		request("POST", anime+"/release", admin, asJSON(releases[0]), 400)
		request("POST", sonarr+"/release", admin, asJSON(releases[0]), 200)
		mustContain(request("GET", sonarr+queue, admin, "", 200), `"episodeId":90002104`, `"protocol":"torrent"`)
		mustContain(request("GET", "/api/issues/3", admin, "", 200), `"status":"observing"`)
		request("POST", sonarr+"/command", admin, `{"name":"ProcessMonitoredDownloads"}`, 201)
		mustContain(request("GET", "/api/issues/3", admin, "", 200), `"status":"resolved"`, `"resolution_kind":"arr_state_cleared"`)
		mustHide(request("GET", sonarr+queue, admin, "", 200), `"episodeId":90002104`)
	case "queue-removal":
		const sonarr = "/api/instances/" + instSonarr + "/api/v3"
		raw := request("GET", sonarr+"/queue/details?seriesId=2", admin, "", 200)
		var rows []struct {
			ID         int
			DownloadID string
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		removed := 0
		for _, row := range rows {
			if row.DownloadID == arrSReviewedDownload {
				request("DELETE", sonarr+"/queue/"+strconv.Itoa(row.ID), admin, "", 200)
				removed++
			}
		}
		if removed != 2 {
			t.Fatalf("removed %d blocked episodes, want 2", removed)
		}
		mustHide(request("GET", sonarr+"/queue/details?seriesId=2", admin, "", 200), arrSReviewedDownload)
		issue := request("GET", "/api/issues/7", admin, "", 200)
		mustContain(issue, `"status":"needs_admin"`)
		mustHide(issue, "arr_state_cleared")
	case "watch":
		const watch = "/api/media-servers/watch?"
		check := func(title string, expected map[string]string) {
			t.Helper()
			var sources []struct {
				InstanceID string `json:"instance_id"`
				State      string
				URL        string
			}
			raw := request("GET", watch+title, user, "", 200)
			if err := json.Unmarshal([]byte(raw), &sources); err != nil || len(sources) != len(expected) {
				t.Fatalf("bad Watch sources, wanted %v: %s", expected, raw)
			}
			for _, source := range sources {
				if expected[source.InstanceID] != source.State || (source.State == "found") != (source.URL != "") {
					t.Fatalf("bad Watch evidence, wanted %v: %s", expected, raw)
				}
				delete(expected, source.InstanceID)
			}
		}
		const general = "media_type=movie&tmdb_id=961"
		const tales = "media_type=tv&tvdb_id=390005"
		check(general, map[string]string{instJellyfin: "found"})
		check("media_type=tv&tmdb_id=90001", map[string]string{instJellyfin: "missing"}) // Available in Sonarr.
		check(tales, map[string]string{instJellyfin: "missing"})                         // Household Emby availability grants no Watch login.
		const grants = "/api/admin/users/2/instance-grants"
		request("PUT", grants, admin, `{"emby":["`+instEmby+`"]}`, 200)
		check(tales, map[string]string{instJellyfin: "missing"}) // Instance grant still needs an account.
		request("POST", "/api/media-servers/"+instEmby+"/account/link", user, `{"username":"jules","password":"placeholder"}`, 201)
		check(tales, map[string]string{instJellyfin: "missing", instEmby: "found"})
		check(general, map[string]string{instJellyfin: "found", instEmby: "missing"})
		request("PUT", grants, admin, `{"emby":[]}`, 200)
		check(tales, map[string]string{instJellyfin: "missing"})
		check(general, map[string]string{instJellyfin: "found"})
		mustContain(request("GET", "/api/media-servers/listen?instance_id="+instChaptarr+"&foreign_book_id=1885", user, "", 200), instAudiobookshelf)
	case "read-only-smoke":
		// Change seed state before exercising the exact reads the public probe uses.
		request("PUT", "/api/admin/downloads/settings", admin, `{"user_scope":"mine"}`, 200)
		before := request("GET", "/api/admin/devices", admin, "", 200)
		basic := func(method, path, account string, status int) {
			t.Helper()
			req := httptest.NewRequest(method, path, nil)
			req.SetBasicAuth(account, "demo")
			out := httptest.NewRecorder()
			router.ServeHTTP(out, req)
			if out.Code != status || (status == 200 && out.Header().Get("Cache-Control") != "no-store") {
				t.Fatalf("%s %s as %s: %d %s", method, path, account, out.Code, out.Body)
			}
			mustHide(out.Body.String(), "access_token", "refresh_token")
		}
		basic("GET", "/api/auth/me", "admin", 200)
		basic("GET", "/api/auth/me", "user", 200)
		basic("GET", "/api/config", "user", 200)
		basic("GET", "/api/requests", "user", 200)
		basic("GET", "/api/admin/requests/history", "admin", 200)
		basic("GET", "/api/admin/requests/history", "user", 403)
		basic("GET", "/api/admin/requests/history?limit=1", "admin", 401)
		basic("GET", "/api/admin/devices", "admin", 401)
		basic("POST", "/api/requests", "user", 401)
		if after := request("GET", "/api/admin/devices", admin, "", 200); after != before {
			t.Fatal("read-only probes changed devices or last-seen")
		}
	default:
		t.Fatalf("unknown walkthrough %q", name)
	}
}
