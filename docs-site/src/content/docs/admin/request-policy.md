---
title: Approvals and request allowances
description: Decide what people can request, when approval is needed, and how rolling limits are counted.
sidebar:
  order: 4
---

Use **Settings > Request Defaults** for defaults, then the user's request settings for exceptions. Check both layers when one person sees a different request flow.

## Approval rules

You can require approval for new requests globally or per user. Pending approvals appear in the administrator's approval queue. The request is already saved while awaiting a decision.

Review the exact title, target library, seasons or book formats, and selected quality before approving. A delivery outage is separate from approval. Approved requests can wait for service recovery without re-entering the approval queue.

## Destinations for new movies and series

In **Settings > Request Defaults > Destinations**, open a Radarr or Sonarr library. Choose a folder as its default or leave it **Automatic** to use the first eligible folder from that library.

In **Settings > Users**, save the person's library assignment first. In their request settings, open **Destinations** for that library:

- **Default only** uses the library default and requires no setup.
- **All folders** includes every live folder, including folders you add later.
- **Selected folders** limits requests to the folders you check. Save at least one available folder. If the healthy library default is outside this list, Cantinarr uses a permitted default.

Turn off **Let the requester choose a folder** to keep automatic routing within the selected scope. Administrators can still choose an eligible replacement at approval. If a configured default disappears, restore it or pick a new live default before relying on automatic routing. Folder settings do not grant access to a library or move existing titles.

Open a pending request to see **Requested destination** and **Deliver to**. **Keep requested** retains the saved folder. If it is unavailable, choose a replacement explicitly, even if only one is offered, then approve. The options belong to the original requester and the saved library. A grant removed from the requester blocks approval.

## Request history

Open **Approvals > History** to see saved requests from everyone on the server, including requests accepted without manual approval. If Approvals is hidden in the navigation menu, open **Settings > Approvals**, then choose **History**.

Search by title or filter by requester, media type, and decision. The list starts with the newest saved request; **Load older requests** reads the next page. Shared book requests also appear when filtering by a subscriber.

Select a row to see the target library, requested seasons or book formats, recorded reviewer and decision date, and any denial reason. Older or automatic requests can have no reviewer or decision date recorded. A missing value is shown explicitly.

For requests with a saved folder, **Requested destination** records the original choice and **Deliver to** records the approved destination. These are historical records of the decision.

An approval records a decision, not proof that a file is available now. Choose **View title** to check current availability in the requested library. Historical books or albums without a usable identity or library have no title link. Removed files do not erase decisions, but this screen cannot recover request records already deleted from the server.

If history cannot load, use **Retry**. A refresh failure keeps the last successful results visible with a warning. An older server without this endpoint prompts you to update it.

For Radarr, Sonarr, Chaptarr, and Lidarr libraries with requester tagging enabled when a request was submitted, each row also shows tagging status. Open the row to inspect a failure or use **Retry tag**. This retries only the tag and preserves the request's decision and delivery. Refresh History to check completion. **Tag applied** is a saved receipt, not a live check of tags in the library. Shared book requests show each requester and format separately. Sonarr tags the series, Lidarr tags the artist, and Chaptarr tags the author for the requested format, so those tags also cover other content under that parent. Enable **Tag requests with requester** in the instance editor; existing tags remain and old requests are not backfilled.

## Season and quality choices

Choose whether users may select TV seasons and quality profiles. If choice is disabled, the configured defaults apply. Quality profiles come from the relevant library manager; their names and behavior are not universal between instances.

In **Request Defaults > Quality**, **Default Radarr quality** and **Default Sonarr quality** list profiles from the server's default instance of each service, or its first configured instance when no default is selected. These lists load even when **Let users choose quality** is off. **Server default** leaves selection automatic: a new title without a valid configured profile uses the first profile returned by its target instance.

TV specials are a separate scope. For a series whose TMDB and TVDB season organization differs, correct the identity mapping before approving the wrong season. See [TV matches](/admin/tv-matches/).

