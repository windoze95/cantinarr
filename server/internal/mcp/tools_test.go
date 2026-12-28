package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/tmdb"
)

func TestRequestMediaSchemaOffersQualityProfileChoiceOnlyOnRequest(t *testing.T) {
	requestTool := findToolDefinition("request_media")
	if requestTool == nil {
		t.Fatal("request_media definition not found")
	}
	requestProperties, ok := requestTool.InputSchema["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("request_media properties = %#v", requestTool.InputSchema["properties"])
	}
	if _, ok := requestProperties["quality_profile_id"]; !ok {
		t.Fatal("request_media schema is missing quality_profile_id")
	}

	recommendationTool := findToolDefinition("get_recommendations")
	if recommendationTool == nil {
		t.Fatal("get_recommendations definition not found")
	}
	recommendationProperties, ok := recommendationTool.InputSchema["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("get_recommendations properties = %#v", recommendationTool.InputSchema["properties"])
	}
	if _, ok := recommendationProperties["quality_profile_id"]; ok {
		t.Fatal("get_recommendations schema unexpectedly exposes quality_profile_id")
	}

	optionsTool := findToolDefinition("get_request_options")
	if optionsTool == nil {
		t.Fatal("get_request_options definition not found")
	}
	if optionsTool.RequiredPermission() != auth.PermissionMediaRequest {
		t.Fatalf("get_request_options permission = %q", optionsTool.RequiredPermission())
	}
}

// The per-request library selection (HD/4K splits) is offered on exactly the
// three request-flow tools, as an OPTIONAL property.
func TestRequestFlowToolsOfferOptionalInstanceID(t *testing.T) {
	for _, name := range []string{"request_media", "get_request_options", "check_request_status"} {
		tool := findToolDefinition(name)
		if tool == nil {
			t.Fatalf("%s definition not found", name)
		}
		properties, ok := tool.InputSchema["properties"].(map[string]interface{})
		if !ok {
			t.Fatalf("%s properties = %#v", name, tool.InputSchema["properties"])
		}
		if _, ok := properties["instance_id"]; !ok {
			t.Fatalf("%s schema is missing instance_id", name)
		}
		required, _ := tool.InputSchema["required"].([]string)
		for _, field := range required {
			if field == "instance_id" {
				t.Fatalf("%s must not require instance_id (omitting it means the default library)", name)
			}
		}
	}
}

// Every arr tool accepts an OPTIONAL instance_id so the assistant can target
// any library on a multi-library server, not just the global default. The
// remediation runner's callCtx.InstanceID still overrides it (the
// get_service_config precedence rule), which execution tests pin.
func TestArrToolsOfferOptionalInstanceID(t *testing.T) {
	for _, name := range []string{
		"get_queue", "get_calendar", "get_library", "get_history",
		"trigger_search", "search_releases", "grab_release",
		"remove_queue_item", "get_disk_space", "get_arr_health",
		"get_episode_timeline", "get_media_file_details", "get_service_config",
		"get_book_timeline", "get_album_timeline", "diagnose_queue", "get_manual_import_candidates",
		"execute_manual_import", "remediate_queue_item", "rescan_media",
	} {
		tool := findToolDefinition(name)
		if tool == nil {
			t.Fatalf("%s definition not found", name)
		}
		properties, ok := tool.InputSchema["properties"].(map[string]interface{})
		if !ok {
			t.Fatalf("%s properties = %#v", name, tool.InputSchema["properties"])
		}
		if _, ok := properties["instance_id"]; !ok {
			t.Fatalf("%s schema is missing instance_id", name)
		}
		required, _ := tool.InputSchema["required"].([]string)
		for _, field := range required {
			if field == "instance_id" {
				t.Fatalf("%s must not require instance_id (omitting it means the default library)", name)
			}
		}
	}
}

