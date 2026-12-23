package request

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/discordnotify"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

func TestMusicCoverAvailabilityWorker(t *testing.T) {
	const cover = "https://coverartarchive.org/release-group/" + musicA + "/front-500"
	for _, tc := range []struct {
		name, conflict           string
		catalog, revoke, grouped bool
		noArt, artError          bool
		wantStatus, wantCover    string
		wantLookup               int32
	}{
		{name: "sole grant revoked with cover", revoke: true, wantStatus: "cancelled", wantLookup: 1},
		{name: "sole grant revoked with empty cover", revoke: true, noArt: true, wantStatus: "cancelled", wantLookup: 1},
		{name: "sole grant revoked on provider error", revoke: true, artError: true, wantStatus: "cancelled", wantLookup: 1},
		{name: "group loses one requester", revoke: true, grouped: true, wantStatus: "sent", wantCover: cover, wantLookup: 1},
		{name: "monitored catalog request reconciled by approval sweep", catalog: true, wantStatus: "sent", wantCover: cover, wantLookup: 1},
		{name: "conflicting canonical dispatch ID", catalog: true, conflict: "canonical", wantStatus: "sent"},
		{name: "conflicting catalog ID", catalog: true, conflict: "catalog", wantStatus: "sent"},
		{name: "conflicting native record", catalog: true, conflict: "record", wantStatus: "sent"},
		{name: "native record alone is insufficient", catalog: true, conflict: "provider", wantStatus: "sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var complete atomic.Bool
			lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/album":
					files := 1
					if complete.Load() {
						files = 2
					}
					fmt.Fprintf(w, `[{"id":7,"title":"Synthetic album","foreignAlbumId":%q,"monitored":true,"statistics":{"trackCount":2,"trackFileCount":%d}}]`, musicA, files)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/queue":
					fmt.Fprint(w, `{"records":[],"totalRecords":0}`)
				default:
					t.Errorf("unexpected Lidarr call: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer lidarr.Close()
			s, uid, pin := newLidarrMusicTestService(t, lidarr.URL)
			requireApproval(t, s)
			type event struct {
				Type string
				Data struct {
					Poster     string   `json:"poster_url"`
					Requesters []string `json:"requesters"`
					IDs        []int64  `json:"request_ids"`
				}
			}
			received := make(chan event, 4)
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var posted event
				if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
					t.Errorf("decode webhook: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				received <- posted
				w.WriteHeader(http.StatusNoContent)
			}))
			defer sink.Close()
			cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x42}, 32))
			if err != nil {
				t.Fatal(err)
			}
			store := instance.NewStore(s.db, cipher)
			worker := discordnotify.NewService(s.db, cipher, nil)
			worker.SetSource(s)
			events := map[string]bool{discordnotify.RequestAvailable: true}
			if err = worker.SaveWebhook(discordnotify.WebhookUpdate{Enabled: true, URL: sink.URL, Events: &events}, false); err != nil {
				t.Fatal(err)
			}

			users := []int64{uid}
			if tc.grouped {
				result, err := s.db.Exec(`INSERT INTO users(username,password_hash,role) VALUES('remaining','','user')`)
				if err != nil {
					t.Fatal(err)
				}
				remaining, _ := result.LastInsertId()
				if err := store.SetUserGrants(remaining, map[string][]string{"lidarr": {pin}}); err != nil {
					t.Fatal(err)
				}
				users = append(users, remaining)
			}
			var ids []int64
			for _, user := range users {
				req := &CreateRequest{MediaType: "music", InstanceID: pin, ForeignID: musicA, Title: "Synthetic album"}
				if tc.catalog {
					req.ForeignID = ""
					req.CatalogRef = &CatalogRef{Provider: "musicbrainz", ID: musicA}
				}
				out, err := s.CreateMediaRequest(user, req)
				if err != nil || len(out.Delivery) != 1 || out.Delivery[0].State != "approval" {
					t.Fatalf("save approval request: %+v, %v", out, err)
				}
				ids = append(ids, out.RequestID)
			}
			s.SweepDispatch(t.Context())
			for _, id := range ids {
				var foreign, canonical, state string
				var record int
				err := s.db.QueryRow(`SELECT COALESCE(r.foreign_id,''),d.canonical_foreign_id,d.state,r.book_record_id FROM request_log r JOIN request_dispatch d ON d.request_id=r.id WHERE r.id=?`, id).Scan(&foreign, &canonical, &state, &record)
				if err != nil || canonical != musicA || state != "complete" || record != 7 || tc.catalog != (foreign == "") {
					t.Fatalf("approval binding: foreign=%q canonical=%q state=%q record=%d err=%v", foreign, canonical, state, record, err)
				}
			}
			var corrupt string
			switch tc.conflict {
			case "canonical":
				corrupt = `UPDATE request_dispatch SET canonical_foreign_id='22222222-2222-4222-8222-222222222222'`
			case "catalog":
				corrupt = `UPDATE request_log SET catalog_id='22222222-2222-4222-8222-222222222222'`
			case "record":
				corrupt = `UPDATE request_dispatch SET book_record_id=8`
			case "provider":
				corrupt = `UPDATE request_log SET catalog_provider=NULL,catalog_id=NULL`
			}
			if corrupt != "" {
				if _, err := s.db.Exec(corrupt); err != nil {
					t.Fatal(err)
				}
			}

			var lookups atomic.Int32
			s.MusicCatalog = notificationArtworkCatalog{artwork: func(ctx context.Context, group string) ([]byte, error) {
				lookups.Add(1)
				if group != musicA {
					t.Errorf("wrong group looked up: %q", group)
				}
				if tc.revoke {
					if err := store.SetUserGrants(uid, map[string][]string{"lidarr": nil}); err != nil {
						t.Error(err)
						return nil, err
					}
					ok, err := s.DiscordAuthorize(ctx, uid, discordnotify.Subject{MediaType: "music", InstanceID: pin})
					if err != nil || ok {
						t.Errorf("requester is still authorized in artwork lookup: %v, %v", ok, err)
					}
				}
				if tc.artError {
					return nil, errors.New("synthetic provider outage")
				}
				if tc.noArt {
					return nil, nil
				}
				return []byte("synthetic validated image"), nil
			}}
			complete.Store(true)
			s.InvalidateMusicDigests(pin)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			worker.Start(ctx)
			waitMusicNotification(t, func() bool {
				// Let the real observer form the group, then skip the one-minute
				// wait by advancing only this synthetic row's due time.
				result, err := s.db.Exec(`UPDATE channel_notifications SET next_attempt_at=0 WHERE destination='webhook' AND status='pending' AND json_array_length(payload,'$.parts')=?`, len(ids))
				if err != nil {
					t.Fatal(err)
				}
				changed, _ := result.RowsAffected()
				return changed == 1
			})
			var status string
			waitMusicNotification(t, func() bool {
				settings, err := worker.GetWebhook()
				if err != nil {
					t.Fatal(err)
				}
				if len(settings.Recent) == 1 {
					status = settings.Recent[0].Status
				}
				return status == "sent" || status == "cancelled"
			})
			if status != tc.wantStatus || lookups.Load() != tc.wantLookup {
				t.Errorf("status=%s artwork lookups=%d; want %s/%d", status, lookups.Load(), tc.wantStatus, tc.wantLookup)
			}
			if status == "sent" {
				posted := <-received
				wantUsers, wantIDs := []string{"listener"}, ids
				if tc.grouped {
					wantUsers, wantIDs = []string{"remaining"}, ids[1:]
				}
				if posted.Type != "request.available" || posted.Data.Poster != tc.wantCover ||
					!slices.Equal(posted.Data.Requesters, wantUsers) || !slices.Equal(posted.Data.IDs, wantIDs) {
					t.Errorf("unexpected webhook: %+v", posted)
				}
			} else if len(received) != 0 {
				t.Fatal("cancelled notification reached the webhook")
			}
		})
	}
}

func waitMusicNotification(t *testing.T, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for !ready() {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("notification worker did not reach the expected state")
		}
	}
}
