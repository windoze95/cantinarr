package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

const (
	maxProfilePreviewDiffBytes      = 20 << 10
	maxProfileSettingsSnapshotBytes = 4 << 20
)

var (
	errProfilePreviewStale  = errors.New("the quality profile preview is stale")
	errProfileTargetChanged = errors.New("the selected arr instance changed since preview")
)

var arrProfileToolDefinitions = []Tool{
	{
		Name:        "preview_profile_change",
		Permission:  auth.PermissionInstancesManage,
		Description: "Prepare a quality-profile update for one arr instance. Parks a preview for an authenticated decision in Cantinarr; never writes. Admin only",
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]interface{}{
				"service": map[string]interface{}{
					"type": "string", "enum": []string{"radarr", "sonarr", "chaptarr", "lidarr"},
				},
				"instance_id": map[string]interface{}{
					"type": "string", "description": "Instance ID from list_arr_instances (default: the service's current default instance)",
				},
				"profile_id": map[string]interface{}{
					"type": "integer", "minimum": 1,
				},
				"changes": profileChangesInputSchema(),
			},
			"required": []string{"service", "profile_id", "changes"},
		},
	},
	{
		Name:          "apply_profile_change",
		Permission:    auth.PermissionInstancesManage,
		InAppChatOnly: true,
		DecisionOnly:  true,
		Description:   "Allow approved AI quality-profile proposals to be applied from Cantinarr. This setting does not enable model execution.",
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]interface{}{
				"change_reference": map[string]interface{}{
					"type": "string",
				},
			},
			"required": []string{"change_reference"},
		},
	},
}

func profileChangesInputSchema() map[string]interface{} {
	int32Schema := func() map[string]interface{} {
		return map[string]interface{}{"type": "integer", "minimum": -2147483648, "maximum": 2147483647}
	}
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"minProperties":        1,
		"properties": map[string]interface{}{
			"upgrade_allowed":          map[string]interface{}{"type": "boolean"},
			"quality_cutoff_id":        map[string]interface{}{"type": "integer", "minimum": 0},
			"min_format_score":         int32Schema(),
			"cutoff_format_score":      int32Schema(),
			"min_upgrade_format_score": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 2147483647},
			"custom_format_scores": map[string]interface{}{
				"type": "array", "maxItems": maxProfileFormatScoreChanges,
				"items": map[string]interface{}{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]interface{}{
						"format_name": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": maxCustomFormatNameBytes},
						"score":       int32Schema(),
					},
					"required": []string{"format_name", "score"},
				},
			},
			"language_name": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": maxCustomFormatNameBytes},
		},
	}
}

type previewProfileChangeParams struct {
	Service    string              `json:"service"`
	InstanceID string              `json:"instance_id"`
	ProfileID  int                 `json:"profile_id"`
	Changes    profileChangesInput `json:"changes"`
}

type profileSettingsSnapshot struct {
	ProfileRaw       json.RawMessage
	ProfileName      string
	CustomFormats    []json.RawMessage
	Languages        []json.RawMessage
	HasLanguages     bool
	ProfileHash      [32]byte
	CustomFormatHash [32]byte
	LanguageHash     [32]byte
}

