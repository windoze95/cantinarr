package request

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMusicSearchReceiptSurvivesLostResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		proven bool
	}{
		{"own completed search", true},
		{"manual search", false},
		{"deduplicated POST", false},
		{"other request", false},
		{"extra sibling", false},
		{"failed command", false},
		{"expired history", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeLidarr{albums: `[{"id":2,"title":"GUTS","foreignAlbumId":"guts","monitored":false,"statistics":{"totalTrackCount":12}}]`}
			base := fake.handler(t)
			var marker string
			submissions, historyReads := 0, 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/command" {
					base(w, r)
					return
				}
				if r.Method == "POST" {
					submissions++
					body, _ := readAll(r)
					marker = r.Header.Get("UserAgent")
					if body != `{"albumIds":[2],"name":"AlbumSearch"}` || !strings.HasPrefix(marker, "Cantinarr-AlbumSearch/") {
						t.Errorf("unscoped submission: %s marker=%q", body, marker)
					}
					// A truncated success body is ambiguous even with HTTP 201.
					w.WriteHeader(201)
					if tc.name == "deduplicated POST" {
						fmt.Fprint(w, `{"id":53,"name":"AlbumSearch","status":"started","body":{"albumIds":[2]},"clientUserAgent":"manual"}`)
					} else {
						fmt.Fprint(w, `{"id":`)
					}
					return
				}
				historyReads++
				if historyReads == 1 {
					w.WriteHeader(503)
					return
				}
				idList, status, agent := "[2]", "completed", marker
				switch tc.name {
				case "manual search", "deduplicated POST":
					agent = ""
				case "other request":
					agent = "Cantinarr-AlbumSearch/older-attempt"
				case "extra sibling":
					idList = "[2,1]"
				case "failed command":
					status = "failed"
				case "expired history":
					fmt.Fprint(w, `[]`)
					return
				}
				fmt.Fprintf(w, `[{"id":54,"name":"AlbumSearch","status":%q,"clientUserAgent":%q,"body":{"albumIds":%s}}]`, status, agent, idList)
			}))
			defer upstream.Close()
			s, uid, inst := newLidarrMusicTestService(t, upstream.URL)
			out, err := s.createAndDispatchForTest(uid, &CreateRequest{MediaType: "music", InstanceID: inst, ForeignID: "guts", Title: "GUTS"})
			if err != nil || len(out.Delivery) != 1 || out.Delivery[0].State != "retry" {
				t.Fatalf("lost response and unreadable history: %+v, %v", out, err)
			}
			s = NewService(s.db, s.registry, nil, nil)
			if _, err := s.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
				t.Fatal(err)
			}
			s.SweepDispatch(context.Background())
			state, err := s.deliveryStates(out.RequestID)
			if err != nil || len(state) != 1 {
				t.Fatalf("delivery: %+v %v", state, err)
			}
			var receipt int
			if err := s.db.QueryRow(`SELECT music_search_command FROM request_dispatch WHERE request_id=?`, out.RequestID).Scan(&receipt); err != nil {
				t.Fatal(err)
			}
			if tc.proven {
				if state[0].State != "complete" || receipt != 54 {
					t.Fatalf("missing native receipt: %+v id=%d", state, receipt)
				}
			} else {
				if state[0].State != "attention" || state[0].Code != "music_search_uncertain" || receipt != 0 {
					t.Fatalf("unproven search counted: %+v id=%d", state, receipt)
				}
				if _, err := s.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
					t.Fatal(err)
				}
				s.SweepDispatch(context.Background())
			}
			if submissions != 1 || len(fake.monitorCalls) != 1 {
				t.Fatalf("replayed: monitor=%v command=%d", fake.monitorCalls, submissions)
			}
		})
	}
}

func TestMusicRejectedSearchRetriesOnlyTheCommand(t *testing.T) {
	fake := &fakeLidarr{albums: `[{"id":2,"foreignAlbumId":"guts","monitored":false,"statistics":{"totalTrackCount":12}}]`}
	base := fake.handler(t)
	rejected := ""
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/api/v1/command" {
			if rejected == "" {
				rejected = r.Header.Get("UserAgent")
				w.WriteHeader(429)
				return
			}
			if rejected == r.Header.Get("UserAgent") {
				t.Error("reused rejected attempt marker")
			}
		}
		base(w, r)
	}))
	defer upstream.Close()
	s, uid, inst := newLidarrMusicTestService(t, upstream.URL)
	out, err := s.createAndDispatchForTest(uid, &CreateRequest{MediaType: "music", InstanceID: inst, ForeignID: "guts", Title: "GUTS"})
	if err != nil || len(out.Delivery) != 1 || out.Delivery[0].State != "retry" {
		t.Fatalf("rejected: %+v %v", out, err)
	}
	if _, err := s.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
		t.Fatal(err)
	}
	s.SweepDispatch(context.Background())
	states, err := s.deliveryStates(out.RequestID)
	if err != nil || len(states) != 1 || states[0].State != "complete" || len(fake.monitorCalls) != 1 || len(fake.commandCalls) != 1 {
		t.Fatalf("retry: %+v writes=%v,%v err=%v", states, fake.monitorCalls, fake.commandCalls, err)
	}
}

