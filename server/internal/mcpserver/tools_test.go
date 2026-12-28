package mcpserver

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	mcplib "github.com/mark3labs/mcp-go/mcp"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	internalmcp "github.com/windoze95/cantinarr-server/internal/mcp"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

func TestExternalMCPToolListHidesInAppChatOnlyTools(t *testing.T) {
	toolServer := internalmcp.NewToolServer(nil, nil, nil, nil)
	// preview_profile_change is deliberately DISCOVERABLE externally: from an
	// external client it parks an admin-approval proposal instead of arming
	// the same-turn apply. apply_profile_change stays in-app-only — no
	// external path may complete the write itself.
	flags := map[string]*bool{
		"preview_profile_change": nil,
		"apply_profile_change":   nil,
	}
	for _, tool := range toolServer.AllTools() {
		if _, tracked := flags[tool.Name]; tracked {
			inAppOnly := tool.InAppChatOnly
			flags[tool.Name] = &inAppOnly
		}
	}
	if flags["preview_profile_change"] == nil || *flags["preview_profile_change"] {
		t.Fatalf("preview_profile_change is missing or hidden from external MCP; it must be listed (it parks proposals externally)")
	}
	if flags["apply_profile_change"] == nil || !*flags["apply_profile_change"] {
		t.Fatalf("apply_profile_change is missing or is not marked InAppChatOnly")
	}

	ctx := context.WithValue(context.Background(), roleKey, auth.RoleAdmin)
	listed := []mcplib.Tool{
		mcplib.NewTool("get_queue"),
		mcplib.NewTool("preview_profile_change"),
		mcplib.NewTool("apply_profile_change"),
	}
	filtered := ToolListFilter(toolServer)(ctx, listed)
	if len(filtered) != 2 || filtered[0].Name != "get_queue" || filtered[1].Name != "preview_profile_change" {
		t.Fatalf("external MCP tool list = %#v, want get_queue and preview_profile_change", toolNames(filtered))
	}

	guide := agentGuideText(toolServer, auth.RoleAdmin)
	if !strings.Contains(guide, "get_queue") || !strings.Contains(guide, "preview_profile_change") {
		t.Fatalf("external MCP guide omitted an available tool:\n%s", guide)
	}
	if strings.Contains(guide, "apply_profile_change") {
		t.Fatalf("external MCP guide advertised in-app-only tool apply_profile_change:\n%s", guide)
	}
}

func TestExternalMCPDirectCallHasNoTrustedInteractiveProvenance(t *testing.T) {
	toolServer := internalmcp.NewToolServer(nil, nil, nil, nil)
	var observed internalmcp.CallContext
	toolServer.SetCallAuthorizer(func(_ context.Context, callCtx internalmcp.CallContext) (string, error) {
		observed = callCtx
		return auth.RoleAdmin, nil
	})

	ctx := context.WithValue(context.Background(), userIDKey, int64(23))
	ctx = context.WithValue(ctx, roleKey, auth.RoleAdmin)
	ctx = context.WithValue(ctx, deviceIDKey, "device-23")
	result, err := makeToolHandler(toolServer, "apply_profile_change")(ctx, mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name: "apply_profile_change",
			Arguments: map[string]any{
				"change_reference": "external-mcp-cannot-confirm",
			},
		},
	})
	if err != nil {
		t.Fatalf("external MCP handler: %v", err)
	}
	if observed.UserID != 23 || observed.Role != auth.RoleAdmin || observed.DeviceID != "device-23" || !observed.Reauthorize {
		t.Fatalf("external MCP actor context = %#v", observed)
	}
	if observed.Origin != internalmcp.OriginExternalMCP || observed.TrustedUserText != "" || observed.InteractiveTurnID != "" {
		t.Fatalf("external MCP trusted provenance = %#v", observed)
	}
	if result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("direct in-app-only call result = %#v", result)
	}
	content, ok := mcplib.AsTextContent(result.Content[0])
	if !ok || !strings.Contains(content.Text, "authenticated decision in Cantinarr") {
		t.Fatalf("direct in-app-only call did not fail closed: %#v", result.Content)
	}
}