func (s *ToolServer) previewProfileChange(ctx context.Context, input json.RawMessage, callCtx CallContext) (*ToolResult, error) {
	var params previewProfileChangeParams
	if err := decodeStrictToolInput(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if !canProposeAIAction(callCtx) {
		return nil, ErrToolAuthorization
	}
	if s.profileProposals == nil {
		return nil, fmt.Errorf("profile change proposals are unavailable")
	}
	if !s.IsToolEnabled("apply_profile_change") {
		return &ToolResult{Text: "AI profile changes are disabled in Settings > AI Tools."}, nil
	}
	if params.ProfileID <= 0 {
		return nil, fmt.Errorf("profile_id must be positive")
	}

	_, resolvedID, _, refusal := s.settingsTargetFor(params.Service, params.InstanceID)
	if refusal != "" {
		return &ToolResult{Text: refusal}, nil
	}

	var (
		mutator qualityProfileMutator
		label   string
		binding instance.ArrSettingsFingerprint
		unlock  func()
		err     error
	)
	for attempts := 0; attempts < 3; attempts++ {
		unlock, err = s.lockArrSettingsMutation(ctx, params.Service, resolvedID)
		if err != nil {
			return nil, err
		}
		callCtx, err = s.authorizeCall(ctx, callCtx)
		if err != nil {
			unlock()
			return nil, err
		}
		if !s.IsToolEnabled("preview_profile_change") {
			unlock()
			return &ToolResult{Text: "This tool is disabled by the administrator."}, nil
		}
		if !auth.HasPermission(callCtx.Role, auth.PermissionInstancesManage) {
			unlock()
			return nil, ErrToolAuthorization
		}

		reader, freshID, freshLabel, freshBinding, freshRefusal := s.freshSettingsTargetFor(params.Service, params.InstanceID)
		if freshRefusal != "" {
			unlock()
			return &ToolResult{Text: freshRefusal}, nil
		}
		if freshID != resolvedID {
			unlock()
			resolvedID = freshID
			continue
		}
		var ok bool
		mutator, ok = reader.(qualityProfileMutator)
		if !ok {
			unlock()
			return &ToolResult{Text: arrServiceLabel(params.Service) + " quality-profile writes are not available on this server build."}, nil
		}
		label, binding = freshLabel, freshBinding
		break
	}
	if unlock == nil || mutator == nil {
		return &ToolResult{Text: "The default instance changed repeatedly while this preview was queued. Retry with an explicit instance_id."}, nil
	}
	defer unlock()

	snapshot, err := loadProfileSettingsSnapshot(ctx, mutator, params.ProfileID, false)
	if err != nil {
		if isCustomFormatsNotFound(err) {
			return &ToolResult{Text: customFormatsUnavailableText(params.Service, label)}, nil
		}
		return nil, err
	}
	needLanguages, err := profileChangeNeedsLanguageCatalog(params.Service, snapshot.CustomFormats, params.Changes)
	if err != nil {
		return nil, err
	}
	if needLanguages {
		if err := loadProfileSnapshotLanguages(ctx, mutator, &snapshot); err != nil {
			return nil, err
		}
	}
	plan, desiredBody, diff, profileName, err := resolveProfileChangePlan(params.Service, snapshot.ProfileRaw, snapshot.CustomFormats, snapshot.Languages, params.Changes)
	if err != nil {
		return nil, err
	}
	desiredHash, err := canonicalProfileJSONHash(desiredBody)
	if err != nil {
		return nil, fmt.Errorf("hash proposed quality profile: %w", err)
	}
	if profilePreviewDiffSize(diff) > maxProfilePreviewDiffBytes {
		return nil, fmt.Errorf("the complete preview is too large; split this change into smaller previews")
	}
	instanceName := s.arrInstanceName(params.Service, resolvedID)
	if instanceName == "" || secrets.RedactText(instanceName) != instanceName ||
		secrets.RedactText(profileName) != profileName {
		return nil, fmt.Errorf("the library or profile name cannot be shown safely")
	}
	for _, line := range diff {
		if secrets.RedactText(line) != line {
			return nil, fmt.Errorf("the complete profile change cannot be shown safely")
		}
	}
	parked, err := s.profileProposals.park(newProfileProposal{
		Origin:           callCtx.Origin,
		RequireSharedAI:  callCtx.RequireSharedAI,
		ProposedBy:       callCtx.UserID,
		ProposerDeviceID: callCtx.DeviceID,
		SourceClient:     s.proposalSourceClient(callCtx),
		Service:          params.Service,
		InstanceID:       resolvedID,
		InstanceName:     instanceName,
		ProfileID:        params.ProfileID,
		ProfileName:      profileName,
		Plan:             plan,
		Diff:             diff,
		ProfileHash:      snapshot.ProfileHash,
		DesiredHash:      desiredHash,
		CustomFormatHash: snapshot.CustomFormatHash,
		LanguageHash:     snapshot.LanguageHash,
		HasLanguageHash:  needLanguages,
		InstanceBinding:  binding,
	})
	if err != nil {
		return nil, err
	}
	if parked.delegatedProfile() {
		s.notifyProfileProposalParked(parked)
	} else {
		s.notifyOwnProposal(parked, profileChangePendingEvent)
	}
	return &ToolResult{Text: renderProfileProposalParked(parked, label), PendingApproval: parked.ID}, nil
}

func loadProfileSettingsSnapshot(ctx context.Context, mutator qualityProfileMutator, profileID int, includeLanguages bool) (profileSettingsSnapshot, error) {
	profiles, err := mutator.GetQualityProfilesRawContext(ctx)
	if err != nil {
		return profileSettingsSnapshot{}, err
	}
	profileRaw, profileName, err := uniqueRawProfileByID(profiles, profileID)
	if err != nil {
		return profileSettingsSnapshot{}, err
	}
	formats, err := mutator.GetCustomFormatsRawContext(ctx)
	if err != nil {
		return profileSettingsSnapshot{}, err
	}
	if len(profileRaw) > maxProfileSettingsSnapshotBytes || rawMessagesSize(formats) > maxProfileSettingsSnapshotBytes {
		return profileSettingsSnapshot{}, fmt.Errorf("the quality profile or custom-format collection exceeds the safe mutation size limit")
	}
	if _, _, err := decodeCustomFormatMutationInfos(formats); err != nil {
		return profileSettingsSnapshot{}, err
	}
	if _, _, err := decodeMutableProfile(profileRaw); err != nil {
		return profileSettingsSnapshot{}, err
	}
	snapshot := profileSettingsSnapshot{
		ProfileRaw:    append(json.RawMessage(nil), profileRaw...),
		ProfileName:   profileName,
		CustomFormats: cloneRawMessages(formats),
	}
	snapshot.ProfileHash, err = canonicalProfileJSONHash(profileRaw)
	if err != nil {
		return profileSettingsSnapshot{}, fmt.Errorf("hash quality profile: %w", err)
	}
	snapshot.CustomFormatHash, err = canonicalJSONCollectionHash(formats)
	if err != nil {
		return profileSettingsSnapshot{}, fmt.Errorf("hash custom formats: %w", err)
	}
	if includeLanguages {
		if err := loadProfileSnapshotLanguages(ctx, mutator, &snapshot); err != nil {
			return profileSettingsSnapshot{}, err
		}
	}
	return snapshot, nil
}

func profileChangeNeedsLanguageCatalog(service string, formats []json.RawMessage, changes profileChangesInput) (bool, error) {
	if service == "radarr" && changes.LanguageName != nil {
		return true, nil
	}
	if (service != "radarr" && service != "sonarr") || len(changes.CustomFormatScores) == 0 {
		return false, nil
	}

	requestedNames := make(map[string]struct{}, len(changes.CustomFormatScores))
	for _, change := range changes.CustomFormatScores {
		requestedNames[change.FormatName] = struct{}{}
	}
	decoded, _, err := decodeCustomFormatMutationInfos(formats)
	if err != nil {
		return false, err
	}
	for _, format := range decoded {
		if format.LanguageSpecification {
			if _, requested := requestedNames[format.Name]; requested {
				return true, nil
			}
		}
	}
	return false, nil
}

func loadProfileSnapshotLanguages(ctx context.Context, mutator qualityProfileMutator, snapshot *profileSettingsSnapshot) error {
	languageReader, ok := mutator.(arrLanguageReader)
	if !ok {
		return fmt.Errorf("the selected service cannot read a live language catalog")
	}
	languages, err := languageReader.GetLanguagesRawContext(ctx)
	if err != nil {
		return err
	}
	if rawMessagesSize(languages) > maxProfileSettingsSnapshotBytes {
		return fmt.Errorf("the language catalog exceeds the safe mutation size limit")
	}
	if _, err := resolveProfileLanguageCatalog(languages); err != nil {
		return err
	}
	languageHash, err := canonicalLanguageCollectionHash(languages)
	if err != nil {
		return fmt.Errorf("hash languages: %w", err)
	}
	snapshot.Languages = cloneRawMessages(languages)
	snapshot.HasLanguages = true
	snapshot.LanguageHash = languageHash
	return nil
}

func (snapshot profileSettingsSnapshot) matches(proposal profileChangeProposal) bool {
	return snapshot.ProfileHash == proposal.ProfileHash &&
		snapshot.CustomFormatHash == proposal.CustomFormatHash &&
		(!proposal.HasLanguageHash || snapshot.LanguageHash == proposal.LanguageHash)
}

func verifyPreviewedProfileBody(proposal profileChangeProposal, body json.RawMessage, diff []string) error {
	hash, err := canonicalProfileJSONHash(body)
	if err != nil || hash != proposal.DesiredProfileHash || !slices.Equal(diff, proposal.Diff) {
		return errProfilePreviewStale
	}
	return nil
}

func resolveProfileLanguageCatalog(raws []json.RawMessage) ([]resolvedProfileLanguage, error) {
	languages := make([]resolvedProfileLanguage, 0, len(raws))
	seenIDs := make(map[int]struct{}, len(raws))
	seenNames := make(map[string]struct{}, len(raws))
	for _, raw := range raws {
		var language arrIDName
		if err := json.Unmarshal(raw, &language); err != nil || strings.TrimSpace(language.Name) == "" || len(language.Name) > maxCustomFormatNameBytes {
			return nil, fmt.Errorf("the arr service returned a language with an unreadable id or name")
		}
		if _, duplicate := seenIDs[language.ID]; duplicate {
			return nil, fmt.Errorf("the arr service returned duplicate language id %d", language.ID)
		}
		if _, duplicate := seenNames[language.Name]; duplicate {
			return nil, fmt.Errorf("the arr service returned duplicate language name %q", language.Name)
		}
		seenIDs[language.ID] = struct{}{}
		seenNames[language.Name] = struct{}{}
		languages = append(languages, resolvedProfileLanguage{ID: language.ID, Name: language.Name})
	}
	return languages, nil
}

func decodeStrictToolInput(input json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing JSON value")
	}
	return nil
}

