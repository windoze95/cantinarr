# Cantinarr Demo Server

A self-contained simulator for public demos and store review. It runs with in-memory fixtures and needs no external services, automation instances, or databases. Seeded works are public-domain or fictional. Integrations, downloads, imports, scans, and AI responses are simulated. The public instance is shared, and changes last until it restarts. Do not enter real credentials.

## Running

```bash
cd demo
go run .
```

The server starts on **port 8484**.

| Env var | Default | Purpose |
|---------|---------|---------|
| `DEMO_SERVER_URL` | `http://localhost:<port>` | Advertised base URL, embedded in generated `cantinarr://connect` links |
| `DEMO_PORT` | `8484` | Listen port override for running several local copies side by side (the deployed demo never sets it) |

## Demo Credentials

| Username | Password | Role  |
|----------|----------|-------|
| admin    | demo     | admin |
| user     | demo     | user  |
| kid      | demo     | kids account with content limits |

On a phone with Cantinarr installed, choose **Open in Cantinarr** to sign in as the demo administrator and explore approvals, downloads, and settings. Choose **Try as a household user** to browse and request media in a simpler view. If you are already signed in, open the link for the other role and confirm the switch in the app.

To connect manually, add the server address shown on the landing page and sign in with the demo account for the role you want. To switch manually, choose **Settings → Sign out**, then sign in with the other account. Use separate devices or client sessions to keep both roles signed in.

There is **no registration endpoint and no invite code**. Accounts come from the seeds or from admin-generated connect links. `riley` has a pending invite and signs in by link only.

Previously published reviewer links use a separate, reusable credential for the household account. They retain household access. Administrator-generated invitations are single-use.

## What's Simulated

App-facing surfaces supported by the demo. The [contract](contract.md) records wire shapes and deliberate differences from the server:

- **Auth & session** — JWT login, opaque `cnr1.` refresh tokens, connect-link redemption, per-user permissions, device management
- **Discovery** — trending, popular, top-rated, upcoming, and now-playing rows for movies, Airing This Week / Top Rated / Coming Soon for TV, real paging, full-text search, browse by genre, year range, rating, language, streaming service (per region), keyword, and studio, movie/TV/person details with cast, crew, studios, countries, budget and revenue, release dates by region, and IMDb/TMDB/Trakt link ids, Trakt lists/anticipated/calendar, and the optional 4K cover badge setting
- **Requests** — movie, TV (per-season), book (ebook/audiobook or an exact narration), and album requests with approval, saved delivery progress, and simulated imports in the selected library
- **Kids accounts** — one seeded requester is a kids account with a content policy (rating caps, unrated and genre blocks); every title surface hides what it may not see, a hidden title's page reads "not available to your account", and its requests are refused; admins see the Child tag on the Users screen and edit the policy from that user's request settings, with the real certification catalog (US and GB)
- **Multiple libraries** — two Radarr and two Sonarr instances, reached through explicit per-user assignments; the Library chooser, per-library status chips, instance-scoped quality profiles, and assignment editor all have something to show
- **Request destinations** — the household requester can pick a folder and an allowed quality profile on Radarr 4K or Sonarr Anime. Admins can change instance defaults and per-user restrictions, review the saved choice, and approve with an allowed replacement. Settings last until the demo restarts.
- **Books browsing** — the Chaptarr library by author and by series, with per-format ownership on every title, and book pages that link out to Goodreads and Open Library (the classics carry their real Goodreads and Open Library work ids; the invented titles carry none and show no Links line)
- **Trending Books** — a Hardcover-connected trending row on the seeded Chaptarr instance, with typed identity keys so an owned book carries its availability badge; the retired Open Library discovery routes answer `catalog_retired` instead of an empty shelf. Admins connect Hardcover per instance by API token or device sign-in, and can share one connection across instances
- **Music browsing** — the Lidarr library by artist, Recently Added, owned-aware search, requestable albums that walk pending → requested → downloading → available, and the admin Music module (library, queue with the Import Doctor, wanted, calendar, history, release search)
- **Music discovery** — four real CC0 albums with bundled cover art ([sources](assets/music/README.md)), plus the historical compilation fixtures. Public catalog browsing independent of the library: Popular and New Releases feeds, twelve genres, album and artist search, artist pages with their albums, and same-origin cover artwork. Grant-only for requesters; admins may browse before a library exists
- **Request allowances** — per-category rolling limits (movies, TV seasons, eBooks, audiobooks, albums) with live counters and replenishment times, server defaults plus per-user overrides and resets, and a preview that answers "would this fit?" without charging. Admins are exempt; a spent allowance refuses with the app's `request_quota_exceeded` envelope
- **Downloads by content** — requester-safe All / My Requests views and current-job badges assembled from the same mutable SABnzbd and qBittorrent fixtures as the admin queues, with the server-wide requester scope setting
- **TV matching and native library navigation** — one bundled correction where a Sonarr series numbers its seasons differently from TMDB, native-season title navigation, the editor that maps them, a Sonarr series search, and the repair that re-sends an already-delivered request to the corrected target
- **Media-server access** — Jellyfin, Emby, Plex, and Audiobookshelf as instances: create or link a simulated account, try the simulated Plex access flow, and see provider-specific Watch or Listen results. Admins can manage or import accounts and assign Audiobookshelf libraries. The separate household video grant contributes availability without creating a playback account.
- **Tdarr progress** — read-only active nodes and workers, library selection, and per-library transcode and health counts through the same normalized routes as the real server
- **Player preferences** — which app a Watch or Listen link opens, per media server and platform. Watch uses each linked Jellyfin or Emby source's own inventory, even with scanning off. The seeded Jellyfin account can find **The General**; Emby has **His Girl Friday** and two episodes of **Tales from the Public Domain** after an eligible account is linked. Plex has no Watch lookup; Audiobookshelf is Listen only. Links model app behavior without media playback.
- **Federated sign-in, configured but never federated** — OpenID Connect and Plex sign-in round-trip their admin settings and reflect into the sign-in screen, but every flow endpoint answers one clear refusal: the demo contacts no identity provider. SSO-only is refused outright so the published credentials always work
- **AI chat** — streaming SSE assistant with tool calls and media results (kid-safe for the kids account), plus AI settings/credentials surfaces, the 41-tool registry, and the Codex and xAI Grok OAuth device flows
- **Seerr-compatible API** — an administrator-issued `X-Api-Key` and the bounded request, media, user, status, and availability-sync surface used by Maintainerr, Dashbrr, Homepage, and similar integrations
- **Admin console** — instance management (arrs incl. Lidarr, download clients incl. a qBittorrent in API-key mode, Tautulli, Tracearr, Tdarr, and media servers), per-user library assignments and optional requester tags, arr library browsing and editing (fake Radarr/Sonarr/Chaptarr/Lidarr proxies; Radarr Edit Movie, tags, refresh), saved request history with a simulated requester-tag retry, download-client queue/history for two clients, Monitoring with both providers, issues + AI remediation (agent actions, runs, approval rules, reopen, and music included), configuration change history, the external address invite links are built from, users/devices, the 15-item setup checklist with skippable items, and update status
- **Live updates** — WebSocket hub pushing download progress, request status changes, queue snapshots, approvals, issues, agent actions, allowance changes, and Plex invite events to the right audiences
- **Server settings** — outbound proxy, Discord, Telegram, webhook, server push policy, and ntfy setup. Destination tests report a simulated result; passwords, tokens, and notification URLs are write-only. Personal push settings include **Only my requests** and reflect the server policy. The device registration simulator tracks UnifiedPush choices without contacting a distributor.

