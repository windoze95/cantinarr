# Demo server contract

This inventory describes the integrated demo. `buildRouter` in `main.go`
and the domain registrars own the exact methods and paths. Keep shared types,
wire shapes, and seeds in sync with this reference when updating the demo.

Package facts: single package `main`, module `github.com/windoze95/cantinarr-demo`,
go 1.25, port **8484** (`DEMO_PORT` overrides it for side-by-side local runs;
the deployed demo never sets it), chi v5 router. Allowed deps: chi v5, go-chi/cors,
golang-jwt/jwt/v5, gorilla/websocket, google/uuid, stdlib (incl. `embed`,
`image/png`). No new modules.

---

## 1. JSON rules (the whole game)

- Integer counters marshal as JSON **integers** (use int types, never float64).
- Fractional ratings (e.g. arr `ratings.value`) are float64 with a fractional
  value, or omitted — an int there blanks app screens.
- Arrays the app iterates are `[]` (empty slice), NEVER null. Initialize every
  slice.
- Error bodies are `{"error":"<message>"}` via `writeErr`, always
  `Content-Type: application/json`; exact message strings from the specs where
  documented (the app displays them verbatim).
- Field casing exactly as specced: Cantinarr API = snake_case; fake arr APIs
  (radarr/sonarr/chaptarr proxies) = camelCase.
- Saved upstream credentials are write-only; responses expose presence
  booleans. Demo-issued session and connect credentials, the admin-only Seerr
  key, and simulated flow codes are returned by their own API contracts.
- All seeded content must be public-domain works or fiction invented for the
  demo.

Helpers (types.go):

| Identifier | Semantics |
|---|---|
| `writeJSON(w, status, v)` | Marshal `v` with `Content-Type: application/json` and the status code |
| `writeErr(w, status, msg)` | Write `{"error": msg}` (JSON) with the status code |
| `queryInt(r, key, fallback) int` | Integer query param with fallback on absent/malformed |
| `strPtr(s) *string`, `intPtr(i) *int`, `boolPtr(b) *bool` | Pointer builders for seed data |
| `yearOf(date string) int` | Year from `"YYYY-MM-DD"`; 0 when unknown |

## 2. Shared constants (types.go / state.go)

Roles: `roleAdmin` = `"admin"`, `roleUser` = `"user"`.

Media types: `mediaTypeMovie` `mediaTypeTV` `mediaTypeBook` `mediaTypeMusic`
(= `movie`/`tv`/`book`/`music`).
Service types: `serviceRadarr` `serviceSonarr` `serviceChaptarr` `serviceLidarr`
`serviceSabnzbd` `serviceNzbget` `serviceQbittorrent` `serviceTransmission`
`serviceDeluge` `serviceRutorrent` `serviceTautulli` `serviceTracearr`
`serviceTdarr` `serviceJellyfin` `serviceEmby` `servicePlex`
`serviceAudiobookshelf`
(exact strings, lowercase). Media types describe media, service types describe
services — never conflate. Chaptarr and Lidarr have no global default; a
per-user pin chooses among explicit assignments. The watch-history providers are
`watchHistoryTypes()` (tautulli, tracearr; `isWatchHistoryType(st)`): admin
surfaces with a global default, never granted per user.

Media servers (`jellyfin`, `emby`, `plex`, `audiobookshelf`) are the types
Cantinarr manages user access on, outside arr routing. These instances have no
global default. Helpers in
types.go: `mediaServerTypes()`, `isMediaServerType(st)`,
`mediaServerKindFor(st)` (→ `mediaServerKindAccount` for
Jellyfin/Emby/Audiobookshelf, `mediaServerKindInvite` for Plex), and
`plexPublicAddress` (`https://app.plex.tv`).

Request statuses (every REST surface): `statusUnavailable` `statusRequested`
`statusPending` `statusDenied` `statusDownloading` `statusPartial` (`"partial"`)
`statusAvailable`. WS-only spelling: `wsStatusPartiallyAvailable`
(`"partially_available"`) — used ONLY on the `request_status_changed` WS event.
Sending `"partial"` over WS or `"partially_available"` over REST breaks the app.

Book formats: `bookFormatEbook` `bookFormatAudiobook` `bookFormatBoth`.

WS event name constants: `evtDownloadProgress` `evtRequestStatusChanged`
`evtDownloadsQueue` `evtArrQueueChanged` `evtRequestPending`
`evtRequestDecision` `evtIssueCreated` `evtIssueUpdated`
`evtAgentActionPending` `evtAgentActionDecided` `evtAgentAutoapprovalPaused`
`evtRemediationAutodispatchDisabled` `evtPlexAccessRequest` `evtPlexInviteSent`
`evtRequestQuotaChanged`. `media_availability_changed` refreshes the
affected availability and follow views.

Auth/session constants (`state.go`): `accessTokenTTL` 15 min,
`connectTokenTTL` 7 days, `refreshPrefix` = `"cnr1."`. See the seeded
connect credentials below.

## 3. Frozen seed IDs

### Instances (constants in state.go — use the constants, never re-type the strings)

