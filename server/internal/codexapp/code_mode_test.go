package codexapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/credentials"
	projectdb "github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/mcp"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// TestRealAppServerDeliversToolCalls runs the remediation entry point against
// the pinned app-server with a local stand-in for the model provider. The fake
// app-server cannot catch a disabled code-mode host because the failure is
// inside Codex: the turn completes normally but no tool call ever arrives.
func TestRealAppServerDeliversToolCalls(t *testing.T) {
	binary := os.Getenv("CANTINARR_CODEX_APP_SERVER_SMOKE_BINARY")
	if binary == "" {
		t.Skip("pinned Codex app-server is not installed in this test environment")
	}
	codeModeCall := map[string]any{
		"type": "custom_tool_call", "id": "ctc_1", "call_id": "call_1", "name": "exec",
		"input": `text(JSON.stringify(await tools.get_queue({title: "Example"})));`,
	}
	directCall := map[string]any{
		"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "get_queue",
		"arguments": `{"title":"Example"}`,
	}
	for _, test := range []struct {
		model string
		call  map[string]any
	}{
		{"gpt-6-astra", codeModeCall},
		{"gpt-5.6-luna", codeModeCall},
		{"gpt-5.5", directCall},
	} {
		t.Run(test.model, func(t *testing.T) {
			manager, runtimeDir := realAppServerManager(t, binary, test.call)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			result, err := manager.RunSharedAutonomousTurn(ctx, test.model, "base", "context", "inspect the issue",
				[]mcp.Tool{{
					Name:        "get_queue",
					Description: "Read the queue",
					InputSchema: map[string]any{
						"type":       "object",
						"properties": map[string]any{"title": map[string]any{"type": "string"}},
					},
				}}, 4096)
			if err != nil {
				t.Fatalf("autonomous turn: %v", err)
			}
			if len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != "get_queue" {
				t.Fatalf("tool calls = %#v, want one get_queue call", result.ToolCalls)
			}
			var input map[string]string
			if err := json.Unmarshal(result.ToolCalls[0].Input, &input); err != nil || input["title"] != "Example" {
				t.Fatalf("tool input = %s (%v)", result.ToolCalls[0].Input, err)
			}
			assertRuntimeEmpty(t, runtimeDir)
		})
	}
}

// realAppServerManager wires the pinned binary to a Responses API stand-in that
// requests call on the first turn and answers with text afterwards.
func realAppServerManager(t *testing.T, binary string, call map[string]any) (*Manager, string) {
	t.Helper()
	// Keep the loopback provider off any proxy inherited from the environment.
	for _, name := range proxyEnvironmentVariables {
		t.Setenv(name, "")
	}
	var requests atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		number := requests.Add(1)
		item := call
		if number > 1 {
			item = map[string]any{
				"type": "message", "id": "msg_1", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "done"}},
			}
		}
		id := fmt.Sprintf("resp_%d", number)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": id}},
			{"type": "response.output_item.done", "item": item},
			{"type": "response.completed", "response": map[string]any{
				"id":    id,
				"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
			}},
		} {
			payload, err := json.Marshal(event)
			if err != nil {
				t.Errorf("encode provider event: %v", err)
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], payload)
		}
	}))
	t.Cleanup(provider.Close)

	database, err := projectdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	manager := NewManager(database, cipher, mcp.NewToolServer(credentials.NewRegistry(database, cipher), nil, nil, nil), Options{
		Binary:     binary,
		RuntimeDir: runtimeDir,
		Args: []string{
			"-c", `model_provider="fake"`,
			"-c", fmt.Sprintf(`model_providers.fake={name="fake",base_url="%s/v1",wire_api="responses",supports_websockets=false}`, provider.URL),
		},
		AllowDiskRuntimeForTests: true,
	})
	if !manager.Available() {
		t.Fatalf("app-server unavailable: %v", manager.AvailabilityError())
	}
	if err := manager.saveAccount(SharedAccount(), []byte(`{"OPENAI_API_KEY":"test-only"}`), AccountStatus{Connected: true}); err != nil {
		t.Fatal(err)
	}
	return manager, runtimeDir
}