### Try admin review and notifications

1. As `admin`, open **Issues → Needs attention → Classic Science Theater**. The issue names two episodes from one blocked download and has no AI run. In **Sonarr**, select the main **Sonarr** instance and check **Queue** for `Classic.Science.Theater.S01.Review.Pack-DEMO`. Both episode rows share the same download ID.
2. In **Sonarr → Queue**, open the download's blocked message and choose **Manual import**. Select only **S01E04**, then **Import**. Check for **Import verified**, tap **Done**, and refresh the issue to see **1 of 2** verified. Return to the queue and repeat **Manual import** for **S01E13**. Both episodes now have files, the blocked rows disappear, and the issue moves to **Closed** with a **2 of 2** receipt. Verification uses fresh episode-file IDs and matching import history; the API reports `resolution_kind: arr_state_cleared`. Removing a queue row alone does not verify an import.
3. For a stalled download, inspect **Radarr → Queue → Metropolis**, then open **Issues → Metropolis** and approve its pending fix. Refresh the queue and history: the stalled row is gone and the simulated replacement has grab and import records. For a manual grab, in **Classic Science Theater → Season 1** open an episode, tap **Interactive Search**, and grab one result. The selected release immediately appears as a completed simulated download waiting to import. The queue's **Process now** action runs the simulated import pass.
4. Open **Settings → Notifications → Webhooks**. Enter `https://receiver.example.invalid/demo` as the webhook URL, enable **Send notifications to the webhook**, enable **Requested content available**, and set **Grouping time** to **5 minutes**. Tap **Save**, leave the screen, and reopen it. The enabled state, event, and grouping persist; the URL is masked. **Send test message** reports “Simulated test only. No notification was delivered.” Select **Remove webhook** and reopen to verify that the URL is no longer saved. Discord and Telegram offer the same save, test, and remove flow.
5. As `user`, open **Settings → Notifications → Push Notifications**, enable **Only my requests**, leave the screen, and reopen it. The choice persists on that account. Server destination settings, Monitoring, and import repair are admin-only. As `admin`, **Monitoring** offers **Activity**, **History**, and **Stats** for both seeded providers.