// The schema is the contract a model reads. Every queue/library tool whose
// implementation carries a music arm has to SAY so in its media_type enum, and
// the ids that scope a music call have to be declared where their book
// siblings are — the music module first shipped with the implementations in
// place and the enums still stopping at "book", which left every album fix
// unreachable from any MCP client.
func TestArrToolSchemasAdmitMusic(t *testing.T) {
	enumOf := func(t *testing.T, name, property string) []string {
		t.Helper()
		tool := findToolDefinition(name)
		if tool == nil {
			t.Fatalf("%s definition not found", name)
		}
		properties, _ := tool.InputSchema["properties"].(map[string]interface{})
		field, _ := properties[property].(map[string]interface{})
		values, _ := field["enum"].([]string)
		return values
	}
	has := func(values []string, want string) bool {
		for _, v := range values {
			if v == want {
				return true
			}
		}
		return false
	}
	for _, name := range []string{
		"get_queue", "get_calendar", "get_library", "get_history", "get_arr_health",
		"trigger_search", "search_releases", "grab_release", "remove_queue_item",
		"diagnose_queue", "get_manual_import_candidates", "execute_manual_import",
		"remediate_queue_item", "rescan_media",
	} {
		if values := enumOf(t, name, "media_type"); !has(values, "music") {
			t.Fatalf("%s media_type enum = %v, want music", name, values)
		}
	}
	if values := enumOf(t, "get_service_config", "service"); !has(values, "lidarr") {
		t.Fatalf("get_service_config service enum = %v, want lidarr", values)
	}
	if values := enumOf(t, "get_media_file_details", "media_type"); !has(values, "music") {
		t.Fatalf("get_media_file_details media_type enum = %v, want music", values)
	}
	for name, ids := range map[string][]string{
		"get_library":            {"artist_id", "album_id"},
		"trigger_search":         {"artist_id", "album_id"},
		"search_releases":        {"album_id"},
		"grab_release":           {"album_id"},
		"rescan_media":           {"artist_id"},
		"get_media_file_details": {"album_id"},
	} {
		properties, _ := findToolDefinition(name).InputSchema["properties"].(map[string]interface{})
		for _, id := range ids {
			if _, ok := properties[id]; !ok {
				t.Fatalf("%s schema is missing %s", name, id)
			}
		}
	}
	branches, _ := findToolDefinition("grab_release").InputSchema["oneOf"].([]interface{})
	musicBranch := false
	for _, branch := range branches {
		b, _ := branch.(map[string]interface{})
		props, _ := b["properties"].(map[string]interface{})
		mt, _ := props["media_type"].(map[string]interface{})
		required, _ := b["required"].([]string)
		if mt["const"] == "music" && len(required) == 1 && required[0] == "album_id" {
			musicBranch = true
		}
	}
	if !musicBranch {
		t.Fatalf("grab_release oneOf has no music branch requiring album_id: %#v", branches)
	}
}

func TestDisplayMediaMismatch(t *testing.T) {
	if got := displayMediaMismatch("Toy Story 5", "2026", "Toy Story 5", "2026"); got != "" {
		t.Fatalf("matching item rejected: %s", got)
	}
	if got := displayMediaMismatch("I Will Find You", "2026", "Kaliveedu", "1996"); got == "" {
		t.Fatal("mismatched title was not rejected")
	}
	if got := displayMediaMismatch("Toy Story 5", "2026", "Toy Story 5", "1995"); got == "" {
		t.Fatal("mismatched year was not rejected")
	}
}

func TestFormatSearchResultsIncludesMediaType(t *testing.T) {
	text := formatSearchResults([]tmdb.SearchResult{
		{
			ID:          123,
			Title:       "Example",
			ReleaseDate: "2026-01-01",
			MediaType:   "movie",
		},
	}, 10)

	if !strings.Contains(text, "[media_type: movie]") {
		t.Fatalf("formatted result missing media_type: %s", text)
	}
}

func TestFormatMovieCollectionResultsIncludesPartsAndCount(t *testing.T) {
	text := formatMovieCollectionResults([]tmdb.MovieCollection{
		{
			ID:   10,
			Name: "Minions Collection",
			Parts: []tmdb.SearchResult{
				{
					ID:          1,
					Title:       "Minions",
					ReleaseDate: "2015-06-17",
				},
				{
					ID:          2,
					Title:       "Minions: The Rise of Gru",
					ReleaseDate: "2022-06-29",
				},
				{
					ID:          3,
					Title:       "Minions & Monsters",
					ReleaseDate: "2026-07-01",
				},
			},
		},
	}, 10)

	for _, want := range []string{
		"Minions Collection [collection ID: 10] - 3 movie(s)",
		"Minions (2015) [TMDB ID: 1] [media_type: movie]",
		"Minions: The Rise of Gru (2022) [TMDB ID: 2] [media_type: movie]",
		"Minions & Monsters (2026) [TMDB ID: 3] [media_type: movie]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("formatted collection missing %q:\n%s", want, text)
		}
	}
}