| Constant | ID | Type | Name | URL | is_default | media_downloads | mappings |
|---|---|---|---|---|---|---|---|
| `instRadarr` | `radarr-1a2b3c4d` | radarr | Radarr | http://radarr:7878 | true | true | `/movies` → `/media/movies` |
| `instSonarr` | `sonarr-5e6f7a8b` | sonarr | Sonarr | http://sonarr:8989 | true | true | `/tv` → `/media/tv` |
| `instChaptarr` | `chaptarr-9c0d1e2f` | chaptarr | Chaptarr | http://chaptarr:8787 | **false — chaptarr is never default** | true | `/books` → `/media/books` |
| `instSab` | `sabnzbd-3f4a5b6c` | sabnzbd | SABnzbd | http://sabnzbd:8080 | true | false | `[]` |
| `instTautulli` | `tautulli-7d8e9f0a` | tautulli | Tautulli | http://tautulli:8181 | true | false | `[]` |
| `instRadarr4K` | `radarr-2b3c4d5e` | radarr | Radarr 4K | http://radarr-4k:7878 | **false — reached by grant** | true | `/movies-4k` → `/media/movies-4k` |
| `instSonarrAnime` | `sonarr-6f7a8b9c` | sonarr | Sonarr Anime | http://sonarr-anime:8989 | **false — reached by grant** | true | `/anime` → `/media/anime` |
| `instJellyfin` | `jellyfin-1f2e3d4c` | jellyfin | Jellyfin | http://jellyfin:8096 | **false — never default** | false | `[]` |
| `instEmby` | `emby-5b6a7988` | emby | Emby | http://emby:8096 | **false — never default** | false | `[]` |
| `instPlex` | `plex-0a1b2c3d` | plex | Demo Plex | https://plex.tv | **false — never default** | false | `[]` |
| `instQbittorrent` | `qbittorrent-4b5c6d7e` | qbittorrent | qBittorrent | http://qbittorrent:8081 | true | false | `[]` |
| `instTracearr` | `tracearr-8e9f0a1b` | tracearr | Tracearr | http://tracearr:3000 | true | false | `[]` |
| `instLidarr` | `lidarr-4d5e6f7a` | lidarr | Lidarr | http://lidarr:8686 | **false — lidarr is never default** | true | `/music` → `/media/music` |
| `instAudiobookshelf` | `abs-2c3d4e5f` | audiobookshelf | Audiobookshelf | http://audiobookshelf:13378 | **false — never default** | false | `[]` |
| `instTdarr` | `tdarr-3a4b5c6d` | tdarr | Tdarr | http://tdarr:8266 | true | false | `[]` |

`instQbittorrent` and `instTdarr` are stored in their API-key credential shape,
so their `/api/instances` rows carry `has_api_key: true`; every other row omits
the key. Submitting the other qBittorrent shape
(username + password) flips it, exactly like the real `applyQbittorrentAuthMode`.

`plexDemoMachineIdentifier` = `d3m0p1exmach1ne0000000000000001` — the Plex
Media Server the seeded Plex instance shares. `instJellyfin` shares libraries
`jf-lib-movies` and `jf-lib-shows`; `instEmby` shares every library (empty
list); `instPlex` shares sections `1` and `2`; `instAudiobookshelf` shares
`absLibAudiobooks` and `absLibPodcasts` (mediaapps.go).

Media-server instances carry `DemoInstance.MediaServerConfig`
(`PublicAddress`, `LibraryIDs`, `MachineIdentifier`, `AutoApprove`), nil for
every other type. Only `PublicAddress` ever reaches a requester.

New instance ids use the current format `<service_type>-<8hex>`. The canonical
media root is **`/media`** (`GET /api/instances/media-roots` → `["/media"]`);
arr file-path fixtures live under `/movies`, `/tv`, `/books` (arr-side) which
map to `/media/movies`, `/media/tv`, `/media/books` (cantinarr-side).

### Users

| ID | Username | Password | Role | Flags |
|---|---|---|---|---|
| 1 | `admin` | `demo` | admin | `PasswordEnabled` `PasskeyEnabled` `HasPassword` `AISharedEnabled` all true |
| 2 | `user` | `demo` | user | Approval required. Assigned both Radarr and Sonarr libraries, Chaptarr, Lidarr, Jellyfin and Audiobookshelf. Chaptarr and Lidarr are pinned defaults. Quality selection is enabled, with profile 2 and folder choice on the nondefault Radarr and Sonarr libraries. |
| 3 | `riley` | — (no password; connect-only) | user | `HasPendingInvite:true` (a live single-use connect token is seeded for riley), `PlexEmail:"riley@example.net"` and no share yet (drives the "Plex invites waiting" badge), `InstanceGrants = {plex:[instPlex]}`, `PasswordEnabled`/`PasskeyEnabled`/`HasPassword` false |
| 4 | `kid` | `demo` | user | A `contentpolicy.go` policy row limits US movie ratings to PG and TV ratings to TV-PG, hiding unrated titles and Horror. Assigned only default Radarr and Sonarr, with automatic folders and approval required. AI is enabled. Seeded requests: The General available, Charade pending. |

User 1 (`admin`) additionally holds `InstanceGrants = {emby:[instEmby]}` with
**no** Emby account, so the guide's "you already have an account" card has an
account named `admin` on that server to offer.

### Media-server accounts (mediaaccess.go)

Each media server holds a roster independent of Cantinarr. `instJellyfin`:
`jf-1 jellyfin-admin` (administrator), `jf-2 user`, `jf-3 morgan`,
`jf-4 sasha` (disabled). `instEmby`: `emby-1 emby-admin` (administrator),
`emby-2 admin`, `emby-3 jules`. `instPlex`: `plex-1 demoplex` (the owner),
`plex-2 casey`. `instAudiobookshelf`: `abs-1 abs-admin` (administrator),
`abs-2 user`, `abs-3 rowan`. Two Cantinarr links are seeded: user 2 ↔ `jf-2`
and user 2 ↔ `abs-2` (the latter is what the Listen links resolve against).

New users minted by connect-token get ids 5+ (`demoNextUserID`).

### Devices (one per real user; frozen ids)

| Constant | ID | User | Name | Platform |
|---|---|---|---|---|
| `seedDeviceAdmin` | `b1a9c8d7-0e2f-4a6b-8c1d-3e5f7a9b0c2d` | 1 | Admin's iPhone | ios |
| `seedDeviceUser` | `d4c3b2a1-5f6e-4d7c-9b8a-1f2e3d4c5b6a` | 2 | Pixel 9 | android |

Each device owns one stable `cnr1.<64hex>` refresh token (random per process;
never expires, never rotates).

### Connect tokens

- **Open in Cantinarr** uses `demoLandingAdminToken` for the seeded administrator (user 1).
- **Try as a household user** uses `demoLandingHouseholdToken` for the seeded household account (user 2).
- `demoConnectTokenStr` is the unchanged credential in previously published reviewer links. It is separate from the landing credentials and remains bound to the seeded household account (user 2).
- The three seeded role links are reusable and expire 10 years after seeding. Redemption uses the account bound to the credential and rejects it if the account no longer holds the expected role. No request input can override the account or role.
- One random single-use token → riley (backs `has_pending_invite:true`).

## 4. State accessors (state.go)

