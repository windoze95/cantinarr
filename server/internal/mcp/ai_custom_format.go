package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

func (s *ToolServer) prepareCustomFormatApproval(ctx context.Context, reader settingsReader, raw json.RawMessage,
	actor CallContext, service, instanceID, instanceName string, binding instance.ArrSettingsFingerprint,
) (preparedAIAction, error) {
	var input upsertCustomFormatParams
	if err := decodeStrictToolInput(raw, &input); err != nil {
		return preparedAIAction{}, err
	}
	client, ok := reader.(CustomFormatMutator)
	if !ok {
		return preparedAIAction{}, fmt.Errorf("custom formats are unavailable")
	}
	formats, err := client.GetCustomFormatsRawContext(ctx)
	if err != nil {
		if isCustomFormatsNotFound(err) {
			return preparedAIAction{}, fmt.Errorf("%s", customFormatsUnavailableText(service, instanceName))
		}
		return preparedAIAction{}, err
	}
	plan, err := buildCustomFormatUpsertPlan(formats, input.CustomFormat)
	if err != nil || plan.Action == "unchanged" {
		return preparedAIAction{}, err
	}
	profiles, err := client.GetQualityProfilesRawContext(ctx)
	if err != nil {
		return preparedAIAction{}, err
	}
	profilesHash, err := canonicalJSONCollectionHash(profiles)
	if err != nil {
		return preparedAIAction{}, err
	}
	diff, err := customFormatPreview(plan, profiles)
	if err != nil {
		return preparedAIAction{}, err
	}
	run := func(ctx context.Context, guard func() error) (int64, error) {
		var history storedSettingChange
		result, err := UpsertCustomFormatHelper(ctx, client, input.CustomFormat, func(ctx context.Context, latest customFormatUpsertPlan) error {
			if latest.Action != plan.Action || latest.ID != plan.ID || latest.BeforeHash != plan.BeforeHash || latest.AfterHash != plan.AfterHash {
				return errProfileProposalStale
			}
			currentProfiles, err := client.GetQualityProfilesRawContext(ctx)
			if err != nil {
				return err
			}
			currentHash, err := canonicalJSONCollectionHash(currentProfiles)
			if err != nil || currentHash != profilesHash {
				return errProfileProposalStale
			}
			currentFormats, err := client.GetCustomFormatsRawContext(ctx)
			if err != nil {
				return err
			}
			final, err := buildCustomFormatUpsertPlan(currentFormats, input.CustomFormat)
			if err != nil || final.Action != plan.Action || final.ID != plan.ID ||
				final.BeforeHash != plan.BeforeHash || final.AfterHash != plan.AfterHash {
				return errProfileProposalStale
			}
			fields, err := customFormatSettingFieldChanges(latest)
			if err != nil {
				return err
			}
			if err := guard(); err != nil {
				return err
			}
			operation, resourceID := "create", "name:"+latest.Name
			if latest.ID > 0 {
				operation, resourceID = "update", strconv.Itoa(latest.ID)
			}
			source := "ai_chat"
			if actor.Origin == OriginExternalMCP {
				source = "external_mcp"
			}
			history, err = s.settingsChanges.create(newSettingChange{
				ActorUserID: actor.UserID, ActorDeviceID: actor.DeviceID, Source: source,
				ServiceType: service, InstanceID: instanceID, InstanceName: instanceName, InstanceBinding: binding,
				ResourceType: "custom_format", ResourceID: resourceID, ResourceName: latest.Name,
				Operation: operation, Summary: settingChangeSummary("custom_format", operation, latest.Name),
				Changes: fields, BeforeRaw: latest.BeforeRaw, AfterRaw: latest.AfterRaw,
				BeforeHash: latest.BeforeHash, AfterHash: latest.AfterHash, DependencyHash: profilesHash,
			})
			return err
		})
		if err != nil {
			if history.ID != 0 {
				status := settingChangeStatusFailed
				if isPartialMutationError(err) {
					status = settingChangeStatusOutcomeUnknown
				}
				_, _ = s.settingsChanges.finish(history.ID, status, secrets.RedactText(err.Error()))
			}
			return history.ID, err
		}
		if history.ID == 0 {
			return 0, &MutationNotStartedError{Detail: "The live format already matches; no write was attempted.", Cause: errProfileProposalStale}
		}
		verifiedHash, err := canonicalJSONHash(result.VerifiedRaw)
		if err != nil {
			return history.ID, err
		}
		fields, err := customFormatSettingFieldChanges(customFormatUpsertPlan{
			Action: result.Action, BeforeRaw: history.BeforeRaw, AfterRaw: result.VerifiedRaw,
		})
		if err != nil {
			_, _ = s.settingsChanges.finish(history.ID, settingChangeStatusOutcomeUnknown, "The service accepted the write but did not retain the expected difference.")
			return history.ID, err
		}
		_, err = s.settingsChanges.finishAppliedVerified(history.ID, strconv.Itoa(result.ID), result.Name, fields, result.VerifiedRaw, verifiedHash)
		return history.ID, err
	}
	return aiActionPlan(plan.Name, diff, []any{plan.ID, plan.BeforeHash, plan.AfterHash, profilesHash}, run)
}

func customFormatPreview(plan customFormatUpsertPlan, profiles []json.RawMessage) ([]string, error) {
	var before, after map[string]json.RawMessage
	if len(plan.BeforeRaw) != 0 {
		if err := json.Unmarshal(plan.BeforeRaw, &before); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(plan.AfterRaw, &after); err != nil {
		return nil, err
	}
	var diff []string
	if plan.ID == 0 {
		diff = append(diff, fmt.Sprintf("Create custom format %q. The service adds it to existing quality profiles at score 0.", plan.Name))
	} else {
		diff = append(diff, fmt.Sprintf("Update custom format %q (#%d). Existing scores stay the same; matching rules change.", plan.Name, plan.ID))
	}
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	delete(keys, "id")
	names := make([]string, 0, len(keys))
	for key := range keys {
		names = append(names, key)
	}
	slices.Sort(names)
	for _, key := range names {
		if bytes.Equal(before[key], after[key]) {
			continue
		}
		old, err := reviewSettingValue(key, before[key])
		if err != nil {
			return nil, err
		}
		next, err := reviewSettingValue(key, after[key])
		if err != nil {
			return nil, err
		}
		if old == next {
			continue
		}
		if old == "" {
			old = "—"
		}
		if next == "" {
			next = "—"
		}
		diff = append(diff, fmt.Sprintf("%s: %s → %s", customFormatFieldLabel(key), old, next))
	}
	if plan.ID == 0 {
		for _, raw := range profiles {
			var profile arrIDName
			if json.Unmarshal(raw, &profile) != nil || profile.ID <= 0 || profile.Name == "" {
				return nil, errors.New("could not verify the quality profiles affected by this create")
			}
			diff = append(diff, fmt.Sprintf("%q (#%d): add at score 0", profile.Name, profile.ID))
		}
	}
	return diff, nil
}

func reviewSettingValue(key string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", err
	}
	field, err := json.Marshal(map[string]json.RawMessage{key: compact.Bytes()})
	if err != nil {
		return "", err
	}
	original, err := canonicalJSONHash(field)
	if err != nil {
		return "", err
	}
	redacted, err := canonicalJSONHash(json.RawMessage(secrets.RedactText(string(field))))
	if err != nil || original != redacted {
		return "", errors.New("the full custom-format change cannot be shown safely")
	}
	return compact.String(), nil
}