func TestResolveDisplayMediaSearchResultUsesExactTitleAndYear(t *testing.T) {
	got, err := resolveDisplayMediaSearchResult(
		func(query string) ([]tmdb.SearchResult, error) {
			if query != "Minions: The Rise of Gru" {
				t.Fatalf("query = %q", query)
			}
			return []tmdb.SearchResult{
				{
					ID:          1,
					Title:       "Minions",
					ReleaseDate: "2015-06-17",
				},
				{
					ID:          2,
					Title:       "Minions: The Rise of Gru",
					ReleaseDate: "2022-06-29",
				},
			}, nil
		},
		"Minions: The Rise of Gru",
		"2022",
	)
	if err != nil {
		t.Fatalf("resolve returned error: %v", err)
	}
	if got.ID != 2 {
		t.Fatalf("resolved ID = %d, want 2", got.ID)
	}
}

func TestResolveDisplayMediaSearchResultRejectsWrongYear(t *testing.T) {
	_, err := resolveDisplayMediaSearchResult(
		func(query string) ([]tmdb.SearchResult, error) {
			return []tmdb.SearchResult{
				{
					ID:          1,
					Title:       "Despicable Me",
					ReleaseDate: "2010-07-08",
				},
			}, nil
		},
		"Despicable Me",
		"2024",
	)
	if err == nil {
		t.Fatal("wrong year was not rejected")
	}
}

// browse_titles has no "all": TMDB has no combined discover endpoint, and a
// model that sends it is corrected by the executor rather than guessed at.
func TestBrowseTitlesSchemaIsMovieOrTV(t *testing.T) {
	var def *Tool
	for i := range toolDefinitions {
		if toolDefinitions[i].Name == "browse_titles" {
			def = &toolDefinitions[i]
		}
	}
	if def == nil {
		t.Fatal("browse_titles is not registered")
	}
	props := def.InputSchema["properties"].(map[string]interface{})
	mediaType := props["media_type"].(map[string]interface{})
	if got := mediaType["enum"].([]string); len(got) != 2 || got[0] != "movie" || got[1] != "tv" {
		t.Errorf("media_type enum = %v, want exactly movie, tv", got)
	}
	if got := def.InputSchema["required"].([]string); len(got) != 1 || got[0] != "media_type" {
		t.Errorf("required = %v, want exactly media_type", got)
	}
	if def.Permission != auth.PermissionMediaDiscover || def.AdminOnly || def.InAppChatOnly {
		t.Errorf("browse_titles gating = %+v, want a plain discover tool", *def)
	}
}

func TestToolDefinitionsDeclarePermissions(t *testing.T) {
	for _, tool := range toolDefinitions {
		if tool.RequiredPermission() == "" {
			t.Fatalf("tool %q does not declare an RBAC permission", tool.Name)
		}
	}
}