func TestExternalMCPHTTPParksConsequentialAction(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES (23,'test-admin','','admin');
		INSERT INTO devices(id,user_id,device_name) VALUES ('test-mcp-device',23,'Test MCP');`); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		if r.Method != "GET" || r.URL.Path != "/api/v3/queue" {
			t.Errorf("unexpected arr call: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"totalRecords":1,"records":[{"id":42,"title":"Synthetic Release","downloadId":"isolated-download","movieId":7}]}`)
	}))
	t.Cleanup(upstream.Close)
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x52}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := instance.NewStore(database, cipher)
	if err := store.Create(&instance.Instance{
		ServiceType: "radarr", Name: "Movies", URL: upstream.URL, APIKey: "test-fixture", IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}
	server := internalmcp.NewToolServer(nil, nil, instance.NewRegistry(store), nil)
	server.SetSettingsChangeDatabase(database)
	authService := auth.NewService(database, "synthetic-only")
	server.SetCallAuthorizer(func(ctx context.Context, call internalmcp.CallContext) (string, error) {
		return authService.AuthorizeInteractiveToolCall(ctx, call.UserID, call.DeviceID, call.RequireSharedAI)
	})
	handler := NewMCPHandler(server)
	post := func(body, sessionID string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), auth.ClaimsKey, &auth.Claims{
			UserID: 23, Role: auth.RoleAdmin, DeviceID: "test-mcp-device",
		}))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			r.Header.Set("Mcp-Session-Id", sessionID)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	init := post(initializeRequest, "")
	sessionID := init.Header().Get("Mcp-Session-Id")
	if init.Code != 200 || sessionID == "" {
		t.Fatalf("initialize: %d %s", init.Code, init.Body)
	}
	_ = post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, sessionID)
	result := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remove_queue_item","arguments":{"media_type":"movie","queue_id":42}}}`, sessionID)
	if result.Code != 200 || !strings.Contains(result.Body.String(), "awaiting review in Cantinarr") ||
		strings.Contains(result.Body.String(), "isolated-download") || writes.Load() != 0 {
		t.Fatalf("MCP result: %d %s, writes=%d", result.Code, result.Body, writes.Load())
	}
	var origin, status string
	var proposer int
	if err := database.QueryRow(`SELECT origin,status,proposed_by FROM profile_change_proposals WHERE action_kind='remove_queue_item'`).Scan(&origin, &status, &proposer); err != nil || origin != "external_mcp" || status != "pending" || proposer != 23 {
		t.Fatalf("parked origin=%q status=%q proposer=%d: %v", origin, status, proposer, err)
	}
}

func TestMCPToolAnnotationsCoverRegistry(t *testing.T) {
	toolServer := internalmcp.NewToolServer(nil, nil, nil, nil)
	for _, tool := range toolServer.AllTools() {
		if _, ok := mcpToolBehaviors[tool.Name]; !ok {
			t.Errorf("tool %q has no MCP behavior classification", tool.Name)
		}
	}
	for name := range mcpToolBehaviors {
		found := false
		for _, tool := range toolServer.AllTools() {
			if tool.Name == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("MCP behavior classification references unknown tool %q", name)
		}
	}
}

func TestMCPToolAnnotationsDescribeReadAndMutationBehavior(t *testing.T) {
	readOnly := mcpToolAnnotations("search_movies")
	if readOnly.Title != "Search Movies" || readOnly.ReadOnlyHint == nil || !*readOnly.ReadOnlyHint ||
		readOnly.DestructiveHint == nil || *readOnly.DestructiveHint ||
		readOnly.IdempotentHint == nil || !*readOnly.IdempotentHint ||
		readOnly.OpenWorldHint == nil || !*readOnly.OpenWorldHint {
		t.Fatalf("search annotation = %#v", readOnly)
	}

	proposal := mcpToolAnnotations("remove_queue_item")
	if proposal.Title != "Remove Queue Item" || proposal.ReadOnlyHint == nil || *proposal.ReadOnlyHint ||
		proposal.DestructiveHint == nil || *proposal.DestructiveHint ||
		proposal.IdempotentHint == nil || *proposal.IdempotentHint {
		t.Fatalf("remove proposal annotation = %#v", proposal)
	}

	unknown := mcpToolAnnotations("future_tool")
	if unknown.DestructiveHint == nil || !*unknown.DestructiveHint || unknown.ReadOnlyHint == nil || *unknown.ReadOnlyHint {
		t.Fatalf("unknown annotation = %#v", unknown)
	}

	rescan := mcpToolAnnotations("rescan_media")
	if rescan.DestructiveHint == nil || *rescan.DestructiveHint || rescan.ReadOnlyHint == nil || *rescan.ReadOnlyHint {
		t.Fatalf("rescan annotation = %#v, want non-destructive proposal", rescan)
	}
	localRead := mcpToolAnnotations("list_my_requests")
	if localRead.OpenWorldHint == nil || *localRead.OpenWorldHint {
		t.Fatalf("local request-list annotation = %#v, want closed-world hint", localRead)
	}
}

func toolNames(tools []mcplib.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}