All changes reset when the demo restarts. AI catalogs are local snapshots; with a simulated Gemini or xAI profile, custom model `demo-retired` and model fallback enabled exercise the chat fallback banner without changing the saved model. Firebase and APNs deliveries are unavailable. The UnifiedPush API can stage a subscription and confirm it with fixture nonce `demo-confirm` and the device's maintenance capability; a real Android device cannot complete verification against this demo because it never sends a probe. Server setup and binding status describe the simulated configuration only.

The focused no-network walkthrough is `cd demo && go test -run '^TestDemoAdminReview$' .`. It exercises both roles through the router without starting a listener.

### Try the household picker

1. As `user`, open **Classic Science Theater** in **Discover**. Choose **Sonarr Anime**, then scroll to **Seasons**. Check only **Season 2** and tap **Request selected seasons**. The **Request** button at the top opens a dialog without an individual Season 2 option.
2. For **Destination**, choose **tv-anthologies**. Then set **Quality** to **Ultra-HD 2160p** and submit the request.
3. Choose **Settings → Sign out**, sign in as `admin`, and open **Needs attention → Approvals**. Review the Sonarr Anime request, keep its folder or select **tv-archive**, and approve it. **Request History** saves the original and effective folders.
4. Switch back to `user` and return to the title on Sonarr Anime. Season 2 moves from Pending to Requested, then downloads and becomes Available. Unrelated seasons stay unavailable. Use **The General** on **Radarr 4K** to try the movie picker. Use **Tales from the Public Domain** from the default Sonarr library to try the native numbering example (library Season 3 is catalog Season 2).

**Request Defaults** exposes each library's default folder. The household account's **Request Settings** exposes that user's allowed folders and profiles. Requester options show folder labels; admin editors and approval/history views show paths.

### Try exact narrations and album delivery

1. As `user`, open **Discover → Books → Trending** and choose **Pride and Prejudice**, or find it in book search. Both original formats are already owned. Select **Choose a narration**, then **Request this recording** under **Mara Vale · Unabridged · 11h 42m**. Elias Rowan is a separate choice, and the uncredited recording cannot be requested separately. The work is `1885` (`hc:440001` in Trending), the narration source book is `2`, and Mara's edition is `2001`.
2. As `admin`, open **Settings → Approvals → Needs Approval**. Approve the row that names **Mara Vale**; **Request History** retains that name. On the household detail, reopen **Choose a narration** to see the accepted search, then Available after about 31 seconds. The recording appears under **Recently Added** in Books (Chaptarr book `201`, edition `2001`); the original audiobook and the Elias Rowan choice are unchanged.
3. To try format-wide requests, search for **Frankenstein** (`18490`) and select **Request both**. The owned ebook stays available and only the audiobook needs approval. **The Time Machine** (`2493`) has no audiobook edition. In the Books library, open **Series → Sherlock Holmes** to see books 1, 3, and 5 in reading order, including the gap at **The Hound of the Baskervilles** (`8921`). These views follow the selected Chaptarr.
4. As `user`, search Discover Music for the artist **John Oestmann** and open **minimal_worlds** (Lidarr album `16`, release group `b0000000-d3a0-4000-8000-000000000016`). Request it, then approve it under **Settings → Approvals** as `admin`. The bundled cover stays on the same album as it moves from Requested to Downloading at about 10 seconds and to Available at about 31 seconds. It then leads **Recently Added** in Music. **minimal_worlds_ii** (`13`) is already owned.
5. As `admin`, open **Settings → Approvals → Saved Requests** and view progress for **The Lantern Sessions** (`#14`, Lidarr album `99`). Tap **Try again** to deliver that album, or **Cancel request** to withdraw it before delivery. The household requester has the same choices on the album page. **The Lighthouse at Wintermere** (`#6`) is already waiting for its ebook's author import, so its progress panel offers only **Cancel request**. Refresh Saved Requests after either action: a delivered or withdrawn request leaves the waiting list.

The narrators and recordings are fictional, and all imports are in memory. Shared-book subscribers can read saved status for their own formats. The demo does not support **leave your own subscription** for non-owner subscribers, which the main server supports. Owner withdrawal and admin cancellation are simulated.

### Try playable availability and episode requests

