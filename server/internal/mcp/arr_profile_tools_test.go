package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/instance"
)

const profileToolFormats = `[
	{"id":3,"name":"Not English","specifications":[{"name":"Not English","implementation":"LanguageSpecification","negate":true,"required":false,"fields":[{"name":"value","value":1}]}]},
	{"id":4,"name":"x265","specifications":[{"name":"x265","implementation":"ReleaseTitleSpecification","negate":false,"required":false,"fields":[]}]}
]`

type profileToolFakeArr struct {
	mu         sync.Mutex
	profile    json.RawMessage
	formats    json.RawMessage
	languages  json.RawMessage
	putBodies  []json.RawMessage
	rejectNext bool
}

func newProfileToolFakeArr() *profileToolFakeArr {
	return &profileToolFakeArr{
		profile:   json.RawMessage(settingsProfileHD),
		formats:   json.RawMessage(profileToolFormats),
		languages: json.RawMessage(`[{"id":-1,"name":"Any"},{"id":1,"name":"English"}]`),
	}
}

func (fake *profileToolFakeArr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
		_, _ = w.Write(append(append([]byte{'['}, fake.profile...), ']'))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v3/customformat":
		_, _ = w.Write(fake.formats)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v3/language":
		_, _ = w.Write(fake.languages)
	case r.Method == http.MethodPut && r.URL.Path == "/api/v3/qualityprofile/1":
		body, _ := io.ReadAll(r.Body)
		fake.putBodies = append(fake.putBodies, append(json.RawMessage(nil), body...))
		if fake.rejectNext {
			fake.rejectNext = false
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`[{"propertyName":"cutoff","errorMessage":"must be an allowed quality"}]`))
			return
		}
		fake.profile = append(json.RawMessage(nil), body...)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(body)
	default:
		http.NotFound(w, r)
	}
}

func (fake *profileToolFakeArr) putCount() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return len(fake.putBodies)
}

func (fake *profileToolFakeArr) setProfile(raw string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.profile = json.RawMessage(raw)
}

func (fake *profileToolFakeArr) setFormats(raw string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.formats = json.RawMessage(raw)
}

func (fake *profileToolFakeArr) setLanguages(raw string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.languages = json.RawMessage(raw)
}

func (fake *profileToolFakeArr) rejectPut() {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.rejectNext = true
}

func newProfileToolIntegrationServer(t *testing.T, fake *profileToolFakeArr) (*ToolServer, *httptest.Server) {
	t.Helper()
	server, upstream, _, _ := newProfileToolIntegrationServerWithStoreForService(t, fake, "radarr")
	return server, upstream
}

func newProfileToolIntegrationServerWithStore(t *testing.T, fake *profileToolFakeArr) (*ToolServer, *httptest.Server, *instance.Store, *instance.Instance) {
	return newProfileToolIntegrationServerWithStoreForService(t, fake, "radarr")
}

func newProfileToolIntegrationServerWithStoreForService(t *testing.T, fake *profileToolFakeArr, service string) (*ToolServer, *httptest.Server, *instance.Store, *instance.Instance) {
	t.Helper()
	upstream := httptest.NewServer(fake)
	t.Cleanup(upstream.Close)
	inst := &instance.Instance{ServiceType: service, Name: "Main", URL: upstream.URL, APIKey: "profile-secret-key", IsDefault: true}
	server, store := newSettingsToolServerWithStore(t, []*instance.Instance{inst})
	server.SetCallAuthorizer(func(context.Context, CallContext) (string, error) { return auth.RoleAdmin, nil })
	mustExecSQL(t, server.profileProposals.db, `INSERT INTO users (id, username, password_hash, role) VALUES (77, 'profile-author', '', 'admin')`)
	return server, upstream, store, inst
}

func profileToolCallContext(turnID, trustedText string) CallContext {
	return CallContext{
		UserID:            77,
		Role:              auth.RoleAdmin,
		DeviceID:          "device-77",
		Reauthorize:       true,
		Origin:            OriginInteractiveChat,
		TrustedUserText:   trustedText,
		InteractiveTurnID: turnID,
	}
}

func previewX265ProfileChange(t *testing.T, server *ToolServer, turnID string) int64 {
	t.Helper()
	return previewX265ProfileChangeForService(t, server, "radarr", turnID)
}

func previewX265ProfileChangeForService(t *testing.T, server *ToolServer, service, turnID string) int64 {
	t.Helper()
	return previewProfileForTest(t, server, service, turnID, `{"custom_format_scores":[{"format_name":"x265","score":25}]}`, `custom format "x265" [4]: +0 -> +25`)
}

func previewLanguageScoreProfileChange(t *testing.T, server *ToolServer, service, turnID string) int64 {
	t.Helper()
	return previewProfileForTest(t, server, service, turnID, `{"custom_format_scores":[{"format_name":"Not English","score":-9000}]}`, `custom format "Not English" [3]: -10000 -> -9000`)
}

