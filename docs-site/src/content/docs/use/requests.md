---
title: Make and follow a request
description: Choose the title and library you want, understand approvals, and recover a saved request without starting over.
sidebar:
  order: 2
---

Open a title and choose **Request**. The options depend on the media type, your account permissions, and the libraries you can use.

## Review the choices

- **Library:** where the request should go. With multiple personal assignments for that service, confirm a library before submitting. The library chip you selected or your personal default is preselected. A 4K library and a standard library may have different contents.
- **Destination:** the folder for a new movie or series, when you have permission to choose. Switching libraries clears the choice and reloads the available folders. Existing movies and series keep their location.
- **Seasons:** the TV seasons you want, when your account permits selecting them. Specials are separate from ordinary seasons.
- **Quality:** an administrator-provided profile, when your account permits choosing one. A profile guides the library manager's future release selection.
- **Format:** ebook, audiobook, or both for books.

If a choice is absent, your administrator may have set it for your account. There is no need to look up an API key or a TVDB ID to make a normal request.

If Cantinarr cannot verify the options, select **Reload options** and review the choices again. If it still cannot verify the destination, ask an administrator to check your library assignment and folder settings.

Missing TV and **Follow selected seasons** use the quality profiles allowed in the selected TV library. A saved selection applies only to the requested work. Cantinarr keeps the chosen episodes and does not change the profile of a series already in Sonarr.

Administrators use personal assignments for these requests while retaining access to all instances in navigation. If no request library is assigned, add one through **Settings > Users**.

Requests for seasons selected from a native TV library page stay in that library because its season numbering can differ from other libraries. Use the show’s Discover page to choose a different destination.

## After you submit

Cantinarr saves the request before contacting the library manager. This is why an accepted request can remain visible during a provider outage.

If your account needs approval, it waits for an administrator. Otherwise, delivery starts in the background. Cantinarr checks the selected library again when delivering, including after a retry, so a lost network response does not automatically mean it should add the title again.

Open **Requests** to follow what you asked for. The title's live availability and its saved request are different pieces of information. See [status meanings](/use/status/).

## Approval and delivery are different

**Waiting for approval** needs an administrator's decision. A message about contacting Radarr, Sonarr, Chaptarr, or Lidarr means delivery is waiting on a service. Approving the request again cannot repair a service connection.

An administrator can review approval choices, including permitted season changes. A denied request is not a failed download. Read the decision before requesting again.

## Request allowances

Your administrator may limit movies, TV seasons, ebooks, audiobooks, or albums within a rolling time window. Open **Settings > Account > Request allowance** to see your account's details.

If a request would exceed an allowance, the message names the affected category. Selecting both book formats must fit both allowances. Requesting something you already requested does not buy a second place in the queue.

## Needs attention, retries, and cancellation

Temporary delivery failures are retried in the background. A request that requires a configuration or identity decision can show **Needs attention**. Read its explanation, correct the cause, then use the offered retry action.

If a saved Missing TV profile was removed or is no longer allowed, ask your administrator to restore it in the same library, then choose **Try again**. If the request still needs approval, it returns to the approval queue with the same profile.

Use cancellation when you no longer want a saved request and the control is available. Cancelling your saved request is not the same as deleting an already imported file or cancelling someone else's shared request. An administrator manages those separate actions.

Changing a default library later does not silently move an existing saved request. It stays tied to its original library. See [request troubleshooting](/troubleshooting/requests/).

### Replace a follow paused by a quality profile change

If the show's details say **Episode following paused** because of a quality profile, fixing the profiles leaves the old follow paused. To start a replacement, the show must still have verified playable media and season selection must be enabled for your account.

1. Ask your administrator to make the series' current Sonarr profile available and allowed for you in the original TV library.
2. On the show's details, select **Stop following** on the paused follow.
3. Select **Follow selected seasons**, confirm the same TV library, and select the seasons again. Use an allowed quality profile if asked. This starts a new request under your usual approval and allowance rules.

## TV names and season numbers

TMDB and Sonarr's TVDB catalog sometimes organize a show differently. If the wrong series or seasons are selected, report the exact mismatch. An administrator can use **Correct TV match**. Do not keep requesting a similarly named show as a workaround.

[TV match corrections](/admin/tv-matches/) explain how corrections preserve request history and avoid silently altering existing files.