1. As `admin`, edit **Emby** under **Settings → Instances**. **Scan library availability** already selects **Shows** and has scanned two items. Use **Scan now**, or save **Movies** alongside **Shows**, scan, and add **Movies** to the household grant to include **His Girl Friday**.
2. Under **Settings → Users → user → Library access only**, **Emby → Shows** is already granted. Remove and re-add it to see the two states. This association adds no Emby account or playback access. A separate explicit Emby account link replaces it; unlinking never restores it.
3. As `user`, search Discover for **Tales from the Public Domain** (catalog ID `90005`). The playable panel shows **partial** coverage from Emby. On **Sonarr**, choose **Follow selected seasons** and select **Season 1**. Emby has S01E01 and S01E03; Sonarr has S01E01 and S01E05–08. Approving the missing-only request queues only S01E02 and S01E04. **Request in library** uses the selected destination independently of Emby, so a pilot copy on **Sonarr Anime** can request only S01E01.
4. After approval, use **Stop following** on the detail screen. Stopping preserves work already sent to the simulated Sonarr. Revoking **Library access only** removes the playable projection on refresh. Without a valid scan, the demo reports unknown coverage and refuses missing-only requests in that scope.

On a fresh seed, open **Tales from the Public Domain** from **Sonarr** and request **Season 1** through the native library view. This is a one-time request. After approval and import, Sonarr holds episodes 1, 2, 4, 5, 6, 7, and 8. Episode 3 stays on Emby only. No follow is created.

French metadata shows **Contes du domaine public** and **La Dame du vendredi** in supported catalog views; other languages fall back to authorized source text. All scans, account imports, and episode delivery use in-memory fixtures. A scan reports running when accepted and completes by the next status read. There is no media playback.

## File Map