// MCP-013: Requesters neither enumerate nor execute admin-only tools.
func TestToolRBACMatrixCoversEveryDefinition(t *testing.T) {
	server := NewToolServer(nil, nil, nil, nil)
	listedByRole := map[string]map[string]bool{}
	for _, role := range []string{auth.RoleAdmin, auth.RoleUser, "unknown"} {
		listedByRole[role] = make(map[string]bool)
		for _, tool := range server.GetToolsForRole(role) {
			if listedByRole[role][tool.Name] {
				t.Fatalf("role %q received duplicate tool %q", role, tool.Name)
			}
			listedByRole[role][tool.Name] = true
		}
	}

	seen := make(map[string]bool, len(toolDefinitions))
	for _, tool := range toolDefinitions {
		if seen[tool.Name] {
			t.Fatalf("duplicate tool definition %q", tool.Name)
		}
		seen[tool.Name] = true

		for _, role := range []string{auth.RoleAdmin, auth.RoleUser, "unknown"} {
			want := auth.HasPermission(role, tool.RequiredPermission())
			wantListed := want && !tool.DecisionOnly
			if got := listedByRole[role][tool.Name]; got != wantListed {
				t.Errorf("role %q listed tool %q = %t, want %t for permission %q", role, tool.Name, got, wantListed, tool.RequiredPermission())
			}
			if want {
				continue
			}

			result, err := server.ExecuteTool(
				context.Background(),
				tool.Name,
				json.RawMessage(`{}`),
				CallContext{Role: role, TrustedInternal: true},
			)
			if err != nil {
				t.Errorf("role %q denied tool %q with error: %v", role, tool.Name, err)
				continue
			}
			if result == nil || result.Text != "This action is not permitted for your role." {
				t.Errorf("role %q tool %q denial = %#v", role, tool.Name, result)
			}
		}
	}

	if len(listedByRole[auth.RoleAdmin]) != len(toolDefinitions)-1 {
		t.Fatalf("admin tool count = %d, want %d callable definitions", len(listedByRole[auth.RoleAdmin]), len(toolDefinitions)-1)
	}
	if len(listedByRole["unknown"]) != 0 {
		t.Fatalf("unknown role received %d tools", len(listedByRole["unknown"]))
	}
	for _, tool := range AgentTools() {
		if tool.RequiredPermission() != auth.PermissionRemediationManage {
			t.Errorf("agent-only tool %q permission = %q", tool.Name, tool.RequiredPermission())
		}
		if seen[tool.Name] || hasTool(server.GetToolsForRole(auth.RoleAdmin), tool.Name) || hasTool(server.GetToolsForRole(auth.RoleUser), tool.Name) {
			t.Errorf("agent-only tool %q leaked into interactive chat tools", tool.Name)
		}
	}
}

// MCP-013: Requester tool enumeration excludes operational admin tools.
func TestGetToolsForRoleFiltersOperationalTools(t *testing.T) {
	server := NewToolServer(nil, nil, nil, nil)
	userTools := server.GetToolsForRole(auth.RoleUser)

	if !hasTool(userTools, "search_movies") {
		t.Fatal("user tools should include media discovery")
	}
	if !hasTool(userTools, "search_movie_collections") {
		t.Fatal("user tools should include movie collection discovery")
	}
	if !hasTool(userTools, "browse_titles") {
		t.Fatal("user tools should include catalog browsing")
	}
	if hasTool(userTools, "get_queue") {
		t.Fatal("user tools should not include operational queue access")
	}

	adminTools := server.GetToolsForRole(auth.RoleAdmin)
	if !hasTool(adminTools, "get_queue") {
		t.Fatal("admin tools should include operational queue access")
	}
}

// MCP-013: A known admin tool name remains denied server-side to requesters.
func TestExecuteToolDeniesRoleBeforeRunningTool(t *testing.T) {
	server := NewToolServer(nil, nil, nil, nil)

	result, err := server.ExecuteTool(
		context.Background(),
		"get_queue",
		json.RawMessage(`{}`),
		CallContext{Role: auth.RoleUser, TrustedInternal: true},
	)
	if err != nil {
		t.Fatalf("ExecuteTool returned error: %v", err)
	}
	if result == nil || result.Text != "This action is not permitted for your role." {
		t.Fatalf("unexpected result: %#v", result)
	}
}

// AUTH-027: Tool execution uses the actor's current role, not a stale snapshot.
func TestExecuteToolReauthorizesAgainstCurrentRole(t *testing.T) {
	server := NewToolServer(nil, nil, nil, nil)
	var observed CallContext
	server.SetCallAuthorizer(func(_ context.Context, callCtx CallContext) (string, error) {
		observed = callCtx
		return auth.RoleUser, nil
	})

	result, err := server.ExecuteTool(
		context.Background(),
		"get_queue",
		json.RawMessage(`{}`),
		CallContext{
			UserID:          42,
			Role:            auth.RoleAdmin, // stale role from the start of the turn
			DeviceID:        "device-42",
			RequireSharedAI: true,
			Reauthorize:     true,
		},
	)
	if err != nil {
		t.Fatalf("ExecuteTool returned error: %v", err)
	}
	if observed.UserID != 42 || observed.Role != auth.RoleAdmin || observed.DeviceID != "device-42" || !observed.RequireSharedAI {
		t.Fatalf("authorizer context = %#v", observed)
	}
	if result == nil || result.Text != "This action is not permitted for your role." {
		t.Fatalf("demoted actor result = %#v", result)
	}
}