func cloneRawMessages(values []json.RawMessage) []json.RawMessage {
	cloned := make([]json.RawMessage, len(values))
	for i := range values {
		cloned[i] = append(json.RawMessage(nil), values[i]...)
	}
	return cloned
}

func rawMessagesSize(values []json.RawMessage) int {
	total := 0
	for _, value := range values {
		if len(value) > maxProfileSettingsSnapshotBytes-total {
			return maxProfileSettingsSnapshotBytes + 1
		}
		total += len(value)
	}
	return total
}

func profilePreviewDiffSize(diff []string) int {
	total := 0
	for _, line := range diff {
		total += len(line) + 4
	}
	return total
}

func renderProfileProposalParked(p storedProfileProposal, label string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Proposal #%d parked for admin approval.\nExpires: %s\nTarget: %s quality profile %d (%q)\n\nProposed changes:\n", p.ID, p.ExpiresAt, label, p.ProfileID, p.ProfileName)
	for _, line := range p.Diff {
		fmt.Fprintf(&out, "- %s\n", line)
	}
	out.WriteString("\nNothing was written. Review and approve or reject in Cantinarr (Settings > Profile approvals). If the live settings change, prepare a new proposal. This tool session cannot approve it.")
	return out.String()
}

// profileChangePendingEvent is the NotifyAdmins event type for a parked
// proposal. It must match push.CategoryProfileChangePending; declared here so
// mcp stays decoupled from the push package.
const profileChangePendingEvent = "profile_change_pending"

