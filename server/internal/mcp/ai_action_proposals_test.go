package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