| File | Owns |
|------|------|
| `main.go` | Env/flags (`DEMO_SERVER_URL`, `DEMO_PORT`), middleware (auth/CORS), router assembly, landing page |
| `types.go` | Shared enums/constants (statuses, media/service types, WS event names), JSON helpers |
| `state.go` | In-memory store: users, devices, tokens, instances, sessions; seeds and accessors |
| `ws.go` | WebSocket hub: auth, broadcast/admin/user scopes, envelope, pings |
| `auth.go` | `/api/auth/*` — status, login, refresh, connect, me, logout, password, plex-email, passkey stubs |
| `config.go` | `/api/config` (per-user visibility), `/api/admin/setup-status`, `/api/admin/update-status` |
| `users_admin.go` | Admin users, devices, connect tokens, test-push, per-user default instances and access grants |
| `contentpolicy.go` | Kids accounts: `/api/admin/certifications`, per-user content policies, the decision helpers every title chokepoint calls |
| `data_policy.go` | Per-title certifications (US/GB) for the catalog and the seeded kids policy |
| `external_address.go` | `/api/admin/external-address` — the origin invite links are built from |
| `mediaaccess.go` | `/api/media-servers*` + `/api/admin/media-servers*` — accounts, linking, Plex sign-in, watch links, import |
| `media_availability.go` | Selected video libraries, simulated scan/status, household grants, and requester-scoped playable coverage |
| `metadata_presentation.go` | Local movie/TV metadata presentation and fallback for catalog and native records |
| `plex.go` | The simulated plex.tv PIN flow, shared by the instance editor and the user sign-in |
| `instances.go` | Instance CRUD, media roots, per-instance users and grants, media-server libraries, Plex link, test, proxy dispatch |
| `requests.go` | `/api/requests*` — create, options, TMDB status, lifecycle machine |
| `request_routing.go` | In-memory folder defaults and per-user folder/profile restrictions, revisioned choices, and approval review |
| `request_availability.go` | Read-only movie/TV preview, saved exact episode evidence, and the selected-season follow lifecycle |
| `tv_library.go` | Native Sonarr-series navigation and revision-guarded requests through `/api/requests/tv-library` |
| `requests_admin.go` | Admin request queue, approve/deny, global request settings |
| `request_history.go` | Saved admin request history and simulated requester-tag retry |
| `books.go` | Book status/library/recent/authors/series + the book request lifecycle |
| `music.go` | `/api/requests/music-*` (status, library, recent, artists, artist) + the music request lifecycle |
| `discover.go` | `/api/discover/*` (paged rows, browse filters, TV rows), `/api/search`, `/api/media/*` (details with credits and release dates), genres, providers, regions, languages, keyword and company search |
| `trakt.go` | `/api/trakt/*` — flat lists, anticipated, calendar |
| `ai.go` | `/api/ai/chat` SSE + AI settings/credentials + personal Codex and Grok OAuth flows |
| `ai_admin.go` | Admin credentials, shared Codex/Grok, AI tools, debug, external settings changes |
| `issues.go` | `/api/issues*` + `/api/admin/issues*` (+ activity, optional resolution notes, and reopen) |
| `remediation.go` | Agent actions, agent runs, approval rules, remediation settings |
| `proposals.go` | `/api/admin/profile-change-proposals*` — list, detail, approve, reject |
| `arr_radarr.go` | Fake Radarr v3 behind `/api/instances/{id}/api/v3` + non-admin allowlist |
| `arr_sonarr.go` | Fake Sonarr v3 |
| `arr_chaptarr.go` | Fake Chaptarr v1 + generated MediaCover image bytes (book and author covers) |
| `arr_lidarr.go` | Fake Lidarr v1 behind `/api/instances/{id}/api/v1` (artists, albums, tracks, queue, history, wanted, calendar, releases, manual import, commands) + bundled CC0 album covers and generated fallback artwork + the non-admin allowlist |
| `downloads.go` | `/api/downloads/{instanceID}/*` — client queue, history, and actions for SABnzbd and qBittorrent |
| `download_activity.go` | Content-first `/api/downloads/activity`, summary badges, and requester-scope settings |
| `watchhistory.go` | `/api/watch-history/{instanceID}/*` and the `/api/tautulli/{instanceID}/*` alias — activity, history, stats for Tautulli and Tracearr |
| `tdarr.go` | Normalized read-only Tdarr activity, libraries, and statistics |
| `mediafiles.go` | Media-file coverage, tickets, ticketed downloads |
| `notifications.go` | Push tokens + notification preferences |
| `push_registration.go` | Per-device transport choices and simulated UnifiedPush binding maintenance |
| `sso.go` | OpenID Connect and Plex sign-in: admin configuration, linked identities, and the refusals every flow endpoint answers |
| `adminsettings.go`, `notification_destinations.go` | Outbound proxy, Discord/Telegram/webhook setup and tests, and server push policy |
| `ai_model_fallback.go` | Local model snapshots and the simulated unavailable-model fallback |
| `sonarr_recovery.go`, `stalled_repair.go` | Queue evidence, simulated import and replacement outcomes, and issue closure |
| `discord_preferences.go` | Personal Discord mention preferences and simulated delivery |
| `requestquotas.go` | Request allowances: defaults, per-user overrides, live counters, preview, reset |
| `tvmatches.go` | TV matching corrections, the Sonarr series search behind the editor, and request repairs |
| `mediaapps.go` | Video/listening app preferences, resolved Audiobookshelf listen links, per-user audiobook library access, link management |
| `hardcover.go` | Hardcover connections per Chaptarr instance, the trending books feed and its cover relay, and the retired Open Library routes |
| `discovermusic.go` | Public music discovery: feeds, search, artists, genres, albums, artwork |
| `delivery.go` | Saved request receipts and their delivery states, including saved music |
| `book_narrations.go` | Exact recording choices, approval, copy selection, and simulated imports |
| `seerr.go` | Administrator key management and the session-independent `/api/v1` Seerr-compatible surface |
| `data_movies.go` | 18-film public-domain catalog with poster/backdrop maps |
| `data_tv.go` | 7 fictional shows with seasons/episodes fixtures |
| `data_people.go` | Every person named on a title page (real cast, crew, and creators for the films; invented for the shows); credits are derived from `data_credits.go` |
| `data_credits.go` | Per-title extras: cast and crew refs, studios, countries, budget and revenue, release milestones, networks, creators |
| `data_browse.go` | Browse-filter vocabulary: watch providers by region, keywords, companies, languages, regions, and the title → attachment maps |
| `data_books.go` | Public-domain authors/books/editions/bookfiles/series + lookup corpus |
| `data_arr.go` | Arr queues, history, wanted, calendar, release fixtures |
| `data_issues.go` | Issues, threads, agent actions/runs/rules seeds |
| `data_requests.go` | Request-log rows, request policy, availability states, quality-profile fixtures |
| `data_ai.go` | Canned AI chat scripts + seeded external-settings-changes history |
| `data_music.go` | Public-domain artists/albums/tracks/track files, Lidarr queue and history fixtures, the music cross-domain hooks |
| `data_music_public_domain.go` | Four real CC0 releases with original covers, track titles, and durations; provenance in `assets/music/` |
| `data_misc.go` | Genres and Trakt list fixtures |
| `assets/` | `go:embed` — sample download file, landing HTML, Cantinarr branding and Schibsted font, and the CC0 music catalog and covers. The font's OFL notice is in `assets/fonts/` |
| `tools/smoke.sh` | Read-only public role checks and disposable local fixture and mutation checks |

## Smoke checks

`tools/smoke.sh` accepts only the exact public origin, `--fresh`, or `--mutate`. With no argument it runs the read-only public checks; the same mode accepts `https://demo.cantinarr.com` explicitly. It verifies health, both published roles, requester config and requests, and admin-only history. It uses GETs only, creates no device or session, and does not follow redirects or use a proxy. It does not require untouched seed settings, grants, or request history. Both published accounts must still be able to sign in with their published roles.

For local checks on Linux, use a disposable network namespace and prime the Go module cache before isolating it. Both local modes build and own a new simulator on an OS-selected loopback port, and stop it on exit. They accept no target URL. `--fresh` checks the seeded fixtures (including real demo login and validation); `--mutate` adds the approval, delivery, repair-related and settings flows, then repeats the public read checks against that used instance.