### Limit movie quality for one requester

Assign the requester to a Radarr library first and save the assignment. In **Settings > Users**, open their request settings and select **Allowed movie quality profiles** for that library. Turn on **Limit movie quality profiles**, select at least one profile, and save. Edit each library separately. Turn the switch off to allow all profiles again.

When quality choice is on, the movie picker shows the live profiles on that list. When the requester uses **Default**, or quality choice is off, Cantinarr uses the configured default if allowed and still present. Otherwise it uses the first allowed profile returned by that Radarr library. If no allowed profile is available, the request cannot start. The list does not grant access to the library or change quality for existing available movies.

If a saved request's profile is removed or disallowed, it shows **Needs attention**. Cantinarr keeps the original choice. Restore that profile and choose **Try again**, or close the request and submit a new one. A request that still needs approval returns to the approval queue after retry.

For a movie already in Radarr without a file, Cantinarr also checks that its current Radarr profile is available and allowed for the requester before enabling monitoring and again before starting a search. It keeps the movie's assigned profile. If a file appears, Cantinarr skips any remaining work.

### Limit TV quality for one requester

Assign the requester to a Sonarr library and save the assignment. In **Settings > Users**, open their request settings and select **Allowed TV quality profiles** for that library. Turn on **Limit TV quality profiles**, select at least one live profile, and save. Edit each library separately, even when they use the same profile IDs. Turn off the limit to allow all profiles again. This setting does not change library access.

For regular and Missing TV requests, the picker shows only allowed profiles. **Default** uses the configured profile if it is available and allowed, otherwise it uses the first allowed profile from that library. For Missing TV, approval and delivery keep the saved profile. If the profile is removed or disallowed, the request shows **Needs attention** without selecting a replacement. Restore the profile and choose **Try again**, or close the request. A request that still needs approval returns to the approval queue.

For an existing series, monitoring or searching also requires its current Sonarr profile to be allowed. **Follow selected seasons** pauses if either the saved or current profile becomes unavailable or disallowed. Restoring profile access does not resume the old follow. Make sure the current Sonarr profile is available and allowed for the requester in that library, then have them [replace the paused follow](/use/requests/#replace-a-follow-paused-by-a-quality-profile-change). Cantinarr does not change the series profile, search outside the requested episode scope, or change the quality of available media.

## Rolling allowances

Allowances can cover these categories independently:

| Category | What is counted |
| --- | --- |
| Movies | Accepted new movie requests |
| TV | Newly requested ordinary seasons |
| Ebooks | Newly requested ebook formats |
| Audiobooks | Newly requested audiobook formats |
| Albums | Newly requested music releases |

Choose a rolling 1-, 7-, or 30-day window. All allowances start unlimited. Kids inherit ordinary User defaults. Administrators are exempt.

Accepted work counts even when it is pending approval. Duplicate requests, delivery retries, and already available or fully monitored work do not charge again. Saving interest in a monitored format is free. Explicitly requesting its first search is a new acquisition if no previous search or queued work is verified; the app shows the per-format cost for the selected library before submitting. A shared acquisition charges once, and a change of requester does not bypass current approval or allowance rules. TV specials are excluded from the ordinary season allowance. Selecting both book formats must fit both categories together.

A rolling window does not reset for everyone at midnight. Each accepted request ages out of its configured window. Users can inspect their own allowance in Account settings.

## Avoid confusing approval with storage policy

An allowance limits requesting. It is not a disk quota, retention policy, or guarantee of delivery. External services still control their own search, download, and import behavior.

Cancelling a saved request does not mean an imported file was removed. Deleting a file in a media manager does not automatically erase the request history.

## Review notifications and navigation

Phone categories can notify administrators about requests needing review. Discord can post selected request events to a channel or thread, including decisions and availability. Automatically approved request alerts are a separate option. Users can opt in to personal mentions.

The **Needs attention** navigation group can hide an empty queue. Open it from Settings when needed, or change its device-local visibility choice. A hidden navigation entry does not disable approvals.