func previewProfileForTest(t *testing.T, server *ToolServer, service, turnID, changes, diff string) int64 {
	t.Helper()
	result, err := server.ExecuteTool(context.Background(), "preview_profile_change", json.RawMessage(`{"service":"`+service+`","profile_id":1,"changes":`+changes+`}`), profileToolCallContext(turnID, "Please change this profile"))
	if err != nil || result.PendingApproval <= 0 || !strings.Contains(result.Text, diff) || !strings.Contains(result.Text, "Nothing was written") {
		t.Fatalf("preview: %+v, %v", result, err)
	}
	return result.PendingApproval
}

func initiatingDecision() CallContext {
	return CallContext{UserID: 77, DeviceID: "device-77", Origin: originCantinarrDecision}
}

func TestInteractiveProfileExactSingleDecision(t *testing.T) {
	fake := newProfileToolFakeArr()
	server, _ := newProfileToolIntegrationServer(t, fake)
	id := previewX265ProfileChange(t, server, "turn-preview")
	for _, caller := range []CallContext{
		profileToolCallContext("turn-preview", "Apply this now"),
		profileToolCallContext("later-turn", "I confirm"),
		externalProfileCallContext(),
		adminApprovalCallContext(),
	} {
		if _, err := server.approveProfileProposal(context.Background(), id, caller); !errors.Is(err, ErrToolAuthorization) {
			t.Fatalf("unauthorized decision: %v", err)
		}
	}
	if fake.putCount() != 0 {
		t.Fatal("preview or unauthorized decision wrote")
	}
	result, err := server.approveProfileProposal(context.Background(), id, initiatingDecision())
	if err != nil || result.Status != profileProposalStatusApplied || result.SettingChangeID == nil || fake.putCount() != 1 {
		t.Fatalf("decision = %+v, %v; PUTs %d", result, err, fake.putCount())
	}
	fake.mu.Lock()
	stored := string(fake.profile)
	fake.mu.Unlock()
	if !strings.Contains(stored, `"score":25`) || !strings.Contains(stored, `"futureField":"round-trip-me"`) {
		t.Fatalf("stored profile lost requested or unknown fields: %s", stored)
	}
	if _, err := server.approveProfileProposal(context.Background(), id, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) || fake.putCount() != 1 {
		t.Fatalf("replay = %v, PUTs %d", err, fake.putCount())
	}
}

func TestInteractiveProfileDriftStopsBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		name, service string
		preview       func(*testing.T, *ToolServer, string) int64
		drift         func(*profileToolFakeArr)
	}{
		{"profile", "radarr", previewX265ProfileChange, func(f *profileToolFakeArr) {
			f.setProfile(strings.Replace(settingsProfileHD, `"cutoffFormatScore":10000`, `"cutoffFormatScore":9999`, 1))
		}},
		{"custom formats", "radarr", previewX265ProfileChange, func(f *profileToolFakeArr) {
			f.setFormats(strings.Replace(profileToolFormats, `"fields":[]`, `"fields":[{"name":"value","value":"x265"}]`, 1))
		}},
		{"language catalog", "radarr", func(t *testing.T, s *ToolServer, turn string) int64 {
			return previewProfileForTest(t, s, "radarr", turn, `{"language_name":"English","custom_format_scores":[{"format_name":"Not English","score":0}]}`, "English")
		}, func(f *profileToolFakeArr) { f.setLanguages(`[{"id":-1,"name":"Any"},{"id":1,"name":"English (US)"}]`) }},
		{"Sonarr language score", "sonarr", func(t *testing.T, s *ToolServer, turn string) int64 {
			return previewLanguageScoreProfileChange(t, s, "sonarr", turn)
		}, func(f *profileToolFakeArr) { f.setLanguages(`[{"id":-1,"name":"Any"},{"id":1,"name":"English (US)"}]`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newProfileToolFakeArr()
			server, _, _, _ := newProfileToolIntegrationServerWithStoreForService(t, fake, tc.service)
			id := tc.preview(t, server, "turn-preview")
			tc.drift(fake)
			if _, err := server.approveProfileProposal(context.Background(), id, initiatingDecision()); !errors.Is(err, errProfileProposalStale) || fake.putCount() != 0 {
				t.Fatalf("stale decision: %v, PUTs %d", err, fake.putCount())
			}
			if _, err := server.approveProfileProposal(context.Background(), id, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) {
				t.Fatalf("stale replay: %v", err)
			}
		})
	}
}