// AUTH-027: Missing or revoked dispatch authorization fails closed.
func TestExecuteToolReauthorizationFailsClosed(t *testing.T) {
	tests := []struct {
		name       string
		authorizer CallAuthorizer
	}{
		{name: "missing authorizer"},
		{
			name: "revoked authorization",
			authorizer: func(context.Context, CallContext) (string, error) {
				return "", errors.New("revoked")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewToolServer(nil, nil, nil, nil)
			if tt.authorizer != nil {
				server.SetCallAuthorizer(tt.authorizer)
			}
			result, err := server.ExecuteTool(
				context.Background(),
				"search_movies",
				json.RawMessage(`{"query":"example"}`),
				CallContext{UserID: 1, Role: auth.RoleAdmin, DeviceID: "device", Reauthorize: true},
			)
			if !errors.Is(err, ErrToolAuthorization) {
				t.Fatalf("ExecuteTool error = %v, want ErrToolAuthorization", err)
			}
			if result != nil {
				t.Fatalf("reauthorization denial returned result %#v", result)
			}
		})
	}
}

func TestExecuteToolReauthorizesByDefaultAndRestrictsTrustedBypass(t *testing.T) {
	t.Run("omitted interactive marker still fails closed", func(t *testing.T) {
		server := NewToolServer(nil, nil, nil, nil)
		result, err := server.ExecuteTool(
			context.Background(),
			"search_movies",
			json.RawMessage(`{"query":"example"}`),
			CallContext{UserID: 7, Role: auth.RoleUser, DeviceID: "device-7"},
		)
		if !errors.Is(err, ErrToolAuthorization) || result != nil {
			t.Fatalf("default authorization result=%#v error=%v", result, err)
		}
	})

	t.Run("trusted bypass rejects user identity", func(t *testing.T) {
		server := NewToolServer(nil, nil, nil, nil)
		result, err := server.ExecuteTool(
			context.Background(),
			"search_movies",
			json.RawMessage(`{"query":"example"}`),
			CallContext{UserID: 7, Role: auth.RoleAdmin, TrustedInternal: true},
		)
		if !errors.Is(err, ErrToolAuthorization) || result != nil {
			t.Fatalf("invalid trusted identity result=%#v error=%v", result, err)
		}
	})
}

func TestSanitizeToolResultScrubsTextErrorsAndStructuredData(t *testing.T) {
	result := &ToolResult{
		Text: `arr failed: {"downloadUrl":"https://indexer.invalid/get?apiKey=text-secret&id=4"}`,
		StructuredData: map[string]any{
			"nested": map[string]any{
				"authorization": "Bearer structured-secret",
				"detail":        "kept",
			},
		},
	}
	if dropped := sanitizeToolResult(result); dropped {
		t.Fatal("JSON-compatible structured output was dropped")
	}
	encoded, err := json.Marshal(result.StructuredData)
	if err != nil {
		t.Fatal(err)
	}
	combined := result.Text + string(encoded)
	for _, secret := range []string{"text-secret", "structured-secret"} {
		if strings.Contains(combined, secret) {
			t.Fatalf("tool boundary leaked %q: %s", secret, combined)
		}
	}
	if !strings.Contains(combined, "id=4") || !strings.Contains(combined, "kept") {
		t.Fatalf("tool boundary removed useful diagnosis: %s", combined)
	}
}

func TestToolDebugMetadataContainsNoPayload(t *testing.T) {
	secret := "must-never-appear-in-tool-debug"
	result := &ToolResult{Text: "Authorization: Bearer " + secret, StructuredData: []any{"token=" + secret}}
	sanitizeToolResult(result)
	metadata := toolResultMetadata(result, false)
	if strings.Contains(metadata, secret) || strings.Contains(metadata, "Authorization") || strings.Contains(metadata, "REDACTED") {
		t.Fatalf("debug metadata contained payload data: %s", metadata)
	}
	for _, want := range []string{"text_bytes=", "structured_present=true"} {
		if !strings.Contains(metadata, want) {
			t.Errorf("debug metadata missing %q: %s", want, metadata)
		}
	}
	if got := safeToolLogName("unknown?apiKey=" + secret); got != "<unknown>" {
		t.Fatalf("unknown tool log name = %q", got)
	}
}

func hasTool(tools []Tool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
