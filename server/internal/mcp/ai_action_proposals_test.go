package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/auth"
)

func installReviewTestActor(t *testing.T, server *ToolServer, database *sql.DB) {
	t.Helper()
	server.SetSettingsChangeDatabase(database)
	mustExecSQL(t, database, `INSERT INTO users (id, username, password_hash, role) VALUES (77, 'action-author', '', 'admin')`)
	mustExecSQL(t, database, `INSERT INTO devices (id, user_id, device_name) VALUES ('device-77', 77, 'Test app')`)
	sessions := auth.NewService(database, "synthetic-only")
	server.SetCallAuthorizer(func(ctx context.Context, call CallContext) (string, error) {
		return sessions.AuthorizeInteractiveToolCall(ctx, call.UserID, call.DeviceID, call.RequireSharedAI)
	})
}

func interactiveActionTestCaller() CallContext {
	return profileToolCallContext("test-turn", "Prepare the requested action")
}

func previewAndApproveForTest(server *ToolServer, ctx context.Context, name string, raw json.RawMessage, caller CallContext) (*ToolResult, error) {
	preview, err := server.ExecuteTool(ctx, name, raw, caller)
	if err != nil {
		return preview, err
	}
	if preview.PendingApproval <= 0 {
		return preview, fmt.Errorf("no pending proposal: %s", preview.Text)
	}
	decision := CallContext{UserID: caller.UserID, DeviceID: caller.DeviceID, Origin: originCantinarrDecision}
	result, err := server.approveProfileProposal(ctx, preview.PendingApproval, decision)
	if err == nil && result.Status != profileProposalStatusApplied {
		err = errors.New(result.ResultText)
	}
	return preview, err
}

func TestAIQueueProposalCannotBeSubstitutedOrReplayed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*ToolServer, int64, *atomic.Bool)
		want  error
	}{
		{"exact approval", nil, nil},
		{"drift", func(_ *ToolServer, _ int64, drift *atomic.Bool) { drift.Store(true) }, errProfileProposalStale},
		{"expired", func(s *ToolServer, _ int64, _ *atomic.Bool) {
			now := time.Now().Add(aiActionProposalTTL + time.Minute)
			s.profileProposals.now = func() time.Time { return now }
		}, errProfileProposalNotPending},
		{"revoked", func(s *ToolServer, _ int64, _ *atomic.Bool) {
			mustExecSQL(t, s.profileProposals.db, `UPDATE devices SET revoked_at=CURRENT_TIMESTAMP WHERE id='device-77'`)
		}, ErrToolAuthorization},
		{"rejected", func(s *ToolServer, id int64, _ *atomic.Bool) {
			if ok, err := s.profileProposals.reject(id, 77, "Leave this download."); err != nil || !ok {
				t.Fatalf("reject: %v, %v", ok, err)
			}
		}, errProfileProposalNotPending},
		{"disabled", func(s *ToolServer, _ int64, _ *atomic.Bool) {
			if err := s.SetToolEnabled("remove_queue_item", false); err != nil {
				t.Fatal(err)
			}
		}, errProfileProposalToolDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var drift atomic.Bool
			recorder := &callRecorder{}
			arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET" && r.URL.Path == "/api/v3/queue":
					body := remediationMovieQueueJSON
					if drift.Load() {
						body = strings.Replace(body, "dl-1", "new-download", 1)
					}
					fmt.Fprint(w, body)
				case r.Method == "DELETE":
					recorder.record(r)
					w.WriteHeader(http.StatusOK)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(arr.Close)
			s := newDefaultInstanceToolServer(t, map[string]string{"radarr": arr.URL})
			ctx := context.Background()
			raw := json.RawMessage(`{"media_type":"movie","queue_id":42}`)
			result, err := s.ExecuteTool(ctx, "remove_queue_item", raw, externalProfileCallContext())
			if err != nil || result.PendingApproval <= 0 || len(recorder.all()) != 0 {
				t.Fatalf("preview = %+v, %v, writes %v", result, err, recorder.all())
			}
			if !strings.Contains(result.Text, "delete the download") || strings.Contains(result.Text, "dl-1") {
				t.Fatalf("preview consequence or redaction: %s", result.Text)
			}
			if _, err := s.ExecuteTool(ctx, "remove_queue_item", raw, adminCallContext()); !errors.Is(err, ErrToolAuthorization) {
				t.Fatalf("supervised read identity could propose a mutation: %v", err)
			}
			for _, caller := range []CallContext{adminApprovalCallContext(), interactiveActionTestCaller(), externalProfileCallContext()} {
				if _, err := s.approveProfileProposal(ctx, result.PendingApproval, caller); !errors.Is(err, ErrToolAuthorization) {
					t.Fatalf("unauthorized decision = %v", err)
				}
				duplicate, err := s.ExecuteTool(ctx, "remove_queue_item", raw, externalProfileCallContext())
				if err != nil || duplicate.PendingApproval != result.PendingApproval || len(recorder.all()) != 0 {
					t.Fatalf("same preview was staged twice: %+v, %v", duplicate, err)
				}
			}
			if tc.alter != nil {
				tc.alter(s, result.PendingApproval, &drift)
			}
			applied, err := s.approveProfileProposal(ctx, result.PendingApproval, initiatingDecision())
			if !errors.Is(err, tc.want) {
				t.Fatalf("decision error = %v, want %v", err, tc.want)
			}
			calls := recorder.all()
			if tc.want != nil {
				if len(calls) != 0 {
					t.Fatalf("refused decision wrote: %+v", calls)
				}
				return
			}
			if applied.Status != profileProposalStatusApplied || len(calls) != 1 || calls[0].Method != "DELETE" ||
				calls[0].URI != "/api/v3/queue/42?removeFromClient=true&blocklist=false&skipRedownload=false&changeCategory=false" || calls[0].Body != "" {
				t.Fatalf("applied = %+v, writes = %+v", applied, calls)
			}
			if _, err := s.approveProfileProposal(ctx, result.PendingApproval, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) || len(recorder.all()) != 1 {
				t.Fatalf("replay = %v, writes = %+v", err, recorder.all())
			}
		})
	}
}