func TestInteractiveProfileFinalAuthorizationAndValidation(t *testing.T) {
	for _, mode := range []string{"revoked", "disabled", "repointed", "upstream rejection"} {
		t.Run(mode, func(t *testing.T) {
			fake := newProfileToolFakeArr()
			server, upstream, store, inst := newProfileToolIntegrationServerWithStore(t, fake)
			id := previewX265ProfileChange(t, server, "turn-preview")
			checks := 0
			server.SetCallAuthorizer(func(context.Context, CallContext) (string, error) {
				checks++
				if checks == 5 {
					switch mode {
					case "revoked":
						return auth.RoleUser, nil
					case "disabled":
						if err := server.SetToolEnabled("apply_profile_change", false); err != nil {
							t.Fatal(err)
						}
					case "repointed":
						inst.APIKey = "rotated-profile-secret-key"
						if err := store.Update(inst); err != nil {
							t.Fatal(err)
						}
					}
				}
				return auth.RoleAdmin, nil
			})
			if mode == "upstream rejection" {
				fake.rejectPut()
			}
			_, err := server.approveProfileProposal(context.Background(), id, initiatingDecision())
			switch mode {
			case "revoked":
				if !errors.Is(err, ErrToolAuthorization) {
					t.Fatal(err)
				}
			case "disabled":
				if !errors.Is(err, errProfileProposalToolDisabled) {
					t.Fatal(err)
				}
			case "repointed":
				if !errors.Is(err, errProfileProposalStale) {
					t.Fatal(err)
				}
			case "upstream rejection":
				if err == nil || !strings.Contains(err.Error(), "cutoff: must be an allowed quality") || strings.Contains(err.Error(), upstream.URL) || strings.Contains(err.Error(), "profile-secret-key") || fake.putCount() != 1 {
					t.Fatalf("validation error: %v; PUTs: %d", err, fake.putCount())
				}
				if _, err := server.approveProfileProposal(context.Background(), id, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) || fake.putCount() != 1 {
					t.Fatalf("validation replay: %v; PUTs: %d", err, fake.putCount())
				}
				return
			}
			if fake.putCount() != 0 {
				t.Fatalf("unexpected profile PUTs: %d", fake.putCount())
			}
		})
	}
}

func TestProfileChangeToolsAreStrictAdminOnlyAndInAppOnly(t *testing.T) {
	server := NewToolServer(nil, nil, nil, nil)
	// preview is externally discoverable — from an external MCP client it
	// parks a proposal instead of arming the same-turn apply. apply stays
	// in-app-only: no external path may ever complete the write itself.
	preview := findToolDefinition("preview_profile_change")
	if preview == nil || preview.Permission != auth.PermissionInstancesManage || preview.InAppChatOnly {
		t.Fatalf("preview_profile_change definition = %#v", preview)
	}
	apply := findToolDefinition("apply_profile_change")
	if apply == nil || apply.Permission != auth.PermissionInstancesManage || !apply.InAppChatOnly {
		t.Fatalf("apply_profile_change definition = %#v", apply)
	}

	server.SetCallAuthorizer(func(context.Context, CallContext) (string, error) { return auth.RoleUser, nil })
	result, err := server.ExecuteTool(context.Background(), "preview_profile_change", json.RawMessage(`{"service":"radarr","profile_id":1,"changes":{"upgrade_allowed":false}}`), profileToolCallContext("turn", "change it"))
	if err != nil || result.Text != "This action is not permitted for your role." {
		t.Fatalf("user role result=%v err=%v", result, err)
	}

	server.SetCallAuthorizer(func(context.Context, CallContext) (string, error) { return auth.RoleAdmin, nil })
	// External preview on a server without the proposal ledger refuses
	// rather than silently dropping the parked change.
	external := profileToolCallContext("turn", "change it")
	external.Origin = OriginExternalMCP
	result, err = server.ExecuteTool(context.Background(), "preview_profile_change", json.RawMessage(`{"service":"radarr","profile_id":1,"changes":{"upgrade_allowed":false}}`), external)
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("external preview without ledger result=%v err=%v", result, err)
	}
	// A provenance-free context (no turn, no trusted text, not external) is
	// still refused outright.
	bare := CallContext{UserID: 77, Role: auth.RoleAdmin, DeviceID: "device-77", Origin: OriginInteractiveChat}
	result, err = server.ExecuteTool(context.Background(), "preview_profile_change", json.RawMessage(`{"service":"radarr","profile_id":1,"changes":{"upgrade_allowed":false}}`), bare)
	if !errors.Is(err, ErrToolAuthorization) {
		t.Fatalf("provenance-free preview result=%v err=%v", result, err)
	}
	// apply refuses external origin no matter what.
	externalApply := profileToolCallContext("turn", "change it")
	externalApply.Origin = OriginExternalMCP
	result, err = server.ExecuteTool(context.Background(), "apply_profile_change", json.RawMessage(`{"change_reference":"`+strings.Repeat("a", 15+43)+`"}`), externalApply)
	if err != nil || !strings.Contains(result.Text, "authenticated decision in Cantinarr") {
		t.Fatalf("external apply result=%v err=%v", result, err)
	}
}
