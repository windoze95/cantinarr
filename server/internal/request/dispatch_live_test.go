package request

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/httpx"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// This explicitly opted-in journey mutates disposable local services. The
// manifest must point at empty instances with writable root folders, profiles,
// and no indexers or download clients. It is never used by the default suite.
var catalogCanary = flag.String("catalog-canary", "", "private JSON manifest for disposable loopback Chaptarr/Lidarr instances")

type catalogCanaryInstance struct {
	URL, Key, Container string
	// Explicitly seeded, unmonitored copies of the selected native book. This
	// exercises real monitoring/search writes without claiming a new metadata import.
	ExistingBookFixture bool
}

func TestLiveDisposableCatalogDelivery(t *testing.T) {
	if *catalogCanary == "" {
		t.Skip("pass -catalog-canary with disposable service credentials")
	}
	body, err := os.ReadFile(*catalogCanary)
	if err != nil {
		t.Fatal(err)
	}
	var configs map[string]catalogCanaryInstance
	if json.Unmarshal(body, &configs) != nil {
		t.Fatal("invalid canary manifest")
	}
	for _, serviceType := range []string{"lidarr", "chaptarr"} {
		t.Run(serviceType, func(t *testing.T) {
			cfg, present := configs[serviceType]
			if !present {
				t.Skip("service not included in disposable manifest")
			}
			target, err := url.Parse(cfg.URL)
			if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || cfg.Key == "" {
				t.Fatal("canary must use a disposable loopback service")
			}
			proxy := httputil.NewSingleHostReverseProxy(target)
			proxy.Transport = httpx.Internal()
			var outage atomic.Bool
			var dropSearchReply atomic.Bool
			var searchPosts atomic.Int32
			proxy.ModifyResponse = func(res *http.Response) error {
				if serviceType == "lidarr" && res.Request.Method == "POST" && res.Request.URL.Path == "/api/v1/command" {
					searchPosts.Add(1)
					if res.StatusCode == 201 && dropSearchReply.Swap(false) {
						return errors.New("disposable proxy lost the accepted command response")
					}
				}
				return nil
			}
			outage.Store(serviceType == "lidarr")
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if outage.Load() {
					w.Header().Set("Retry-After", "600")
					w.WriteHeader(503)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			defer gateway.Close()
			cipher, _ := secrets.NewCipher(bytes.Repeat([]byte{0x37}, 32))
			databasePath := filepath.Join(t.TempDir(), "requests.db")
			database, err := db.Open(databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { database.Close() }()
			store := instance.NewStore(database, cipher)
			inst := &instance.Instance{ServiceType: serviceType, Name: "Disposable canary", URL: gateway.URL, APIKey: cfg.Key}
			if err = store.Create(inst); err != nil {
				t.Fatal(err)
			}
			result, err := database.Exec(`INSERT INTO users(username,password_hash,role) VALUES('canary','','user')`)
			if err != nil {
				t.Fatal(err)
			}
			uid, _ := result.LastInsertId()
			if grants, x := store.ListUserGrants(uid); x != nil {
				t.Fatal(x)
			} else {
				grants[serviceType] = append(grants[serviceType], inst.ID)
				if x = store.SetUserGrants(uid, grants); x != nil {
					t.Fatal(x)
				}
			}
			if err = store.SetUserDefault(uid, serviceType, inst.ID); err != nil {
				t.Fatal(err)
			}
			s := NewService(database, instance.NewRegistry(store), nil, nil)
			req := &CreateRequest{MediaType: "music", Title: "SOUR", InstanceID: inst.ID, ForeignID: "2ae2e504-7116-4b4f-b632-9748bb18ccd2"}
			if serviceType == "chaptarr" {
				req = &CreateRequest{MediaType: "book", Title: "The Subtle Art of Not Giving a Fuck", BookFormat: "both", InstanceID: inst.ID, ForeignID: "gr:48297245", SearchTerm: "The Subtle Art of Not Giving a Fuck"}
			}
			// Refuse to run against a populated library, even on loopback.
			outage.Store(false)
			if serviceType == "chaptarr" {
				client, _, _ := s.resolveChaptarr(uid, inst.ID)
				books, e := client.GetAllBooks()
				if e != nil {
					t.Fatal("canary book library is not readable")
				}
				if cfg.ExistingBookFixture {
					if len(books) != 2 {
						t.Fatal("expected exactly two unmonitored native fixture records")
					}
					for _, book := range books {
						if book.ForeignBookID != req.ForeignID || book.Monitored || book.Statistics.BookFileCount > 0 {
							t.Fatal("book library does not contain the expected unmonitored fixture")
						}
					}
				} else if len(books) != 0 {
					t.Fatal("canary book library is not empty or readable")
				}
			} else {
				client, _, _ := s.resolveLidarr(uid, inst.ID)
				albums, e := client.GetAllAlbums()
				if e != nil || len(albums) != 0 {
					t.Fatal("canary music library is not empty or readable")
				}
				for _, path := range []string{"artist", "indexer", "downloadclient"} {
					var rows []json.RawMessage
					readCanaryLidarr(t, cfg, path, &rows)
					if len(rows) != 0 {
						t.Fatalf("disposable Lidarr must have no %s records", path)
					}
				}
			}
			outage.Store(serviceType == "lidarr")
			started := time.Now()
			var out *CreateResponse
			if serviceType == "lidarr" {
				out = requestCanaryAlbum(t, s, uid, req)
			} else {
				out, err = s.CreateMediaRequest(uid, req)
			}
			{
				t.Logf("native acknowledgement: %s", time.Since(started))
				if time.Since(started) > time.Second {
					t.Fatal("native acknowledgement exceeded one second")
				}
			}
			if err != nil || out.RequestID == 0 {
				t.Fatalf("request was not saved: %v", err)
			}
			s.SweepDispatch(context.Background())
			states, err := s.deliveryStates(out.RequestID)
			if err != nil || len(states) == 0 {
				t.Fatal("delivery intent lost")
			}
			if serviceType == "lidarr" {
				if states[0].State != "retry" || states[0].NextAttemptAt == nil {
					t.Fatalf("outage was not retained: %+v", states)
				}
				// Reopen the actual database and rebuild both service and registry.
				database.Close()
				database, err = db.Open(databasePath)
				if err != nil {
					t.Fatal(err)
				}
				s = NewService(database, instance.NewRegistry(instance.NewStore(database, cipher)), nil, nil)
				outage.Store(false)
				database.Exec(`UPDATE request_dispatch SET next_attempt_at=0`)
				verifyCanaryAlbumSearch(t, s, cfg, out.RequestID)
				client, _, _ := s.resolveLidarr(uid, inst.ID)
				albums, e := client.GetAllAlbums()
				if e != nil {
					t.Fatal(e)
				}
				matches := 0
				var guts string
				for _, album := range albums {
					if album.ForeignAlbumID == req.ForeignID {
						matches++
						if !album.Monitored {
							t.Fatal("requested release is not monitored")
						}
					} else if album.Monitored {
						t.Fatalf("sibling release was monitored: %s", album.ForeignAlbumID)
					} else if album.Title == "GUTS" {
						guts = album.ForeignAlbumID
					}
				}
				if matches != 1 {
					t.Fatalf("expected one exact live album, got %d", matches)
				}
				if guts == "" {
					t.Fatal("metadata fixture did not hydrate GUTS as an unmonitored sibling")
				}
				req.ForeignID, req.Title = guts, "GUTS"
				next := requestCanaryAlbum(t, s, uid, req)
				verifyCanaryAlbumSearch(t, s, cfg, next.RequestID)
				// The default album-only metadata profile leaves singles absent.
				// Both album siblings are already monitored. Drop the accepted
				// search response to exercise native command-history correlation.
				req.ForeignID, req.Title = "b6085650-a88d-43a3-9b63-d907a33a1cc0", "drivers license"
				singles, err := client.FindAlbums(req.ForeignID)
				if err != nil || len(singles) != 0 {
					t.Fatal("expected the drivers license single to be absent; use an album-only metadata profile")
				}
				dropSearchReply.Store(true)
				single := requestCanaryAlbum(t, s, uid, req)
				verifyCanaryAlbumSearch(t, s, cfg, single.RequestID)
				if dropSearchReply.Load() || searchPosts.Load() != 3 {
					t.Fatalf("expected three command submissions, one accepted reply lost; total=%d", searchPosts.Load())
				}
			} else {
				deadline := time.Now().Add(5 * time.Minute)
				previous := ""
				for {
					s.SweepParkedBookRequests()
					states, _ = s.deliveryStates(out.RequestID)
					ready := len(states) == 2
					for _, state := range states {
						ready = ready && state.State == "complete"
					}
					if ready {
						break
					}
					for _, state := range states {
						if state.State == "attention" {
							t.Fatalf("native delivery requires attention: %+v", states)
						}
					}
					if time.Now().After(deadline) {
						t.Fatalf("native delivery did not complete: %+v", states)
					}
					snapshot, _ := json.Marshal(states)
					if string(snapshot) != previous {
						t.Logf("native delivery still waiting: %+v", states)
						previous = string(snapshot)
					}
					time.Sleep(5 * time.Second)
					s.SweepDispatch(context.Background())
				}
				client, _, _ := s.resolveChaptarr(uid, inst.ID)
				books, err := client.GetAllBooks()
				if err != nil {
					t.Fatal(err)
				}
				formats := map[string]int{}
				for _, book := range books {
					if book.Monitored {
						if book.ForeignBookID != req.ForeignID {
							t.Fatalf("different title was targeted: %s", book.ForeignBookID)
						}
						formats[book.MediaType]++
					}
				}
				if formats["ebook"] != 1 || formats["audiobook"] != 1 {
					t.Fatalf("expected one exact record per format: %v", formats)
				}
				t.Log("delivered one eBook and one audiobook for gr:48297245 to real Chaptarr")
			}
		})
	}
}

func requestCanaryAlbum(t *testing.T, s *Service, uid int64, req *CreateRequest) *CreateResponse {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/api/requests", bytes.NewReader(body))
	request = request.WithContext(context.WithValue(request.Context(), auth.ClaimsKey, &auth.Claims{UserID: uid, Role: auth.RoleUser}))
	response := httptest.NewRecorder()
	NewHandler(s).Create(response, request)
	var out CreateResponse
	if response.Code/100 != 2 || json.Unmarshal(response.Body.Bytes(), &out) != nil || out.RequestID == 0 {
		t.Fatalf("canary request: HTTP %d %s", response.Code, response.Body)
	}
	return &out
}

func readCanaryLidarr(t *testing.T, cfg catalogCanaryInstance, path string, out any) {
	t.Helper()
	req, err := http.NewRequest("GET", strings.TrimRight(cfg.URL, "/")+"/api/v1/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", cfg.Key)
	client := http.Client{Transport: httpx.Internal(), Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(out) != nil {
		t.Fatalf("cannot read native %s (HTTP %d)", path, resp.StatusCode)
	}
}

func verifyCanaryAlbumSearch(t *testing.T, s *Service, cfg catalogCanaryInstance, requestID int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for {
		s.SweepDispatch(context.Background())
		states, err := s.deliveryStates(requestID)
		if err != nil || len(states) != 1 {
			t.Fatalf("missing delivery: %+v %v", states, err)
		}
		if states[0].State == "complete" {
			break
		}
		if states[0].Code != "music_metadata_refresh" || time.Now().After(deadline) {
			t.Fatalf("album delivery: %+v", states)
		}
		time.Sleep(time.Second)
	}
	var album, command int
	var attempt string
	if err := s.db.QueryRow(`SELECT book_record_id,music_search_command,music_search_attempt FROM request_dispatch WHERE request_id=?`, requestID).Scan(&album, &command, &attempt); err != nil || command <= 0 || album <= 0 || attempt == "" {
		t.Fatalf("missing album search receipt: album=%d command=%d err=%v", album, command, err)
	}
	request, _, err := s.loadRequest(requestID)
	if err != nil {
		t.Fatal(err)
	}
	var native struct {
		ForeignAlbumID string
		Monitored      bool
		Statistics     struct{ TotalTrackCount int }
	}
	readCanaryLidarr(t, cfg, fmt.Sprintf("album/%d", album), &native)
	if native.ForeignAlbumID != request.foreignID || !native.Monitored || native.Statistics.TotalTrackCount <= 0 {
		t.Fatalf("wrong native target: %+v", native)
	}
	for {
		var receipt struct {
			ID                            int
			Name, Status, ClientUserAgent string
			Body                          struct{ AlbumIDs []int }
		}
		readCanaryLidarr(t, cfg, fmt.Sprintf("command/%d", command), &receipt)
		if receipt.ID != command || receipt.Name != "AlbumSearch" || receipt.ClientUserAgent != "Cantinarr-AlbumSearch/"+attempt || !slices.Equal(receipt.Body.AlbumIDs, []int{album}) {
			t.Fatalf("wrong native command: %+v", receipt)
		}
		if receipt.Status == "completed" {
			t.Logf("native command %d completed: AlbumSearch albumIds=[%d]", command, album)
			return
		}
		if (receipt.Status != "queued" && receipt.Status != "started") || time.Now().After(deadline) {
			t.Fatalf("native command %d: %s", command, receipt.Status)
		}
		time.Sleep(time.Second)
	}
}
