---
title: Use the AI assistant
description: Discover and request media, manage connected services, and understand which account pays for the conversation.
sidebar:
  order: 8
---

The assistant can discover and request movies, TV shows, books, and music, and check availability under your normal permissions and allowances. Administrators can also manage libraries and downloads, troubleshoot issues, and update supported settings in connected services. Available actions depend on your account's access and the tools enabled by your administrator.

The welcome message and suggested prompts reflect those capabilities when you open the assistant or start a **New chat**. They omit books and music without an accessible Chaptarr or Lidarr instance, and omit actions whose tools are disabled. Movie and TV discovery can still be available through TMDB without a connected library; requesting those titles requires a library. Older servers, or a failed capability read, show a neutral greeting.

## Get access

Open **Settings > AI Access**. You can use an administrator-granted included provider, configure a supported personal API key, or link a supported subscription account. The available providers and models are listed in the app.

Saving a provider, credential, or model runs a small real response test. A successful sign-in alone does not prove the selected model works. Read any validation message before changing another setting.

## Ask a concrete question

Examples:

- “Find a short comedy we do not already have.”
- “Is this series available in our TV library?”
- “Request the audiobook for this book.”
- “What happened to my last movie request?”

Check the returned title, year, format, and library before relying on it. Tool activity shows when the assistant reads or changes something. A normal text response is not itself proof that a request was saved.

The search field can offer **Ask AI**. Choosing it explicitly opens the assistant with your question. Ordinary title search remains available without AI.

## Personal and included access

A personal choice overrides the included provider. Cantinarr does not silently spend shared quota when your personal provider is unavailable. Remove the override explicitly to use included access again, if granted.

API-backed providers can charge the selected account. Subscription-backed providers use the connected account's applicable allowance. Several people using an included connection share that connection's allowance.

## What the provider receives

The server sends your prompt, conversation context, and scrubbed tool results to the selected provider. Credentials stay on your Cantinarr server. The provider processes the submitted information under its own terms.

Assistant conversation context is temporary process memory. Server restarts, provider failures, or changes to the effective account or model can start a new conversation. It is not a permanent chat archive. See the [privacy policy](/reference/generated/privacy/).

## For administrators

Ask the assistant to prepare a supported management action. Open **Review AI action**, check the exact instance and effects, then choose **Approve** or **Reject**. A chat reply cannot authorize a write. If the target changed or the preview expired, ask for another preview. Ordinary media requests keep their usual approval flow.

Settings changes can affect future release selection. They do not change the audio tracks in existing files.

The interactive assistant and the issue-remediation agent have different roles. The remediation agent always uses the administrator's shared provider and its configured operating limits. Read [AI configuration](/admin/ai/) and [supervised repairs](/admin/remediation/) before enabling automation.