func TestMusicAlbumAddOfExistingArtistReconcilesBeforeRetry(t *testing.T) {
	for _, mode := range []string{"accepted", "lost add response", "concurrent add conflict"} {
		t.Run(mode, func(t *testing.T) {
			const sibling = `{"id":1,"artistId":4,"foreignAlbumId":"sour","monitored":true}`
			const target = `{"id":2,"artistId":4,"foreignAlbumId":"guts","monitored":true,"statistics":{"totalTrackCount":12}}`
			fake := &fakeLidarr{albums: "[" + sibling + "]", lookupByTerm: map[string]string{
				"lidarr:guts": `[{"foreignAlbumId":"guts","title":"GUTS","artist":{"id":4,"foreignArtistId":"olivia"}}]`,
			}, addResponse: target}
			base := fake.handler(t)
			adds := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && r.URL.Path == "/api/v1/album" {
					adds++
					if mode != "accepted" {
						fake.albums = "[" + sibling + "," + target + "]"
						if mode == "lost add response" {
							w.WriteHeader(502)
						} else {
							w.WriteHeader(409)
						}
						return
					}
				}
				base(w, r)
			}))
			defer upstream.Close()
			s, uid, inst := newLidarrMusicTestService(t, upstream.URL)
			out, err := s.createAndDispatchForTest(uid, &CreateRequest{MediaType: "music", InstanceID: inst, ForeignID: "guts", Title: "GUTS"})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "lost add response" {
				if out.Delivery[0].State != "retry" {
					t.Fatal(out.Delivery)
				}
				s = NewService(s.db, s.registry, nil, nil)
				if _, err := s.DeliveryAction(context.Background(), uid, out.RequestID, "retry", ""); err != nil {
					t.Fatal(err)
				}
				s.SweepDispatch(context.Background())
			}
			states, err := s.deliveryStates(out.RequestID)
			if err != nil || len(states) != 1 || states[0].State != "complete" || adds != 1 || len(fake.monitorCalls) != 0 {
				t.Fatalf("add recovery: %+v adds=%d monitor=%v err=%v", states, adds, fake.monitorCalls, err)
			}
			if mode == "concurrent add conflict" {
				if len(fake.commandCalls) != 0 {
					t.Fatal("claimed a competing add's search", fake.commandCalls)
				}
			} else if len(fake.commandCalls) != 1 || fake.commandCalls[0] != `{"albumIds":[2],"name":"AlbumSearch"}` {
				t.Fatal("incorrect search scope", fake.commandCalls)
			}
		})
	}
}

func TestMusicFirstSearchRechecksAlbumAndAccess(t *testing.T) {
	for _, change := range []string{"unmonitor", "replaced", "revoked", "available", "downloading"} {
		t.Run(change, func(t *testing.T) {
			fake := &fakeLidarr{albums: `[{"id":2,"foreignAlbumId":"guts","monitored":false,"statistics":{"totalTrackCount":12}}]`}
			base := fake.handler(t)
			var revoke func()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if len(fake.monitorCalls) > 0 {
					switch r.URL.Path {
					case "/api/v1/album/2":
						switch change {
						case "unmonitor":
							fmt.Fprint(w, `{"id":2,"foreignAlbumId":"guts","monitored":false}`)
							return
						case "replaced":
							fmt.Fprint(w, `{"id":2,"foreignAlbumId":"sour","monitored":true,"statistics":{"totalTrackCount":11}}`)
							return
						case "revoked":
							revoke()
						case "available":
							fmt.Fprint(w, `{"id":2,"foreignAlbumId":"guts","monitored":true,"statistics":{"trackCount":12,"trackFileCount":12}}`)
							return
						}
					case "/api/v1/queue":
						if change == "downloading" {
							fmt.Fprint(w, `{"totalRecords":1,"records":[{"id":1,"albumId":2,"status":"downloading"}]}`)
							return
						}
					}
				}
				base(w, r)
			}))
			defer upstream.Close()
			s, uid, inst := newLidarrMusicTestService(t, upstream.URL)
			revoke = func() {
				if _, err := s.db.Exec(`DELETE FROM user_instance_grants WHERE user_id=?`, uid); err != nil {
					t.Error(err)
				}
			}
			out, err := s.CreateMediaRequest(uid, &CreateRequest{MediaType: "music", InstanceID: inst, ForeignID: "guts", Title: "GUTS"})
			if err != nil {
				t.Fatal(err)
			}
			s.SweepDispatch(context.Background())
			states, err := s.deliveryStates(out.RequestID)
			want := map[string]string{"unmonitor": "music_target_changed", "replaced": "music_target_changed", "revoked": "access_unavailable", "available": StatusAvailable, "downloading": StatusDownloading}[change]
			if err != nil || len(states) != 1 || states[0].Code != want || len(fake.monitorCalls) != 1 || len(fake.commandCalls) != 0 {
				t.Fatalf("%+v monitor=%v search=%v error=%v", states, fake.monitorCalls, fake.commandCalls, err)
			}
		})
	}
}