```bash
unshare -Urn sh -ec 'ip link set lo up; demo/tools/smoke.sh --fresh'
unshare -Urn sh -ec 'ip link set lo up; demo/tools/smoke.sh --mutate'
```

## Release runbook

Repeat this for every demo release:

1. Record the current protected `demo` tip as `DEMO_BASE` and the intended `main` commit as `MAIN_SHA` (full commit IDs). Start a feature branch at `DEMO_BASE`. For each refresh, merge the pinned main commit on that feature branch with `git merge --no-ff --no-edit "$MAIN_SHA"`. Preserve the root `.gitignore` from `DEMO_BASE`. Put demo-specific changes in `demo/` and `.github/workflows/demo-ci.yml`.

2. From the repository root at the committed PR head, check both ancestors and compare the shared tree with `MAIN_SHA`. Exclude the root `.gitignore` from that comparison and check it separately against the recorded demo base. All four read-only checks must exit zero:

   ```bash
   git merge-base --is-ancestor "$DEMO_BASE" HEAD
   git merge-base --is-ancestor "$MAIN_SHA" HEAD
   git diff --exit-code "$MAIN_SHA" HEAD -- . ':(exclude)demo/**' ':(exclude).github/workflows/demo-ci.yml' ':(top,exclude).gitignore'
   git diff --exit-code "$DEMO_BASE" HEAD -- .gitignore
   ```

