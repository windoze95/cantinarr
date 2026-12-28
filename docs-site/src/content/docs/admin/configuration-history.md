---
title: Review configuration changes
description: Understand profile proposals, trusted change receipts, and when a saved change can be restored.
sidebar:
  order: 10
---

Cantinarr records supported AI and MCP changes to external quality profiles and custom formats. Open **Settings > Configuration History** to read what changed and compare it with the service's current state.

## In-app assistant changes

Ask the assistant to prepare a change. Open **Review AI action** in chat, check the instance and exact diff, then choose **Approve** or **Reject**. The assistant cannot approve an action. If the preview expires or the live settings change, ask for a new one.

## External MCP proposals

Open **Settings > Profile approvals** in Cantinarr to review changes proposed from MCP. An authorized administrator can review an external quality-profile proposal while the proposing account and client still have access. Other proposals require a decision from the initiating account. Update the app if a non-profile proposal does not appear.

## Scope of supported changes

Quality-profile writes are deliberately narrow. They can adjust supported upgrade policy, an already allowed cutoff, score thresholds, existing custom-format scores, and Radarr's profile language.

They do not create, delete, rename, or reorder whole profiles, or turn that action into a batch across every instance. Language behavior also differs across Radarr, Sonarr, and Chaptarr. Consult the [tool reference](/reference/generated/architecture/mcp-tools/) for exact limits.

## Restore a profile change

A guarded restore is offered only while the live profile, relevant dependencies, and instance connection still match the recorded applied state. A direct edit in the service can make restore unavailable.

Restore is one-use. A successful restore creates its own history entry rather than erasing the original action. If the live state changed, review a fresh proposal instead of overwriting newer work.

Custom-format writes have readable history but are not restorable through this control.

## Future selection is different from existing media

Changing a quality or language rule influences future release selection. It does not inspect or remux downloaded streams, change an existing file's default audio track, or guarantee a playback language.

For a wrong-audio complaint, inspect the actual imported file and its history before changing a profile. See [download and import troubleshooting](/troubleshooting/downloads/).