Shared data types:

```go
type DemoUser struct {
    ID int; Username, Role, Password string        // Password plaintext, never serialized
    PlexEmail string; PlexInvitedAt *time.Time; CreatedAt time.Time
    AISharedEnabled, HasPendingInvite, PasswordEnabled, PasskeyEnabled, HasPassword bool
    DefaultInstances map[string]string             // service_type -> preferred granted instance id
    InstanceGrants map[string][]string             // service_type -> instance ids (ADDITIVE access grants)
    RequireApproval *bool                          // nil = inherit global; &bool = per-user override
}
type DemoDevice struct {
    ID string; UserID int; Name, Platform, HardwareID string
    CreatedAt, LastSeen time.Time
}
type DemoInstance struct {
    ID, ServiceType, Name, URL, Username string
    IsDefault, MediaDownloads bool
    MediaPathMappings []map[string]string          // {"arr_path","cantinarr_path"}; never nil
}
```

| Identifier | Semantics |
|---|---|
| `allUsers() []*DemoUser` | Every account, id ascending |
| `userByID(int) *DemoUser` | Lookup or nil |
| `userByName(string) *DemoUser` | Lookup or nil |
| `createInvitedUser(name) *DemoUser` | Find-or-create: role user, no password, password/passkey disabled |
| `deleteUser(id) error` | Removes user + devices + tokens; `errUserNotFound`, `errLastAdmin` (self-delete check is the handler's job) |
| `withUser(id, fn func(*DemoUser)) bool` | Mutate user fields under the state lock (role, flags, DefaultInstances, RequireApproval, PlexInvitedAt…); false when absent |
| `setUserPassword(id, pw) bool` | Store password, `HasPassword=true` |
| `setUserPlexEmail(id, email) (changed, ok bool)` | Store email; a CHANGE clears `PlexInvitedAt` |
| `permissionsFor(role) []string` | Exact sorted permission lists (admin 20, user 7; see below); unknown role → `[]` |
| `userSummaryJSON(u) map[string]any` | One `GET /api/admin/users` element: id, username, role, permissions, created_at, device_count, has_password, password_enabled, passkey_enabled, `ai_shared_enabled`, `has_pending_invite`, plex_email, `child` always present; `plex_invited_at` only when set (`cpDecorateUserJSON`) |
| `userAuthJSON(u) map[string]any` | TokenResponse `user` object: id, username, role, permissions, password_enabled, passkey_enabled, plex_email, created_at, `child` (+ plex_invited_at only when set; `content_limits` only for a child). `GET /api/auth/me` additionally carries an explicit `content_limits: null` for a non-child |
| `deviceUpsert(userID, hardwareID, name, platform) *DemoDevice` | Reuse the user's device matching non-empty hardwareID, else new UUID device + fresh stable refresh token; empty name → `"Unknown Device"` |
| `devicesJSON() []map[string]any` | Admin device list, `last_seen_at` DESC, exactly six fields per row: id, user_id, username, device_name, created_at, last_seen_at |
| `revokeDevice(id) bool` | Remove device, kill refresh token (`refresh` then answers 401 `device has been revoked`); false when unknown |
| `deviceRevoked(id) bool` | Whether an id was revoked (requireAuth uses it to kill live access tokens) |
| `issueSession(u, d) map[string]any` | Full TokenResponse: fresh 15-min HS256 `access_token`, the device's STABLE `cnr1.` `refresh_token`, `user` (userAuthJSON), `device_id` |
| `refreshSession(token) (map[string]any, error)` | Echoes the SAME refresh token; errors `errDeviceRevoked` (`"device has been revoked"`) / `errInvalidRefreshToken` (`"invalid refresh token"`) — both 401 |
| `mintAccessToken(u, deviceID) (string, error)` | 15-min HS256 JWT (claims: user_id, username, role, device_id, exp, iat) signed `demoJWTSecret` |
| `parseAccessClaims(token) (*demoClaims, error)` | Validate an access JWT; `demoClaims{UserID int, Username, Role, DeviceID string}` |
| `mintConnectToken(username) (link string, expiresAt time.Time)` | Find-or-create user, set `HasPendingInvite`, 7-day single-use token; link `cantinarr://connect?token=<64hex>&server=<urlencoded demoServerURL>` (the demo always advertises DEMO_SERVER_URL; the request's `server_url` is not echoed — deliberate simplification) |
| `redeemConnectToken(token) (*DemoUser, error)` | Errors verbatim: `"connect token not found"` (including a missing account or mismatched seeded role) / `"this link has already been used"` / `"this link has expired"`; seeded role credentials stay reusable, generated invites are single-use |
| `instanceByID(string) *DemoInstance` | Lookup or nil |
| `allInstances() []*DemoInstance` | Stable seed order (radarr, sonarr, chaptarr, sabnzbd, tautulli, then created) |
| `withInstance(id, fn func(*DemoInstance)) bool` | Mutate instance fields under the state lock |
| `visibleInstances(u) []*DemoInstance` | Admin navigation: all. Requester: explicit assignments. Config advertises `assigned` and `request_default` separately, including for administrators. |
| `grantableServiceTypes() []string` | radarr, sonarr, chaptarr, lidarr, jellyfin, emby, plex, audiobookshelf |
| `effectiveInstanceFor(u, serviceType) *DemoInstance` · `effectiveInstanceIDFor(u, st) string` | Among explicit grants: valid per-user pin, then the granted global default, then first grant. No grant means no personal destination. |
| `grantedInstanceIDs(u, st) []string` | Live explicit grants of that service type; never nil. |
| `visibleInstanceIDs(u, st) []string` | Same explicit assignment set; never nil. |
| `userCanSeeInstance(u, id) bool` | Admin: any live instance. User: the instance is in their visible set for its type |
| `userInstanceGrants(u) map[string][]string` | Copy of the grant map, empty types omitted; never nil |
| `setUserInstanceGrants(userID, grants) bool` | Replaces exactly the listed service types; `[]` clears one |
| `grantInstanceToUser(userID, instanceID)` | Adds one grant, no-op when already held; never moves a default |
| `instanceGrantRows(serviceType)` | Every grant row for that service type (siblings included), sorted by user then instance |
| `setInstanceGrantUsers(instanceID, userIDs) error` | Replace-set for ONE instance; siblings untouched |
| `dropInstanceGrants(instanceID)` | Strips every grant pointing at a deleted instance |

Permission lists (lexicographically sorted, matching the real
`PermissionsForRole`):

- user (7): `["ai:chat","arr:browse","downloads:activity","mcp:access","media:discover","media:download","media:request"]`
- admin (20): `["admin:*","ai:chat","ai_tools:manage","arr:browse","arr:read","arr:search","credentials:manage","downloads:activity","downloads:manage","downloads:read","instances:manage","mcp:access","media:discover","media:download","media:request","monitoring:read","remediation:manage","requests:manage","system:read","users:manage"]`

**Locking rule:** `stateMu` guards the core store and every accessor above
acquires it internally. Domain files must NEVER lock `stateMu` directly, never
call an accessor from inside a `withUser`/`withInstance` callback, and must
guard their own domain-local maps with their own prefixed mutex (e.g.
`var reqMu sync.Mutex`).

**Seeding rule:** seed domain data in your own file's `init()` (or lazily).
Reference users/instances by the frozen ids/constants above — do NOT call
state accessors from `init()` (cross-file init order is not guaranteed).

## 5. Middleware & context (main.go)

- `requireAuth` — validates `Authorization: Bearer <jwt>`, checks device
  revocation, puts the `*DemoUser` in the request context. Errors (all JSON):
  401 `missing authorization header` / `invalid authorization format` /
  `invalid or expired token`.
- Public smoke can use the published demo credentials with Basic auth for
  exactly four query-free GETs: `/api/auth/me`, `/api/config`, `/api/requests`,
  and `/api/admin/requests/history` (admin only). No session, refresh token,
  device, or last-seen write is involved. The app keeps its regular login.
- `requireAdmin` — 403 `{"error":"permission denied"}` for non-admins. Mount
  after requireAuth: `r.With(requireAdmin).Get(...)` or a `r.Route` group with
  `r.Use(requireAdmin)`.
- `userFrom(r *http.Request) *DemoUser` — the authenticated user (never nil
  inside a requireAuth-wrapped handler).

**Mount rules for `register<Domain>(r chi.Router)` functions:**

1. Your register function receives the **authenticated** `/api` subrouter
   (requireAuth already applied) — exceptions: `registerAuth`, `registerWS`,
   and `registerMediaFiles` receive the public `/api` router
   (`registerMediaFiles` must apply `requireAuth` itself to
   `/media-files/coverage` and `/media-files/tickets`, leaving
   `GET|HEAD /media-files/download/{ticket}` public/self-authorizing).
2. Register full paths from the `/api` root (e.g.
   `r.With(requireAdmin).Get("/admin/issues", h)` or
   `r.Route("/admin/agent-actions", …)`). **Never** mount a bare
   `r.Route("/admin", …)` or any prefix another domain also owns — chi panics
   on duplicate mounts. Distinct full prefixes per domain only.
3. Admin gating is your job, per route, via `requireAdmin`.
4. The `/api` router pre-sets `Content-Type: application/json`; override
   explicitly for SSE (`text/event-stream`) and image bytes (MediaCover).

Register functions `main.go` mounts (must exist, exact names):
`registerConfig`, `registerUsersAdmin`, `registerContentPolicy`,
`registerExternalAddress`, `registerMediaAccess`, `registerDemoAvailability`,
`registerNotifications`,
`registerRequests`, `registerRequestsAdmin`, `registerBooks`, `registerMusic`,
`registerDiscover`, `registerTrakt`, `registerAI`, `registerAIAdmin`,
`registerIssues`, `registerRemediation`, `registerProposals`,
`registerInstances`, `registerDownloads`, `registerWatchHistory` (formerly
`registerTautulli`; serves `/api/watch-history/{id}/*` and the `/api/tautulli`
alias for both provider types), `registerMediaFiles` (public — see rule 1),
`registerSSO`, `registerAdminSettings`, `registerMediaApps`,
`registerRequestQuotas`, `registerDelivery`, `registerTVMatches`,
`registerBookDiscovery`, `registerHardcover`, `registerMusicDiscovery`,
`registerTdarr`, `registerSeerrAdmin`. `registerDownloads` mounts
`registerDownloadActivity`; `main.go` mounts `POST /metadata/presentation`
directly inside the authenticated group.
Two more mount on the PUBLIC `/api` router beside `registerAuth`:
`registerSSOPublic` (the unauthenticated OIDC/Plex flow halves) and
`registerArrWebhooks` (`POST /webhooks/arr/{id}` — Basic auth from an arr,
never a session), while `registerSeerrCompat` uses only its own `X-Api-Key`.
`GET /health` is public. `PUT /devices/push-registration/subscription`,
`POST /devices/push-registration/confirm`, and
`DELETE /devices/push-registration/binding` use a device binding capability
(`Authorization: Push …`); the authenticated app's transport choice is
`GET|PUT|DELETE /devices/push-registration`.
The public router also provides `registerAuth` and `registerWS`. (`registerPlex` is gone: the
real server deleted the `/api/admin/plex/*` console when Plex became an
instance, and `plex.go` is now only the shared PIN simulation.)
`registerInstances` also owns the proxy dispatcher `/instances/{instanceID}/*`
→ `handleRadarrProxy` / `handleSonarrProxy` / `handleChaptarrProxy` /
`handleLidarrProxy` (hook table, §7); the non-admin read allowlist selects
`api/v1` for chaptarr and lidarr.

`startSimulations()` in `main.go` starts the downloads snapshot ticker and
checks approved TV follows for newly aired episodes. Domain files must NOT
define it.

### Playable coverage and metadata presentation

- `/api/config` advertises `media_library_availability`,
  `media_user_import_explicit_linking`, `media_account_management`,
  `metadata_language_tags`, `instance_assignments`, `tv_library_navigation`,
  and `radarr_request_destinations`/`sonarr_request_destinations` as supported.
  Capabilities describe the surface; grants govern the current user's access.
  `apple_tv_remote` and `initial_instance_setup` are false in the demo.
- `media_server_config.availability_scan` contains `enabled` and an explicit
  list of video `library_ids`. `/api/admin/media-availability/{instanceID}/`
  serves `libraries`, `status`, and POST `scan`. Only selected libraries can
  contribute to the scan. The seeded Emby **Shows** scan contains two exact
  episodes of title `90005`; adding **Movies** includes title `3085`.
- `/api/admin/users/{userID}/media-availability` reads/replaces local
  `associations`. The seed grants user 2 Emby **Shows**. Explicit account
  links retire corresponding household grants atomically. Import reports
  `username_conflict` for a local namesake and never links it implicitly.
- `GET /api/requests/{tmdb_id}/status` keeps arr status and `availability`
  separate. Only authorized, currently selected libraries may contribute a
  `household` or `linked_account` source. An eligible unscanned source is
  unknown. Scan, grant, and follow changes emit `media_availability_changed`.
- `GET /api/media-servers/watch` returns a bare array of eligible Jellyfin
  and Emby sources. A current instance grant, enabled linked account, and
  public address are required. Each source reads its own accessible video
  inventory independently of scan selection, other sources, and arr status.
  A checked source gives `state: "missing"` or `state: "found"`; only `found`
  has `url`. `[]` means there was no eligible lookup, including content
  filtered by policy. Household grants add no login. Plex is not queried,
  and Audiobookshelf remains on `GET /api/media-servers/listen`.
- `POST /api/requests/preview` and create share movie/TV validation.
  `request_scope` records missing and initially satisfied catalog episodes
  for the approval queue and saved history. Approval rechecks the pinned
  destination and evidence without widening that receipt. An omitted mode,
  including `POST /api/requests/tv-library`, uses missing-only coverage
  without starting a follow. Explicit `library_copy` stays pinned to the
  chosen automation library regardless of playable coverage. Approved explicit
  missing-season follows only queue exact newly aired episodes from those
  seasons; POST `/api/requests/{requestID}/follow/stop` stops future work.
- `POST /api/metadata/presentation` takes 1–50 unique keyed exact catalog or
  native references. `metadata_language=fr` (including regional French tags)
  selects the seeded translation when available. Missing translations keep
  authorized source text; authorization failures return no batch metadata.

### Other app-facing route shapes

| Surface | Contract |
|---|---|
| `GET /api/requests`, `GET /api/admin/requests`, `GET /api/admin/requests/waiting` | Bare arrays. Waiting delivery is separate from the approval queue. |
| `GET /api/admin/requests/history` | Object with `requests` and `requesters` arrays and optional `next_before`. Saved decisions and effective destinations, independent of live availability. |
| `GET /api/requests/delivery-status`, `POST /api/requests/{id}/delivery`, `GET /api/requests/music-saved` | Saved delivery receipts, owner/admin actions, and the saved music collection. Subscribers have a format-scoped read only. |
| `/api/admin/{discord,telegram,webhook}-notifications` | GET/PUT/DELETE settings, POST `/test`; successful test responses say simulated. Push relay and real destination delivery are unavailable. |
| `/api/notifications/preferences` (GET and PUT) | Flat preference booleans plus read-only `server_policy` and the `plex_invite_sent` compatibility alias for `media_server_access`. PUT replaces legacy category values and preserves newer optional values omitted by older clients. |
| `/api/ai/{codex,grok}/*` and `/api/admin/ai/{codex,grok}/*` | Local status and simulated device flows; `/api/ai/chat` returns SSE with local replies and model fallback fixtures. |
| `/api/instances/{instanceID}/hardcover` and its `/device/*` and `/apply` routes | Admin per-Chaptarr connection settings, simulated device sign-in and sharing; requester trending and cover reads under `/api/discover/books`. Retired Open Library routes return `410` with `code: "catalog_retired"`. |
| `/api/admin/issues/{id}/*` and Sonarr queue/command reads | Recovery uses tracked download, episode-file, and matching import-history evidence. Verified ordinary and reviewed imports close with `resolution_kind: "arr_state_cleared"`. Removing queue rows alone cannot verify the import. |

`demoServerURL` (main.go) is the advertised base URL from `DEMO_SERVER_URL`
(default `http://localhost:<listen port>`). `demoListenPort()` is `DEMO_PORT`
when set, else `demoPort` (8484).

## 6. WebSocket hub (ws.go)

- `registerWS(r chi.Router)` — mounts `GET /ws` (Stage A mounts it; don't).
- `wsStartHub()` — starts the fan-out goroutine (main() calls it; don't).
- `wsBroadcast(event string, data map[string]any)` — every connected client.
- `wsToAdmins(event string, data map[string]any)` — admin connections only.
- `wsToUser(userID int, event string, data map[string]any)` — that user only.

`data` nil is sent as `{}`. Envelope is always `{"type": event, "data": {…}}`.
Use the `evt…` constants for event names. Payload gotchas:

- `download_progress.progress` is a **0..1 fraction**; REST/downloads-queue
  `progress` is **0–100**. Do not mix.
- `request_status_changed.status` uses `wsStatusPartiallyAvailable`
  (`"partially_available"`) for incomplete TV; REST uses `statusPartial`.
- `arr_queue_changed` needs BOTH `instance_id` and `service_type`.
- Audiences: `request_pending`, `issue_created`, `agent_action_*`,
  `plex_access_request`, `downloads_queue` → admins; `request_decision`,
  `plex_invite_sent` → the specific user; `issue_updated` → reporter AND
  admins; `download_progress`, `request_status_changed`, `arr_queue_changed`
  → broadcast.

## 7. Cross-domain hooks (you implement, everyone calls)

These functions MUST be exported by the named domain with these EXACT
signatures. Callers may invoke any of them; nobody else defines them.

**D3 discover** (owns the movie/TV/person catalog — port old-demo `data.go`):

```go
findMovie(tmdbID int) (*DemoMovie, bool)
findShow(tmdbID int) (*DemoShow, bool)
var demoMovies []*DemoMovie   // seed order = old-demo order (18 PD films)
var demoShows  []*DemoShow    // 7 fictional shows, tmdb 90001–90007, tvdb 390001–390007
discoveryPrefsSaved() bool    // true once seeded/saved (demo seeds SAVED)
discShowNetworkName(tmdbID int) string // the network a show airs on (TMDB detail, Sonarr document, Trakt object agree)
discLinkCredits()                      // init-time: derives every person's credits from the per-title extras table (data_credits.go)
```

Discover reads the kids domain's `cpMovieCerts` / `cpShowCerts` to emit
`release_dates[].certification` and `content_ratings`, and the arr domain's
`arrMovieReleaseMilestones` for the digital/physical release milestones, so
the title page, the Radarr calendar, and the policy decision agree.

**D1 media access (mediaaccess.go) + the shared Plex PIN flow (plex.go)**:

```go
plexBeginPin() (pinID int64, code, url string)   // mint a PIN the app polls
plexPollPin(pinID int64) (approved, found bool)  // approves on the 3rd poll; consumed once
plexServerChoices() []map[string]any             // the linked account's owned servers
msvAccountFor(userID int, instanceID string) *msvAccount
msvUserInviteState(userID int) *time.Time        // backs plex_invited_at, derived live
msvRosterFor(instanceID string) []*msvRemoteUser // the accounts the server itself holds
msvDropInstance(instanceID string)               // forget accounts on a deleted instance
```

`plexConfigured()` is gone with the `/api/admin/plex/*` console: whether media
access is configured is now "does a media-server instance exist", which
config.go asks with `isMediaServerType`.

**D7 arr (radarr + sonarr fakes)**:

```go
handleRadarrProxy(w http.ResponseWriter, r *http.Request, inst *DemoInstance, isAdmin bool, rest string)
handleSonarrProxy(w http.ResponseWriter, r *http.Request, inst *DemoInstance, isAdmin bool, rest string)
arrMovieReleaseDates(tmdbID int) (inCinemas, digital string)       // calendar dates, "" when no record
arrMovieReleaseMilestones(tmdbID int) (inCinemas, digital, physical string)
```

`rest` is the path after `/api/instances/{id}/` (e.g. `api/v3/movie`), query
string still on `r`. The proxy enforces the existing GET-only allowlists for
assigned requester libraries. Folder and quality-profile proxy routes are
admin-only; requester options expose the permitted choices.

**D8 chaptarr**:

```go
handleChaptarrProxy(w http.ResponseWriter, r *http.Request, inst *DemoInstance, isAdmin bool, rest string)
bookByForeignID(foreignID string) (*DemoBook, bool)
allBooks() []*DemoBook
chaptarrOnBookRequested(foreignID, format string)  // monitored + queue item + arr_queue_changed
chaptarrOnBookAvailable(foreignID, format string)  // downloaded + file ids + library digest flip
```

**D2 requests**:

```go
requestStatusForTmdb(tmdbID int, mediaType string) (status string, progress float64) // legacy default-library digest
```

Title-specific `/api/requests/options` binds opaque folder keys and
`destination_revision` to the requester, title and chosen instance. Existing
records return `existing_title_revision` instead of a folder picker.
`/api/requests/tv-library` keeps the native series and season numbers tied to
its own `revision`; a mapped request uses the same profile policy, approval
and dispatch as catalog TV. It accepts no new folder for an existing series.

Admin folder editors live under `/api/admin/request-settings/{service}/{instanceID}/destinations`
and `/api/admin/users/{userID}/request-settings/{service}/{instanceID}/destinations`.
Writes use the editor's revision as `policy_revision`. Per-user `/profiles`
edits use `allowed_profile_ids`. Policy and folder inventory are in memory.
`/api/admin/requests/{id}/destinations` reviews the pinned target and returns a
new revision for an override. Approval rechecks the requester's current grant,
content policy, profile, and target/folder before changing the request or queue.
An explicit or saved selection never falls back to a sibling.

`reqKickTitle` updates the fake arr queue on the pinned instance, then runs the
ticker: about 10 seconds Requested, 20 progress updates, and a terminal state.
TV completion imports only aired episodes in accepted seasons. Status,
downloads and progress are scoped by library and access; pending and denied
decisions are visible on the requester's selected seasons. Admin history saves
the original and effective folder independently of live availability.

**D6: none exported.**

**D9 music (data_music.go, music.go, arr_lidarr.go)**:

```go
handleLidarrProxy(w http.ResponseWriter, r *http.Request, inst *DemoInstance, isAdmin bool, rest string)
albumByForeignID(foreignID string) (*DemoAlbum, bool)   // alias-aware
allAlbums() []*DemoAlbum
lidCanonicalForeignID(foreignID string) (canonical string, aliased bool)
lidarrAlbumLiveStatus(foreignID string) string           // available | downloading | partial | requested | ""
lidarrOnAlbumRequested(foreignID string) bool            // monitor (and add) the record; never a second record
lidarrOnAlbumDownloading(foreignID string)               // queue item + grabbed history
lidarrOnAlbumAvailable(foreignID string)                 // files land, trackFileImported, recent-albums entry
musicResolveInstance(u *DemoUser, explicitID string) (*DemoInstance, int, string)
musicStatusFor(u *DemoUser, foreignID, instanceID string) (status, canonical string)
```

Music lifecycle: `reqCreateMusic` (requests.go dispatches `media_type: "music"`
to it), `reqAdminApproveMusic`, `musicRowLiveStatus` (the history overlay),
`musicStartSimulation` (requested → downloading → available, driven ONLY by
`arr_queue_changed {instance_id, service_type: "lidarr"}`). Music never emits
`download_progress` or `request_status_changed`; both key on a TMDB id and
production never sends them for music. `reqUpsertMusicRow` (requests.go) is
the book-row analogue without formats. Album and artist artwork are generated
400×400 PNGs served at `api/v1/mediacover/{album|artist}/{id}/<file>`, the
only image path the requester allowlist admits; no `remoteUrl` is ever emitted.

**D10 kids accounts (contentpolicy.go, data_policy.go)**:

```go
type cpPolicy struct{ MaxMovieRating, MaxTVRating, RatingRegion string; BlockUnrated bool; BlockedMovieGenres, BlockedTVGenres []int }
var cpMovieCerts, cpShowCerts map[int]map[string]string   // TMDB id -> region -> certification
cpPolicyFor(u *DemoUser) *cpPolicy          // nil for admins and unrestricted users
cpIsChild(userID int) bool
cpForgetUser(userID int)                    // on user delete
cpDescribe(p *cpPolicy) string
cpDecorateUserJSON(out map[string]any, u *DemoUser, explicitNull bool)
policyAllowsMovie(u, *DemoMovie) bool · policyAllowsShow(u, *DemoShow) bool           // TMDB-shaped surfaces
policyAllowsMovieRecord(u, *DemoMovie) bool · policyAllowsShowRecord(u, *DemoShow) bool // arr-shaped surfaces (record's US string, region-then-US fallback)
cpAllowsTmdb(u, mediaType string, tmdbID int) bool   // ids the catalog lacks are allowed; books/music always pass
cpKeepMovies · cpKeepShows · cpKeepItems · cpKeepGenres                                // never nil
```

Every surface that can name a movie or show calls one of these AFTER it has
rendered or matched (the demo has no shared cache; "post-cache" means
post-render, per request, never stored): discover lists, search, details
(`404 {"error":"not available"}` after the existing unknown-id 502), related,
person credits, genre lists, featured pages (`total_results` = served count),
the Trakt handlers, `reqCreateMovieTV` (`404 that title is not available for
this account`), `reqTmdbStatusHandler` (`200 unavailable, status_known true`),
`reqHistoryHandler`, every non-admin read in the Radarr and Sonarr fakes
(single record → `404 not found`, rows dropped from arrays and `records`), and
the canned AI router. Books and music carry no rating and are never gated.
Admins are never children in either direction (`409 admin accounts cannot be
kids accounts`, `409 turn off the kids account first`). Ratings are in-process
map reads that cannot fail, so the real server's 502/503 fail-closed branches
have no trigger here; the one rule that carries over is that a title with no
entry for the policy region is unrated, never "unknown, allow".

## 8. Catalog types (types.go — do not extend; supplement locally)

`DemoMovie` (TmdbID, ImdbID, Title, OriginalTitle, Overview, Tagline,
PosterPath, BackdropPath, ReleaseDate, Genres []DemoGenre, VoteAverage,
VoteCount, Popularity, Runtime, OriginalLanguage; methods `TraktID()` =
tmdb×10, `GenreIDs()`, `Year()`), `DemoShow` (TmdbID, TvdbID, ImdbID, Name,
Overview, Tagline, PosterPath, BackdropPath, FirstAirDate, Genres,
VoteAverage, VoteCount, Popularity, Status, Type, OriginalLanguage,
Seasons []DemoSeason — no season 0; methods TraktID/Year/SeasonCount/
EpisodeCount), `DemoSeason` (ID, SeasonNumber ≥1, Name, EpisodeCount,
AirDate, PosterPath, Episodes []DemoEpisode), `DemoEpisode` (ID,
EpisodeNumber, Name, AirDate, Overview, Runtime), `DemoBook` (ForeignID,
Title, AuthorName, AuthorForeignID, Overview, Year, Formats
map[string]*DemoBookFormat keyed ebook/audiobook; methods CanonicalBookID/
CoverPath), `DemoBookFormat` (Monitored, Downloaded, BookID, FileID),
`DemoPerson` (ID, Name, Biography, Birthday, Deathday, PlaceOfBirth,
ProfilePath, KnownForDept, Popularity, Gender, ImdbID, AlsoKnownAs,
CastCredits/CrewCredits []DemoCredit), `DemoCredit` (TmdbID, MediaType
movie|tv only, Character, Job, Department), `DemoGenre` (ID, Name),
`traktEpisodeID(showTmdbID, episodeNumber)` = tmdb×100+ep.

These are Go-side holders WITHOUT json tags — never `json.Marshal` one
directly; build the per-endpoint map/struct your spec documents (TMDB
snake_case vs arr camelCase).

## 9. Resolved design decisions (binding, verbatim)

- No register endpoint / invite code (dead surface); accounts come from seeds
  + connect links.
- Refresh tokens: opaque `"cnr1."+64hex`, never expire, never rotate, echoed
  back verbatim; 401 only for genuine revocation, 503 for faults.
- WS event `request_status_changed` uses `"partially_available"` ON THE WIRE;
  every REST surface uses `"partial"`.
- Seed discovery settings as SAVED: source `"tmdb_trending"`,
  `english_only:false`, `trakt_configured:true`.
- Instance IDs use the current `<service_type>-<8hex>` format (constants in
  contract.md).
- No rate limiting anywhere. Permissive CORS (AllowedOrigins `*`, allow
  Authorization header) — deliberate divergence so browser-hosted app builds
  can point at the demo.
- Middleware/handler errors all standardize on `application/json`.
- Trakt lists endpoint serves FLAT list objects (what the app parses), not the
  nested relay shape.
- Issue `media_type` is `movie|tv|book|music`; `AgentStep.kind` and run
  `stop_reason` use the server enums.
- external-settings-changes detail returns the BARE change object.
- media-files feature ENABLED (coverage always answers 200).

- Discover lists page for real: page size 20, `page` clamped to 1..500,
  truthful `total_pages`, an empty slice past the end; featured pages honour
  `page`, keep `source`, and report `total_results` as the served count (the
  real per-page quirk, mirrored on purpose).
- Browse filters honour the server's full allowlist per media type with the
  real 400 messages; `with_genres` comma = every id, pipe = any.
- Trakt `anticipated` pages by 10 (movies 1-10, 11-18, then `[]`); every Trakt
  item carries `ids.tmdb` (the app drops items without it).
- The fictional shows carry **no IMDb id** (`DemoShow.ImdbID == ""`): the
  synthesized `tt009000x` ids resolved to unrelated real titles. TV detail
  emits `external_ids.imdb_id: null`, Sonarr documents omit `imdbId`, Trakt
  show objects emit `ids.imdb: null`.
- The latest season of every returning show is anchored to process start so
  "Airing This Week" and the Sonarr calendar always have episodes; show 90007
  "The Lantern Society" premieres 45 days after start so "Coming Soon" has a
  premiere. Restarts re-anchor.
- `profile_path` is JSON `null` when unknown, never `""`.
- The Radarr and Sonarr documents carry a `qualityProfileId` that the same
  fake's `qualityprofile` route serves (6 = HD-1080p), so the Edit screens
  resolve a name; `PUT api/v3/movie/{id}` round-trips the whole document.
- Watch history: one fixture set rendered per provider type; Tautulli names
  no server (`server: ""`, `server_type: "plex"`), Tracearr names three.
- Setup checklist: 15 items; the `tautulli` key is kept (stored skips survive)
  but reads "Monitoring (Tautulli or Tracearr)"; skips live in `cfgSkipped`.
- Library calendars with live fixtures use process-relative dates. For tests,
  use a window around UTC today or read the seeded album's `releaseDate`.
  Historical film releases and catalog seasons retain their catalog dates.
- Kids accounts: see §7 D10. The kid's certifications for the real films are
  chosen for a visible split (7 of 18 films and 4 of 7 shows survive the
  seeded policy); GB values follow TMDB where TMDB has them.
- Music: see §7 D9. Seeded request rows: kids rows 8-9, music rows 10-14,
  `reqNextID` starts at 15. Music row 14 is approved and needs delivery
  attention (`metadata_unresolved` in its receipt). It is not in the
  decision queue and carries no book-specific `add_failure_reason`.
- `GET /api/requests/book-narrations` lists choices for the assigned library,
  work and native source book; a zero source book reads saved choices only.
  `POST` binds the opaque key to the same selection before saving one
  audiobook receipt. Format-wide submission rejects exact-selection fields.
  The exact receipt completes at search acceptance; live availability is
  verified against the selected copy's own file and edition. Pending exact
  selections never participate in format-wide deduplication or approval.
- `GET /api/requests/delivery-status?request_id=…&include_live=false` is a
  saved-only read. Admins may inspect it; non-admins need ownership or a
  subscribed book format and a current grant. A book waiter sees only their
  subscribed formats and has no delivery actions, by title or request ID.
  The main server lets a non-owner subscriber leave their own subscription;
  that action is not simulated here.
- `POST /api/requests/{id}/delivery` lets owners and admins retry eligible
  pending delivery in the requester's pinned library, or cancel pending intent
  without contacting that library. On a shared book, an owner's withdrawal
  preserves the remaining subscribers' formats; an admin cancels the job.
  Row 6 (`waiting_library`, `author_import`) can be cancelled. Row 14 can be
  retried or cancelled. Either action updates the saved row used on refresh;
  accepting an album search does not mean the files are available yet.
- Normalized book series, book title and recent reads, and music library
  artist, album status and recent reads use the selected library. The native
  book/music fixtures belong to the seeded Chaptarr and Lidarr; a newly
  added sibling has no copies of those records. Authorized Lidarr catalog
  browsing remains independent of library ownership. Album artwork is
  served as an authenticated raster response with `Cache-Control: no-store`.
- Book provider ids: `chapLockedBookJSON` states `goodreadsBookId`,
  `goodreadsWorkId`, `openLibraryWorkId`, `hardcoverBookId` and `links` the way
  Chaptarr's BookResource does (prefixed `gr:`/`ol:`). Values come from
  `chapProviderIDs` in data_books.go (Wikidata work ids for the real classics;
  the invented titles carry nulls, so the app shows them no Links line), and
  `book/lookup?term=<foreignBookId>` is an exact fetch of that record, like
  Chaptarr's local-library-first id lookup. Never invent an id: a wrong one
  opens a stranger's book.

Additional Stage A notes: the WS upgrader's `CheckOrigin` allows every origin
(consistent with the permissive-CORS decision); trakt artwork strings are
scheme-less `image.tmdb.org/t/p/w500/...` (the app prefixes `https://`; never
emit trakt.tv-hosted URLs); timestamps are Go `time.Time` → RFC3339.

---

## 10. Deliberate divergences from the real server

These are choices, not gaps. Each one is the honest answer for a server that
contacts nothing.

- **Federated sign-in never federates.** `/api/auth/oidc/*` and
  `/api/auth/plex/*` answer 503 with one verbatim sentence naming the demo.
  The admin configuration round-trips and reflects into `/api/auth/status`, so
  the sign-in screen and the settings screen always agree — except `sso_only`,
  which is refused outright (`ssoOnlyRefused`): a stored SSO-only would lock
  every visitor out of a server nobody can reconfigure.
- **Passkeys stay disabled**, and every ceremony half — begin *and* finish,
  plus setup-link and delete — answers the same 403. A 404 on the finish half
  would read as a broken server rather than a disabled feature.
- **Connection tests pass on shape alone.** `POST /api/instances/test` and
  `POST /api/admin/outbound-proxy/test` validate the candidate and return
  success; nothing is dialled. The Discord test says so in its own `detail`
  rather than claiming a message somebody could go looking for.
- **The Trakt image relay is absent on purpose.** The demo's Trakt rows carry
  TMDB-hosted image paths (`trakt.go`), so `/api/trakt/images/{host}/*` is
  needed by these fixtures.
- **Trending book covers reach web clients only.** `image_url` names
  `assets.hardcover.app`, which the web client rewrites to the same-origin
  relay this server answers with generated PNGs — the layering the real relay
  exists for. Native clients pass the URL through to the real CDN, where the
  demo's invented paths do not exist, and fall back to the book placeholder.
- **`hc:<id>` ids alias the seeded Chaptarr books.** A trending card's tap
  opens `/detail/book/hc:<id>`, so `hardcover.go` registers that id in
  `chapBooksByFID` against the same record the library already holds — the
  alias-to-canonical-sibling rule the book lookup already follows.
- **Books have no admin-browses-without-a-library bypass; music does.** The
  trending list is read through a Chaptarr instance's own Hardcover
  connection, so with no instance there is nothing to read and everyone is
  told so (403). Music discovery is public catalog metadata, so an admin may
  browse it before any Lidarr exists. Both mirror the real handlers.
- **Request allowances really charge.** `POST /api/requests` calls
  `rqCharge` before accepting; a spent allowance answers 429 with the
  `request_quota_exceeded` envelope and writes nothing. Counters are computed
  from spend timestamps, so they replenish on their own instead of drifting.