3. Run `(cd demo && go vet ./... && go test -race ./...)` and both [isolated smoke commands](#smoke-checks). Open a PR targeting `demo`. Keep branch protections in place: require review and the **Demo** check from **Demo CI**, keep the PR up to date with `demo`, and do not bypass checks or push directly to `demo`. Check the exact reviewed PR head and its tested merge result. Demo CI runs on every PR to `demo` and every push to `demo`, including main-only refreshes. A maintainer uses **Create a merge commit**, never squash, to preserve the imported `main` ancestry. Demo commits do not flow back into `main`.
4. Wait for post-merge Demo CI on the exact landed `demo` SHA. In a clean detached worktree at that commit, repeat all four checks from step 2 using the same recorded pins, then build the client and simulator. For a local web client check, use the SDK in `app/.flutter-version`, run `flutter pub get --enforce-lockfile` and `flutter build web --release --no-pub` from `app/`, and verify the [landing and role walkthroughs](#try-admin-review-and-notifications) against a fresh isolated simulator. Verify the server address and both role links on narrow and wide screens. The existing demo host serves the simulator and its embedded landing page; the web build verifies the matching app.
5. Update the existing host using the [checksum and rollback procedure](#update-an-existing-demo). Record the landed SHA, toolchain versions, binary checksum, and both-role read-only verification result together.

## Cloud Deployment (DigitalOcean)

The public demo runs on a DigitalOcean droplet. Use the update procedure below
for an existing host; the first-deployment steps create a new one.

### Prerequisites

- `doctl` CLI authenticated (`doctl auth init`)
- SSH key registered in DigitalOcean (`doctl compute ssh-key list`)
- Note your SSH key ID for the commands below
- Cloudflare origin certificate files (`origin-cert.pem`, `origin-key.pem`) — see below

### Cloudflare Setup

One-time setup (certs are valid 15 years, reuse across deploys):

1. **Origin Certificate**: Cloudflare dashboard → SSL/TLS → Origin Server → Create Certificate
   - Hostnames: `*.cantinarr.com, cantinarr.com`
   - Validity: 15 years
   - Save as `origin-cert.pem` and `origin-key.pem` in the `demo/` directory (git-ignored)
   - **The private key is shown only once** — store it securely

2. **DNS Record**: DNS → Records → Add Record
   - Type: `A`, Name: `demo`, Content: `<DROPLET_IP>`, Proxy status: **Proxied** (orange cloud)
   - Update the IP each time you create a new droplet

3. **SSL Mode**: SSL/TLS → Overview → Set to **Full (Strict)**

4. **Authenticated Origin Pulls**: SSL/TLS → Origin Server → Enable **Authenticated Origin Pulls**

### Deploy

```bash
# Cross-compile the binary
cd demo
GOOS=linux GOARCH=amd64 go build -o cantinarr-demo .

# Create droplet ($4/mo)
doctl compute droplet create cantinarr-demo \
  --size s-1vcpu-512mb-10gb \
  --image ubuntu-24-04-x64 \
  --region sfo3 \
  --ssh-keys <YOUR_SSH_KEY_ID> \
  --tag-names demo \
  --wait \
  --format ID,Name,PublicIPv4,Status

# Upload binary and certs (replace IP)
scp cantinarr-demo origin-cert.pem origin-key.pem root@<DROPLET_IP>:/tmp/

# SSH in and set up everything
ssh root@<DROPLET_IP> << 'REMOTE'
# Move binary into place
mv /tmp/cantinarr-demo /usr/local/bin/cantinarr-demo
chmod +x /usr/local/bin/cantinarr-demo

# --- Systemd service ---
cat > /etc/systemd/system/cantinarr-demo.service << EOF
[Unit]
Description=Cantinarr Demo Server
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/cantinarr-demo
Environment=DEMO_SERVER_URL=https://demo.cantinarr.com
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable cantinarr-demo
systemctl start cantinarr-demo

# --- Nginx reverse proxy with Cloudflare origin certs ---
apt-get update && apt-get install -y nginx

mkdir -p /etc/ssl/cloudflare
mv /tmp/origin-cert.pem /etc/ssl/cloudflare/origin-cert.pem
mv /tmp/origin-key.pem /etc/ssl/cloudflare/origin-key.pem
chmod 600 /etc/ssl/cloudflare/origin-key.pem

# Cloudflare Authenticated Origin Pull CA cert
curl -so /etc/ssl/cloudflare/cloudflare-origin-pull-ca.pem \
  https://developers.cloudflare.com/ssl/static/authenticated_origin_pull_ca.pem

cat > /etc/nginx/sites-available/cantinarr-demo << 'NGINX'
# Cloudflare IP ranges — set_real_ip_from
set_real_ip_from 173.245.48.0/20;
set_real_ip_from 103.21.244.0/22;
set_real_ip_from 103.22.200.0/22;
set_real_ip_from 103.31.4.0/22;
set_real_ip_from 141.101.64.0/18;
set_real_ip_from 108.162.192.0/18;
set_real_ip_from 190.93.240.0/20;
set_real_ip_from 188.114.96.0/20;
set_real_ip_from 197.234.240.0/22;
set_real_ip_from 198.41.128.0/17;
set_real_ip_from 162.158.0.0/15;
set_real_ip_from 104.16.0.0/13;
set_real_ip_from 104.24.0.0/14;
set_real_ip_from 172.64.0.0/13;
set_real_ip_from 131.0.72.0/22;
real_ip_header CF-Connecting-IP;

server {
    listen 80;
    server_name demo.cantinarr.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    server_name demo.cantinarr.com;

    ssl_certificate     /etc/ssl/cloudflare/origin-cert.pem;
    ssl_certificate_key /etc/ssl/cloudflare/origin-key.pem;

    # Authenticated Origin Pulls — only accept requests from Cloudflare
    # Use "optional" initially; switch to "on" once CF propagates (~1 hour for new zones)
    ssl_client_certificate /etc/ssl/cloudflare/cloudflare-origin-pull-ca.pem;
    ssl_verify_client optional;

    # WebSocket support (download progress)
    location /api/ws {
        proxy_pass http://127.0.0.1:8484;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_read_timeout 120s;
        proxy_send_timeout 120s;
    }

    # SSE streaming (AI chat)
    location /api/ai/chat {
        proxy_pass http://127.0.0.1:8484;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_buffering off;
        proxy_read_timeout 300s;
    }

    # Default proxy
    location / {
        proxy_pass http://127.0.0.1:8484;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
NGINX

ln -sf /etc/nginx/sites-available/cantinarr-demo /etc/nginx/sites-enabled/cantinarr-demo
rm -f /etc/nginx/sites-enabled/default
nginx -t && systemctl restart nginx

# Firewall: SSH + HTTP/HTTPS only
ufw allow 22/tcp
ufw allow 80/tcp
ufw allow 443/tcp
ufw delete allow 8484/tcp 2>/dev/null
ufw --force enable
REMOTE

# Clean up local binary
rm cantinarr-demo
```

**Note on certs**: The origin cert/key files are valid for 15 years. Store them securely and reuse across droplet deploys — no need to regenerate each time.

### Verify

```bash
# Public health and both-role verification (read-only).
demo/tools/smoke.sh https://demo.cantinarr.com

# Confirm direct IP access is blocked (substitute the droplet's own address —
# `doctl compute droplet get cantinarr-demo --format PublicIPv4`)
curl --max-time 5 http://<droplet-ip>:8484/api/health  # should timeout

# After Cloudflare Authenticated Origin Pulls is enabled and nginx uses
# ssl_verify_client on, direct-origin HTTPS must reject a client certificate-
# free request.
curl -sk --noproxy '*' --max-time 5 \
  --resolve 'demo.cantinarr.com:443:<droplet-ip>' \
  https://demo.cantinarr.com/api/health  # expect nginx's missing-client-cert error
```

Cloudflare stamps its own `Last-Modified` on cached objects, so never read one
as a deploy timestamp — check the binary's mtime on the droplet instead.

### Update an existing demo

Use a clean, detached worktree at the exact landed `demo` SHA with successful
post-merge checks. Set `LANDED_SHA` to that full commit ID and `DEMO_SSH` to the
authorized SSH destination. Keep credentials out of the repository. Run the
following in Bash from the worktree root after the client and local smoke
checks. The existing host's service, proxy, certificates, and DNS stay in place.

```bash
set -euo pipefail
test "$(git rev-parse HEAD)" = "$LANDED_SHA"
test -z "$(git status --porcelain)"
go version
build_dir=$(mktemp -d)
(cd demo && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -buildvcs=false -o "$build_dir/cantinarr-demo" .)
expected_sha=$(sha256sum "$build_dir/cantinarr-demo" | awk '{print $1}')
printf '%s  %s\n' "$LANDED_SHA" "$expected_sha"

stage=$(ssh "$DEMO_SSH" 'mktemp /tmp/cantinarr-demo.XXXXXXXX')
scp "$build_dir/cantinarr-demo" "$DEMO_SSH:$stage"
staged_sha=$(ssh "$DEMO_SSH" "sha256sum '$stage'" | awk '{print $1}')
test "$staged_sha" = "$expected_sha"

running_checksum() {
  ssh "$DEMO_SSH" 'pid=$(systemctl show -p MainPID --value cantinarr-demo); sudo sha256sum "/proc/$pid/exe"' | awk '{print $1}'
}
previous_sha=$(running_checksum)
installed_sha=$(ssh "$DEMO_SSH" 'sha256sum /usr/local/bin/cantinarr-demo' | awk '{print $1}')
test "$previous_sha" = "$installed_sha"
printf 'Previous running SHA-256: %s\n' "$previous_sha"
ssh "$DEMO_SSH" "sh -es -- '$stage'" <<'REMOTE'
set -e
sudo cp -p /usr/local/bin/cantinarr-demo /usr/local/bin/cantinarr-demo.previous
sudo install -m 755 "$1" /usr/local/bin/cantinarr-demo.next
sudo mv -f /usr/local/bin/cantinarr-demo.next /usr/local/bin/cantinarr-demo
sudo systemctl restart cantinarr-demo
sudo systemctl is-active --quiet cantinarr-demo
REMOTE

running_sha=$(running_checksum)
test "$running_sha" = "$expected_sha"
demo/tools/smoke.sh https://demo.cantinarr.com
ssh "$DEMO_SSH" "rm -f -- '$stage'"
```

If a check fails after replacing the binary, restore the saved binary, verify
the running checksum equals the recorded pre-release checksum, and repeat the
public checks. Reuse `DEMO_SSH` and the recorded `previous_sha`. Keep the staged
artifact until the failure is understood.

```bash
set -euo pipefail
backup_sha=$(ssh "$DEMO_SSH" 'sha256sum /usr/local/bin/cantinarr-demo.previous' | awk '{print $1}')
test "$backup_sha" = "$previous_sha"
ssh "$DEMO_SSH" 'set -e
  sudo install -m 755 /usr/local/bin/cantinarr-demo.previous /usr/local/bin/cantinarr-demo.next
  sudo mv -f /usr/local/bin/cantinarr-demo.next /usr/local/bin/cantinarr-demo
  sudo systemctl restart cantinarr-demo
  sudo systemctl is-active --quiet cantinarr-demo'
restored_sha=$(ssh "$DEMO_SSH" 'pid=$(systemctl show -p MainPID --value cantinarr-demo); sudo sha256sum "/proc/$pid/exe"' | awk '{print $1}')
test "$restored_sha" = "$previous_sha"
demo/tools/smoke.sh https://demo.cantinarr.com
```

If the restored binary predates the read-only role probes, verify
`GET /api/health` and record that role verification is unavailable on that
build. Do not substitute login on the public instance during rollback.

### Tear Down

```bash
doctl compute droplet delete cantinarr-demo --force
```

Update the Cloudflare DNS A record when you create a new droplet with a different IP.

## Branding

The landing page uses round 4 Play Sun artwork by Julian Poidevin: the transparent `deliverables/play-sun/svg/lockup-horizontal-dark.svg` from `julian-poidevin/cantinarr-logo` at commit `010eebb`, with the outlined title-case lettering and sun-yellow i-dot. The SVG is embedded locally as `assets/lockup.svg`; bump its URL version when replacing it so browsers fetch the new artwork. The logo repository is not needed at runtime. Keep this export aligned with the main application’s transparent web assets in `branding/` when updating the demo.

The favicon keeps the small-size Play Sun geometry from the main application’s `branding/play-sun-small.svg`, with its charcoal tile omitted. Its transparent 48 × 48 PNG is embedded as `assets/favicon.png`. Regenerate it through the main application’s branding exporter, copy the resulting favicon here, and bump the landing page URL version when replacing it.
