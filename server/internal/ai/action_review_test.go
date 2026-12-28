package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/credentials"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/mcp"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"google.golang.org/genai"
)

const queueProposalArgs = `{"media_type":"movie","queue_id":42}`

func actionReviewFixture(t *testing.T) (*Handler, *credentials.Registry, ChatContext, *atomic.Int32) {
	t.Helper()
	h, creds, database, id := newResolverTestHandler(t)
	if _, err := database.Exec(`UPDATE users SET role='admin',ai_shared_enabled=1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO devices (id,user_id,device_name) VALUES ('review-device',?,'Cantinarr test')`, id); err != nil {
		t.Fatal(err)
	}
	writes := new(atomic.Int32)
	arr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path != "/api/v3/queue" {
			t.Errorf("unexpected arr read %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"totalRecords":1,"records":[{"id":42,"movieId":7,"downloadId":"fixture","title":"Synthetic Download"}]}`)
	}))
	t.Cleanup(arr.Close)
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x51}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := instance.NewStore(database, cipher)
	if err := store.Create(&instance.Instance{
		ServiceType: "radarr", Name: "Movies", URL: arr.URL, APIKey: "local-fixture", IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}
	h.toolServer = mcp.NewToolServer(creds, nil, instance.NewRegistry(store), nil)
	h.toolServer.SetSettingsChangeDatabase(database)
	h.conversations = newConversationStore()
	authService := auth.NewService(database, "local-fixture")
	h.toolServer.SetCallAuthorizer(func(ctx context.Context, call mcp.CallContext) (string, error) {
		return authService.AuthorizeInteractiveToolCall(ctx, call.UserID, call.DeviceID, call.RequireSharedAI)
	})
	return h, creds, ChatContext{
		UserID: id, Role: auth.RoleAdmin, DeviceID: "review-device",
		RequireSharedAI: true, InteractiveTurnID: "fixture-turn", TrustedUserText: "Explain this download; do not delete it.",
	}, writes
}

func TestProviderAdaptersForwardOnlyServerAuthoredPendingActions(t *testing.T) {
	for _, provider := range []string{"anthropic", "openai-compatible", "gemini"} {
		t.Run(provider, func(t *testing.T) {
			h, _, chat, writes := actionReviewFixture(t)
			var pending []mcp.PendingApproval
			cb := StreamCallbacks{OnToolResult: func(_ string, data any) {
				if action, ok := data.(mcp.PendingApproval); ok {
					pending = append(pending, action)
				}
			}}
			ctx := context.Background()
			watch := &carouselWatch{}
			var transcript transcriptBlock
			var err error
			switch provider {
			case "anthropic":
				var call anthropic.ToolUseBlock
				if err := json.Unmarshal([]byte(`{"type":"tool_use","id":"call","name":"remove_queue_item","input":`+queueProposalArgs+`}`), &call); err != nil {
					t.Fatal(err)
				}
				_, transcript, err = (&Service{toolServer: h.toolServer}).runTool(ctx, call, chat, cb, watch)
			case "openai-compatible":
				_, transcript, err = (&openAIService{toolServer: h.toolServer}).runOpenAITool(ctx,
					openAIToolCall{ID: "call", Function: openAIFunctionCall{Name: "remove_queue_item", Arguments: queueProposalArgs}},
					chat, cb, watch)
			case "gemini":
				_, transcript, err = (&geminiService{toolServer: h.toolServer}).runGeminiTool(ctx,
					&genai.FunctionCall{ID: "call", Name: "remove_queue_item", Args: map[string]any{"media_type": "movie", "queue_id": 42}},
					chat, cb, watch)
			}
			if err != nil || len(pending) != 1 || pending[0].ID <= 0 || !strings.Contains(transcript.Content, "Nothing was written") || writes.Load() != 0 {
				t.Fatalf("pending=%v transcript=%+v err=%v writes=%d", pending, transcript, err, writes.Load())
			}
		})
	}
}

func TestChatHTTPStreamsPendingActionAndOldClientFallback(t *testing.T) {
	for _, version := range []string{"", "?review=1"} {
		t.Run(version, func(t *testing.T) {
			h, creds, chat, writes := actionReviewFixture(t)
			var turns atomic.Int32
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
					t.Errorf("unexpected fixture provider request: %s %s", r.Method, r.URL.Path)
				}
				switch turns.Add(1) {
				case 1:
					writeNudgeToolCallSSE(w, "proposal", "remove_queue_item", queueProposalArgs)
				case 2:
					writeNudgeToolCallSSE(w, "fake-consent", "apply_profile_change", `{"change_reference":"approved"}`)
				default:
					writeOpenAITextSSE(w)
				}
			}))
			t.Cleanup(model.Close)
			if err := creds.SetAIConfig(credentials.AIProviderLocalOpenAI, "local-test"); err != nil {
				t.Fatal(err)
			}
			if err := creds.SetSetting(credentials.KeyLocalOpenAIBaseURL, model.URL+"/v1"); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/api/ai/chat"+version, strings.NewReader(`{"messages":[{"role":"user","content":"Explain my downloads"}]}`))
			r = r.WithContext(context.WithValue(r.Context(), auth.ClaimsKey, &auth.Claims{
				UserID: chat.UserID, Role: chat.Role, DeviceID: chat.DeviceID,
			}))
			w := httptest.NewRecorder()
			h.Chat(w, r)
			body := w.Body.String()
			if w.Code != http.StatusOK || strings.Count(body, `"action_pending"`) != 1 ||
				strings.Contains(body, `"configuration_change"`) || writes.Load() != 0 ||
				(strings.Contains(body, "Update Cantinarr") != (version == "")) {
				t.Fatalf("chat response: %d %s; writes=%d", w.Code, body, writes.Load())
			}
		})
	}
}

func TestResponsesAdaptersKeepAIActionPending(t *testing.T) {
	for _, provider := range []string{"openai", "grok_oauth"} {
		t.Run(provider, func(t *testing.T) {
			h, _, chat, writes := actionReviewFixture(t)
			args, err := json.Marshal(queueProposalArgs)
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/responses" {
					t.Errorf("unexpected fixture provider request: %s %s", r.Method, r.URL.Path)
				}
				if requests.Add(1) == 1 {
					writeResponsesOutput(w, `[{"id":"fc","type":"function_call","call_id":"call","name":"remove_queue_item","arguments":`+string(args)+`,"status":"completed"}]`)
				} else {
					writeResponsesOutput(w, responsesTextOutput)
				}
			}))
			t.Cleanup(model.Close)
			t.Setenv("OPENAI_BASE_URL", model.URL+"/v1")
			t.Setenv("GROK_OAUTH_BASE_URL", model.URL+"/v1")
			service := NewOpenAIService("fixture", "gpt-6.1-sol", "", "", h.toolServer).responsesAdapter()
			if provider == "grok_oauth" {
				service = NewGrokOAuthService("fixture", "grok-4.6", "", h.toolServer)
			}
			var proposal mcp.PendingApproval
			_, err = service.SendMessage(context.Background(), transcript{textTranscriptMessage("user", "Review this download")}, chat, StreamCallbacks{
				OnToolResult: func(_ string, data any) { proposal, _ = data.(mcp.PendingApproval) },
			})
			if err != nil || proposal.ID <= 0 || requests.Load() != 2 || writes.Load() != 0 {
				t.Fatalf("proposal=%+v requests=%d writes=%d err=%v", proposal, requests.Load(), writes.Load(), err)
			}
		})
	}
}
