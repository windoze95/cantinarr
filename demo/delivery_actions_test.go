package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Each action starts with the same two seeded receipts. Use an isolated
// process so an album simulation or grant change cannot escape the case.
func TestSavedDeliveryActions(t *testing.T) {
	for _, scenario := range []string{"retry album", "cancel album", "cancel book", "shared owner", "waiter", "library access", "book format retry"} {
		t.Run(scenario, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestSavedDeliveryActionChild$")
			cmd.Env = append(os.Environ(), "DEMO_DELIVERY_CASE="+scenario)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
		})
	}
}

func TestSavedDeliveryActionChild(t *testing.T) {
	scenario := os.Getenv("DEMO_DELIVERY_CASE")
	if scenario == "" {
		t.Skip("run by TestSavedDeliveryActions")
	}
	router := buildRouter()
	admin := demoTestLogin(t, router, "admin")
	owner := demoTestLogin(t, router, "user")
	kid := demoTestLogin(t, router, "kid")
	read := func(path, token string, code int) string {
		t.Helper()
		r := demoTestRequest(t, router, "GET", path, token, nil)
		if r.Code != code {
			t.Fatalf("GET %s: %d %s", path, r.Code, r.Body)
		}
		return r.Body.String()
	}
	action := func(id int, token, action string, code int, format ...string) string {
		t.Helper()
		path := fmt.Sprintf("/api/requests/%d/delivery", id)
		payload := map[string]string{"action": action}
		if len(format) > 0 {
			payload["book_format"] = format[0]
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		r := demoTestRequest(t, router, "POST", path, token, data)
		if r.Code != code {
			t.Fatalf("%s %s: %d %s", action, path, r.Code, r.Body)
		}
		return r.Body.String()
	}
	check := func(body, state string, retry, cancel bool) {
		t.Helper()
		var receipt struct {
			Delivery []struct {
				State  string
				Retry  *bool `json:"can_manage"`
				Cancel *bool `json:"can_cancel"`
			}
		}
		if err := json.Unmarshal([]byte(body), &receipt); err != nil || len(receipt.Delivery) != 1 {
			t.Fatalf("expected one delivery: %s", body)
		}
		d := receipt.Delivery[0]
		if d.State != state || d.Retry == nil || *d.Retry != retry || d.Cancel == nil || *d.Cancel != cancel {
			t.Fatalf("expected %s retry=%t cancel=%t: %s", state, retry, cancel, body)
		}
	}
	const book = "/api/requests/delivery-status?include_live=false&request_id=6"
	const album = "/api/requests/delivery-status?include_live=false&request_id=14"
	const byTitle = "/api/requests/delivery-status?media_type=book&foreign_id=60401&instance_id=" + instChaptarr
	const waiting = "/api/admin/requests/waiting"
	switch scenario {
	case "retry album", "cancel album":
		check(read(album, admin, 200), "attention", true, true)
		check(read(album, owner, 200), "attention", true, true)
		grantInstanceToUser(4, instLidarr)
		read(album, kid, 403)
		action(14, kid, "retry", 403)
		action(14, kid, "cancel", 403)
		action(14, admin, "retry", 400, "ebook")
		action(14, admin, "confirm", 400)
		want := "cancelled"
		if scenario == "retry album" {
			want = "complete"
			responses := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				go func() {
					responses <- demoTestRequest(t, router, "POST", "/api/requests/14/delivery", admin, []byte(`{"action":"retry"}`))
				}()
			}
			first, second := <-responses, <-responses
			if first.Code != 200 {
				first, second = second, first
			}
			if first.Code != 200 || second.Code != 400 {
				t.Fatalf("expected exactly one accepted retry, got %d and %d", first.Code, second.Code)
			}
			check(first.Body.String(), want, false, false)
			if live := lidarrAlbumLiveStatus(lidAlbumFID(99)); live != statusRequested {
				t.Fatalf("retry did not start album 99: %q", live)
			}
		} else {
			check(action(14, admin, "cancel", 200), want, false, false)
			if live := lidarrAlbumLiveStatus(lidAlbumFID(99)); live != "" {
				t.Fatalf("cancel started album 99: %q", live)
			}
		}
		action(14, admin, "retry", 400)
		action(14, owner, "cancel", 400)
		check(read(album, owner, 200), want, false, false)
		check(read(album, admin, 200), want, false, false)
		if strings.Contains(read(waiting, admin, 200), "The Lantern Sessions") {
			t.Fatal("album is still waiting after refresh")
		}
	case "cancel book", "shared owner", "waiter":
		grantInstanceToUser(4, instChaptarr)
		check(read(book, admin, 200), "waiting_library", false, true)
		check(read(book, owner, 200), "waiting_library", false, true)
		read(book, kid, 403)
		action(6, kid, "cancel", 403)
		reqMu.Lock()
		for _, row := range reqLog {
			if row.ID == 6 {
				row.Waiters[4] = bookFormatEbook
				row.BookFormat = bookFormatBoth
			}
		}
		reqMu.Unlock()
		if scenario == "waiter" {
			for _, path := range []string{byTitle, book} {
				text := read(path, kid, 200)
				check(text, "waiting_library", false, false)
				if strings.Contains(text, `"audiobook"`) || strings.Contains(text, "Your request") {
					t.Fatalf("waiter was shown another format or owner copy: %s", text)
				}
			}
			action(6, kid, "retry", 403)
			action(6, kid, "cancel", 403)
			return
		}
		action(6, admin, "retry", 400)
		if scenario == "shared owner" {
			action(6, owner, "cancel", 200)
			check(read(book, kid, 200), "waiting_library", false, true)
			read(book, owner, 403)
			if text := read(byTitle, owner, 200); !strings.Contains(text, `"state":"cancelled"`) {
				t.Fatalf("missing owner's personal withdrawal: %s", text)
			}
			return
		}
		action(6, admin, "cancel", 200)
		for _, path := range []string{byTitle, book} {
			text := read(path, kid, 200)
			check(text, "cancelled", false, false)
			if strings.Contains(text, "author_import") {
				t.Fatalf("cancelled receipt still reports a wait: %s", text)
			}
		}
		if strings.Contains(read(waiting, admin, 200), "The Lighthouse at Wintermere") {
			t.Fatal("book is still waiting after refresh")
		}
	case "library access":
		withUser(2, func(u *DemoUser) { delete(u.InstanceGrants, serviceLidarr) })
		text := read(album, admin, 200)
		check(text, "attention", false, true)
		if strings.Contains(text, "Retry to") {
			t.Fatalf("receipt prompts an unavailable action: %s", text)
		}
		action(14, admin, "retry", 403)
		if live := lidarrAlbumLiveStatus(lidAlbumFID(99)); live != "" {
			t.Fatalf("retry without access started album 99: %q", live)
		}
		check(action(14, admin, "cancel", 200), "cancelled", false, false)
	case "book format retry":
		action(7, owner, "retry", 200, "ebook")
		action(7, owner, "retry", 400, "ebook")
		var receipt struct {
			Delivery []struct {
				Format, State string
				Retry         bool `json:"can_manage"`
			}
		}
		text := read("/api/requests/delivery-status?request_id=7&include_live=false", owner, 200)
		if json.Unmarshal([]byte(text), &receipt) != nil || len(receipt.Delivery) != 2 {
			t.Fatalf("missing formats: %s", text)
		}
		ebook, audio := receipt.Delivery[0], receipt.Delivery[1]
		if ebook.Format != "ebook" || ebook.State != "approval" || ebook.Retry ||
			audio.Format != "audiobook" || audio.State != "attention" || !audio.Retry {
			t.Fatalf("retry changed the wrong format: %s", text)
		}
		action(7, owner, "retry", 200, "audiobook")
		action(7, owner, "retry", 400)
	}
}