func TestAIBlocklistReviewRequiresExplicitReplacementPolicy(t *testing.T) {
	const (
		missing = `{}`
		null    = `{"autoRedownloadFailed":null}`
		off     = `{"autoRedownloadFailed":false,"autoRedownloadFailedFromInteractiveSearch":true}`
		on      = `{"autoRedownloadFailed":true,"autoRedownloadFailedFromInteractiveSearch":false}`
	)
	for _, service := range []struct{ name, media, api string }{
		{"radarr", "movie", "/api/v3"}, {"sonarr", "tv", "/api/v3"},
		{"chaptarr", "book", "/api/v1"}, {"lidarr", "music", "/api/v1"},
	} {
		for _, tc := range []struct{ name, preview, approval string }{
			{"missing", missing, ""}, {"null", null, ""}, {"not boolean", `{"autoRedownloadFailed":"false"}`, ""},
			{"false to missing", off, missing}, {"false to null", off, null},
			{"false to true", off, on}, {"true to false", on, off},
			{"enabled", on, on}, {"disabled", off, off},
		} {
			t.Run(service.name+"/"+tc.name, func(t *testing.T) {
				var policy atomic.Value
				policy.Store(tc.preview)
				recorder := &callRecorder{}
				arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "GET" {
						recorder.record(r)
						return
					}
					switch r.URL.Path {
					case service.api + "/queue":
						fmt.Fprint(w, `{"totalRecords":1,"records":[{"id":42,"seriesId":3,"episodeId":55,"title":"Release","downloadClient":"Client","downloadId":"dl-42"}]}`)
					case service.api + "/episode":
						fmt.Fprint(w, `[{"id":55,"seriesId":3,"seasonNumber":1,"episodeNumber":1,"airDateUtc":"2000-01-01T00:00:00Z"}]`)
					case service.api + "/history":
						fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
					case service.api + "/config/downloadclient":
						fmt.Fprint(w, policy.Load())
					default:
						t.Errorf("unexpected read: %s", r.URL)
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(arr.Close)
				server := newDefaultInstanceToolServer(t, map[string]string{service.name: arr.URL})
				ctx := context.Background()
				input := json.RawMessage(`{"media_type":"` + service.media + `","queue_id":42,"action":"blocklist_search"}`)
				caller := interactiveActionTestCaller()
				p, err := server.ExecuteTool(ctx, "remediate_queue_item", input, caller)
				if writes := recorder.all(); len(writes) != 0 {
					t.Fatalf("preview wrote: %+v", writes)
				}
				if tc.approval == "" {
					pending, listErr := server.profileProposals.listFor("pending", caller.UserID, true)
					if err == nil || !strings.Contains(err.Error(), "failed-download settings") || len(pending) != 0 || listErr != nil {
						t.Fatalf("unknown policy: preview=%+v err=%v pending=%d listErr=%v", p, err, len(pending), listErr)
					}
					return
				}
				if err != nil || p.PendingApproval <= 0 {
					t.Fatalf("preview=%+v err=%v", p, err)
				}
				consequence := "This service is not configured to look for a replacement."
				if tc.preview == on {
					consequence = "This service is configured to look for a replacement."
				}
				want := []string{`Queue item #42: "Release" (Client)`, "Remove the queue entry, delete the download and blocklist the release.", consequence}
				stored, err := server.profileProposals.get(p.PendingApproval)
				if err != nil || !slices.Equal(stored.Diff, want) || !strings.HasSuffix(p.Text, strings.Join(want, "\n")) {
					t.Fatalf("review=%q preview=%q err=%v", stored.Diff, p.Text, err)
				}
				policy.Store(tc.approval)
				decision, err := server.approveProfileProposal(ctx, p.PendingApproval, initiatingDecision())
				writes := recorder.all()
				if tc.preview != tc.approval {
					if !errors.Is(err, errProfileProposalStale) || len(writes) != 0 {
						t.Fatalf("changed or unknown policy: status=%s err=%v writes=%+v", decision.Status, err, writes)
					}
					return
				}
				deleteCall := upstreamCall{Method: "DELETE", URI: service.api + "/queue/42?removeFromClient=true&blocklist=true&skipRedownload=false&changeCategory=false"}
				if err != nil || decision.Status != profileProposalStatusApplied || len(writes) != 1 || writes[0] != deleteCall {
					t.Fatalf("status=%s err=%v writes=%+v, want only %+v", decision.Status, err, writes, deleteCall)
				}
			})
		}
	}
}

func TestAIMediaReviewDistinguishesSameTitleRecords(t *testing.T) {
	const movies = `{"media_type":"movie","tmdb_id":50%d}`
	const shows = `{"media_type":"tv","tmdb_id":50%d}`
	for _, tc := range []struct{ service, tool, input, year, body string }{
		{"radarr", "trigger_search", movies, " (2026)", `{"name":"MoviesSearch","movieIds":[8]}`},
		{"radarr", "rescan_media", movies, " (2026)", `{"name":"RescanMovie","movieId":8}`},
		{"sonarr", "trigger_search", shows, " (2026)", `{"name":"SeriesSearch","seriesId":8}`},
		{"sonarr", "rescan_media", shows, " (2026)", `{"name":"RescanSeries","seriesId":8}`},
		{"chaptarr", "trigger_search", `{"media_type":"book","book_id":%d}`, " (2026)", `{"name":"BookSearch","bookIds":[8]}`},
		{"chaptarr", "rescan_media", `{"media_type":"book","author_id":%d}`, "", `{"name":"RescanFolders","authorIds":[8]}`},
		{"lidarr", "trigger_search", `{"media_type":"music","album_id":%d}`, " (2026)", `{"name":"AlbumSearch","albumIds":[8]}`},
		{"lidarr", "rescan_media", `{"media_type":"music","artist_id":%d}`, "", `{"name":"RescanFolders","artistIds":[8]}`},
	} {
		t.Run(tc.service+"/"+tc.tool, func(t *testing.T) {
			api := "/api/v3"
			if tc.service == "chaptarr" || tc.service == "lidarr" {
				api = "/api/v1"
			}
			recorder := &callRecorder{}
			arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					recorder.record(r)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{}`)
					return
				}
				switch r.URL.Path {
				case "/api/v3/movie":
					id := strings.TrimPrefix(r.URL.Query().Get("tmdbId"), "50")
					fmt.Fprintf(w, `[{"id":%s,"tmdbId":50%s,"title":"Same Title","year":2026,"path":"/private/movie"}]`, id, id)
				case "/api/v3/series":
					fmt.Fprint(w, `[{"id":7,"tmdbId":507,"title":"Same Title","year":2026},{"id":8,"tmdbId":508,"title":"Same Title","year":2026}]`)
				case "/api/v3/episode":
					fmt.Fprintf(w, `[{"id":55,"seriesId":%s,"seasonNumber":1,"episodeNumber":1}]`, r.URL.Query().Get("seriesId"))
				case "/api/v1/book/7", "/api/v1/book/8", "/api/v1/album/7", "/api/v1/album/8":
					fmt.Fprintf(w, `{"id":%s,"title":"Same Title","releaseDate":"2026-02-01T00:00:00Z"}`, path.Base(r.URL.Path))
				case "/api/v1/author/7", "/api/v1/author/8", "/api/v1/artist/7", "/api/v1/artist/8":
					fmt.Fprintf(w, `{"id":%s,"authorName":"Same Title","artistName":"Same Title"}`, path.Base(r.URL.Path))
				default:
					t.Errorf("unexpected read: %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(arr.Close)
			server := newDefaultInstanceToolServer(t, map[string]string{tc.service: arr.URL})
			ctx := context.Background()
			var selected int64
			for _, id := range []int{7, 8} {
				p, err := server.ExecuteTool(ctx, tc.tool, json.RawMessage(fmt.Sprintf(tc.input, id)), interactiveActionTestCaller())
				if err != nil || p.PendingApproval <= 0 || len(recorder.all()) != 0 {
					t.Fatalf("preview=%+v err=%v writes=%v", p, err, recorder.all())
				}
				stored, err := server.profileProposals.get(p.PendingApproval)
				want := fmt.Sprintf("Same Title%s · library ID #%d", tc.year, id)
				if err != nil || stored.ProfileName != want || !strings.Contains(strings.Join(stored.Diff, "\n"), want) ||
					!strings.Contains(p.Text, want) || strings.Contains(p.Text, "/private/") {
					t.Errorf("want %q; review=%q diff=%q err=%v", want, stored.ProfileName, stored.Diff, err)
				}
				selected = p.PendingApproval
			}
			decision, err := server.approveProfileProposal(ctx, selected, initiatingDecision())
			calls := recorder.all()
			bodies := []string{tc.body}
			if tc.tool == "rescan_media" {
				bodies = append(bodies, `{"name":"ProcessMonitoredDownloads"}`)
			}
			if err != nil || decision.Status != profileProposalStatusApplied || len(calls) != len(bodies) {
				t.Fatalf("decision=%+v err=%v writes=%+v", decision, err, calls)
			}
			for i, want := range bodies {
				if calls[i].Method != "POST" || calls[i].URI != api+"/command" ||
					!reflect.DeepEqual(decodeBody(t, calls[i].Body), decodeBody(t, want)) {
					t.Fatalf("command %d = %+v, want POST %s/command %s", i, calls[i], api, want)
				}
			}
		})
	}
}

func TestAIForcedImportPlansExactFilesAcrossServices(t *testing.T) {
	const file = `"path":"/fixture/download.file","downloadId":"reviewed-download","rejections":[{"reason":"Reviewed fixture","type":"permanent"}]`
	for _, tc := range []struct {
		service, media, api, candidate, mode, body string
	}{
		{"radarr", "movie", "v3", `"movie":{"id":7}`, "move",
			`{"movieId":7,"path":"/fixture/download.file","downloadId":"reviewed-download"}`},
		{"sonarr", "tv", "v3", `"series":{"id":3},"episodes":[{"id":4}]`, "move",
			`{"seriesId":3,"episodeIds":[4],"path":"/fixture/download.file","downloadId":"reviewed-download"}`},
		{"chaptarr", "book", "v1", `"author":{"id":3},"book":{"id":4}`, "auto",
			`{"authorId":3,"bookId":4,"path":"/fixture/download.file","downloadId":"reviewed-download"}`},
		{"lidarr", "music", "v1", `"artist":{"id":3},"album":{"id":4},"albumReleaseId":5,"tracks":[{"id":6}]`, "auto",
			`{"artistId":3,"albumId":4,"albumReleaseId":5,"trackIds":[6],"path":"/fixture/download.file","downloadId":"reviewed-download"}`},
	} {
		t.Run(tc.service, func(t *testing.T) {
			var drift atomic.Bool
			recorder := &callRecorder{}
			prefix := "/api/" + tc.api
			arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET" && r.URL.Path == prefix+"/queue":
					fmt.Fprint(w, `{"totalRecords":1,"records":[{"id":42,"title":"Test Release","downloadId":"reviewed-download","protocol":"usenet"}]}`)
				case r.Method == "GET" && r.URL.Path == prefix+"/manualimport":
					if r.URL.Query().Get("downloadId") != "reviewed-download" {
						t.Errorf("requested a different download: %s", r.URL.RequestURI())
					}
					candidate := "[{" + file + "," + tc.candidate + "}]"
					if drift.Load() {
						candidate = strings.Replace(candidate, "download.file", "different.file", 1)
					}
					fmt.Fprint(w, candidate)
				case r.Method == "POST" && r.URL.Path == prefix+"/command":
					recorder.record(r)
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(arr.Close)
			server := newDefaultInstanceToolServer(t, map[string]string{tc.service: arr.URL})
			ctx := context.Background()
			propose := func() *ToolResult {
				t.Helper()
				p, err := server.ExecuteTool(ctx, "execute_manual_import",
					json.RawMessage(`{"media_type":"`+tc.media+`","queue_id":42,"force":true}`), interactiveActionTestCaller())
				if err != nil || p.PendingApproval <= 0 || !strings.Contains(p.Text, "permanent rejections will be overridden") ||
					strings.Contains(p.Text, "reviewed-download") || len(recorder.all()) != 0 {
					t.Fatalf("preview=%+v, %v; writes=%v", p, err, recorder.all())
				}
				return p
			}
			p := propose()
			drift.Store(true)
			if _, err := server.approveProfileProposal(ctx, p.PendingApproval, initiatingDecision()); !errors.Is(err, errProfileProposalStale) || len(recorder.all()) != 0 {
				t.Fatalf("candidate drift: %v writes=%v", err, recorder.all())
			}
			drift.Store(false)
			p = propose()
			result, err := server.approveProfileProposal(ctx, p.PendingApproval, initiatingDecision())
			calls := recorder.all()
			if err != nil || result.Status != profileProposalStatusApplied || len(calls) != 1 ||
				calls[0].Method != "POST" || calls[0].URI != prefix+"/command" {
				t.Fatalf("decision=%+v, %v; writes=%v", result, err, calls)
			}
			got, err := canonicalJSONHash(json.RawMessage(calls[0].Body))
			want, _ := canonicalJSONHash(json.RawMessage(`{"name":"ManualImport","importMode":"` + tc.mode + `","files":[` + tc.body + `]}`))
			if err != nil || got != want {
				t.Fatalf("import payload: %s", calls[0].Body)
			}
		})
	}
}
