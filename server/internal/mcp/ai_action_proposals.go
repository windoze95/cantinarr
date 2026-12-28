package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// preparedAIAction is reconstructed from live reads at approval time. Only
// its digest and input selectors are persisted, never the dispatch closure.
type preparedAIAction struct {
	name string
	diff []string
	hash [32]byte
	run  func(context.Context, func() error) (int64, error)
}

func aiActionPlan(name string, diff []string, witness any, run func(context.Context, func() error) (int64, error)) (preparedAIAction, error) {
	for i, line := range diff {
		diff[i] = secrets.RedactText(line)
	}
	name = secrets.RedactText(name)
	if len(diff) == 0 || profilePreviewDiffSize(diff)+len(name) > maxProfilePreviewDiffBytes {
		return preparedAIAction{}, &MutationNotStartedError{Detail: "The complete action preview is too large. Choose a smaller action."}
	}
	raw, err := json.Marshal([]any{name, diff, witness})
	if err != nil {
		return preparedAIAction{}, err
	}
	hash, err := canonicalJSONHash(raw)
	return preparedAIAction{name: name, diff: diff, hash: hash, run: run}, err
}

func (s *ToolServer) proposeAIAction(ctx context.Context, kind string, raw json.RawMessage, call CallContext) (*ToolResult, error) {
	if !canProposeAIAction(call) {
		return nil, ErrToolAuthorization
	}
	if s.profileProposals == nil {
		return nil, errors.New("AI action proposals are unavailable")
	}
	service, requested, err := actionTarget(kind, raw)
	if err != nil {
		return nil, err
	}
	_, id, _, initialBinding, refusal := s.freshSettingsTargetFor(service, requested)
	if refusal != "" {
		return &ToolResult{Text: refusal}, nil
	}
	unlock, err := s.lockArrSettingsMutation(ctx, service, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	checkPermission := func() error {
		current, err := s.authorizeCall(ctx, call)
		if err != nil || !findToolDefinition(kind).AllowedForRole(current.Role) {
			return ErrToolAuthorization
		}
		if !s.IsToolEnabled(kind) {
			return errProfileProposalToolDisabled
		}
		return nil
	}
	if err := checkPermission(); err != nil {
		return nil, err
	}
	reader, _, _, binding, refusal := s.freshSettingsTargetFor(service, id)
	if refusal != "" || binding != initialBinding {
		return nil, errProfileProposalStale
	}
	name := s.arrInstanceName(service, id)
	if name == "" || secrets.RedactText(name) != name {
		return nil, errors.New("the library name cannot be shown safely")
	}
	plan, err := s.prepareAIAction(ctx, reader, kind, raw, call, service, id, name, binding)
	if err != nil {
		return nil, err
	}
	if plan.run == nil {
		return &ToolResult{Text: "The requested settings already match. Nothing was changed."}, nil
	}
	if err := checkPermission(); err != nil {
		return nil, err
	}
	if _, _, _, currentBinding, refusal := s.freshSettingsTargetFor(service, id); refusal != "" || currentBinding != binding {
		return nil, errProfileProposalStale
	}
	parked, err := s.profileProposals.park(newProfileProposal{
		Origin: call.Origin, RequireSharedAI: call.RequireSharedAI,
		ProposedBy: call.UserID, ProposerDeviceID: call.DeviceID, SourceClient: s.proposalSourceClient(call),
		Service: service, InstanceID: id, InstanceName: name, InstanceBinding: binding,
		ActionKind: kind, ActionInput: raw, ProfileName: plan.name, ProfileHash: plan.hash, Diff: plan.diff,
	})
	if err != nil {
		return nil, err
	}
	s.notifyOwnProposal(parked, profileChangePendingEvent)
	return &ToolResult{
		PendingApproval: parked.ID,
		Text: fmt.Sprintf("Proposal #%d is awaiting review in Cantinarr (Settings > Profile approvals). Only the initiating account can decide. Nothing was written.\n%s\n%s",
			parked.ID, parked.InstanceName, strings.Join(parked.Diff, "\n")),
	}, nil
}

func (s *ToolServer) approveAIAction(ctx context.Context, stored storedProfileProposal, call CallContext) (ProfileChangeProposal, error) {
	def := findToolDefinition(stored.ActionKind)
	if def == nil || !def.RequiresApproval {
		return ProfileChangeProposal{}, ErrToolAuthorization
	}
	authorize := func() error {
		if err := s.authorizeProposalDecision(ctx, stored, call, def.RequiredPermission()); err != nil {
			return err
		}
		if !s.IsToolEnabled(stored.ActionKind) {
			return errProfileProposalToolDisabled
		}
		if !s.profileProposals.now().Before(stored.ExpiresAtTime) {
			return errProfileProposalNotPending
		}
		return nil
	}
	if err := authorize(); err != nil {
		return ProfileChangeProposal{}, err
	}
	unlock, err := s.lockArrSettingsMutation(ctx, stored.Service, stored.InstanceID)
	if err != nil {
		return ProfileChangeProposal{}, err
	}
	defer unlock()
	claimed, err := s.profileProposals.claimExecuting(stored.ID, call.UserID)
	if err != nil {
		return ProfileChangeProposal{}, err
	}
	if !claimed {
		return ProfileChangeProposal{}, errProfileProposalNotPending
	}
	finish := func(status, message string, historyID *int64) (ProfileChangeProposal, error) {
		if err := s.profileProposals.finishExecuting(stored.ID, status, call.UserID, message, historyID); err != nil {
			return ProfileChangeProposal{}, err
		}
		result, err := s.profileProposals.get(stored.ID)
		if err == nil {
			s.notifyOwnProposal(result, profileChangeDecidedEvent)
		}
		return result.ProfileChangeProposal, err
	}
	target := func() (settingsReader, error) {
		reader, id, _, binding, refusal := s.freshSettingsTargetFor(stored.Service, stored.InstanceID)
		if refusal != "" || id != stored.InstanceID || binding != stored.InstanceBinding ||
			s.arrInstanceName(stored.Service, id) != stored.InstanceName {
			return nil, errProfileProposalStale
		}
		return reader, nil
	}
	reader, err := target()
	if err != nil {
		if _, finishErr := finish(profileProposalStatusFailed, "The target changed. Nothing was written.", nil); finishErr != nil {
			return ProfileChangeProposal{}, finishErr
		}
		return ProfileChangeProposal{}, err
	}
	proposer := CallContext{UserID: stored.ProposedBy, DeviceID: stored.ProposerDeviceID, Origin: stored.Origin}
	plan, err := s.prepareAIAction(ctx, reader, stored.ActionKind, stored.ActionInput, proposer,
		stored.Service, stored.InstanceID, stored.InstanceName, stored.InstanceBinding)
	if err != nil || plan.run == nil || plan.hash != stored.ProfileHash {
		if _, finishErr := finish(profileProposalStatusFailed, "The action no longer matches its preview or could not be verified. Nothing was written.", nil); finishErr != nil {
			return ProfileChangeProposal{}, finishErr
		}
		return ProfileChangeProposal{}, errProfileProposalStale
	}
	guard := func() error {
		if _, err := target(); err != nil {
			return err
		}
		return authorize()
	}
	historyID, err := plan.run(ctx, guard)
	if err != nil {
		var notStarted *MutationNotStartedError
		if errors.As(err, &notStarted) {
			if _, finishErr := finish(profileProposalStatusFailed, "Execution stopped before dispatch. Nothing was written.", nil); finishErr != nil {
				return ProfileChangeProposal{}, finishErr
			}
			return ProfileChangeProposal{}, err
		}
		var history *int64
		if historyID > 0 {
			history = &historyID
			if !isPartialMutationError(err) {
				if entry, lookupErr := s.settingsChanges.get(historyID); lookupErr == nil && entry.Status == settingChangeStatusFailed {
					return finish(profileProposalStatusFailed, secrets.RedactText(err.Error()), history)
				}
			}
		}
		message := "Cantinarr could not verify the full outcome. Check the service before proposing a new action."
		var partial *PartialMutationError
		if errors.As(err, &partial) {
			message = fmt.Sprintf("%s: stopped while %s. %s", partial.Completed, partial.Pending, message)
		}
		return finish(profileProposalStatusOutcomeUnknown, message, history)
	}
	var history *int64
	if historyID > 0 {
		history = &historyID
	}
	return finish(profileProposalStatusApplied, "The service accepted the approved action.", history)
}