// notifyProfileProposalParked pages admins about a parked proposal. The
// collapse key is the proposal's target, so a superseding proposal replaces
// the stale notification on-device instead of stacking under it. The
// authoritative pending_count rides along so the app's attention badge can
// apply it without a refetch (the agent_action_pending shape).
func (s *ToolServer) notifyProfileProposalParked(p storedProfileProposal) {
	if s.adminNotifier == nil {
		return
	}
	data := map[string]interface{}{
		"proposal_id":  p.ID,
		"service":      p.Service,
		"instance_id":  p.InstanceID,
		"profile_id":   p.ProfileID,
		"profile_name": p.ProfileName,
	}
	if count, err := s.profileProposals.pendingCount(); err == nil {
		data["pending_count"] = count
	}
	s.adminNotifier.NotifyAdmins(profileChangePendingEvent, data)
}

// profileChangeDecidedEvent tells the other admins' badges to drain after a
// decision (or a supersession/expiry observed by the deciding read). It is
// WS-only by design: the push notifier has no case for it, exactly like
// agent_action_decided — nobody needs a lock-screen alert that work
// disappeared.
const profileChangeDecidedEvent = "profile_change_decided"

func (s *ToolServer) notifyOwnProposal(proposal storedProfileProposal, event string) {
	if s.adminNotifier != nil {
		s.adminNotifier.NotifyUser(proposal.ProposedBy, event, map[string]interface{}{"proposal_id": proposal.ID})
	}
}

func (s *ToolServer) notifyProposalDecision(proposal storedProfileProposal) {
	if proposal.delegatedProfile() {
		s.notifyProfileProposalDecided(proposal.ID)
	} else {
		s.notifyOwnProposal(proposal, profileChangeDecidedEvent)
	}
}

// notifyProfileProposalDecided broadcasts the post-decision pending count.
func (s *ToolServer) notifyProfileProposalDecided(proposalID int64) {
	if s.adminNotifier == nil {
		return
	}
	data := map[string]interface{}{"proposal_id": proposalID}
	if count, err := s.profileProposals.pendingCount(); err == nil {
		data["pending_count"] = count
	}
	s.adminNotifier.NotifyAdmins(profileChangeDecidedEvent, data)
}
