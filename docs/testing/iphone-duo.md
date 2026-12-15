# iPhone Duo native verification (#701)

Run this on an authorized, already-equipped Mac using Apple's real Device Hub
and installed Duo simulator runtime. Native evidence is still **unverified**.
The hosted Xcode 27.2 attempt failed during simulator data migration, before
Cantinarr could launch. The local Flutter resize tests prove widget behavior,
not the native display transition or App Store compatibility.

## Start the synthetic service and app

1. Record the tested Git SHA, macOS, Xcode and simulator SDK versions/builds,
   device type, runtime version/build and UDID. Use a fresh Duo device in
   Device Hub and wait for the runtime to finish booting.
2. From `app/`, run `dart tool/duo_fixture.dart` in a separate terminal. This
   binds only to `127.0.0.1:8701`, serves invented titles and libraries, and
   records POST bodies and creations separately in its console. No request is
   sent upstream. Restart it between cases to reset the in-memory ledger.
3. From `app/`, use Flutter 3.47.4 and run
   `flutter pub get --enforce-lockfile`, then `flutter run --no-pub -d <UDID>`.
   This uses the normal app entry point. Use the fresh simulator for the cold
   install; no synthetic inputs are bundled.
4. Enter `http://127.0.0.1:8701`, tap **Connect**, and sign in with
   `duo-viewer` / `synthetic-only`. Check touch and keyboard access to both
   forms. Visit both Discover tabs, open a detail, return, and open Settings
   from navigation. Cold-relaunch the installed app on the same simulator;
   confirm it restores the synthetic session and can still open a title.

## Verify display continuity and the write

Run independently for **The Paper Observatory** (Movies) and
**Lantern Station** (TV Shows), starting with an empty ledger.

1. On the outer display, scroll Discover down to the title. Note a visible
   row/card and its position. Open it, scroll detail until the request dock
   is in view, and note its visible anchor. Open **Request** and select
   **Alternate library**, **Archive folder**, **Archive quality**, and for TV,
   **Most recent season**. Keep that sheet open.
2. Use Device Hub's native controls for **outer → inner portrait → inner
   landscape → outer**. At each stop verify the same branch, title, detail
   scroll anchor and open sheet with the original choices. Check clipping,
   safe areas (including the home indicator), scrolling and access to the
   buttons. If the controls or active display cannot be identified, record
   **BLOCKED** and the exact last observed state.
3. Confirm the same app PID at every stop. With the specific device UDID, use
   `xcrun simctl spawn <UDID> launchctl list | grep -F codes.julian.cantinarr`
   and record the PID of the app job, not a helper. Keep Flutter attached.
   Use a DevTools debugger logpoint in
   `app/lib/app.dart` at `_CantinarrAppState.didChangeAppLifecycleState` to
   record `state` without suspending the transition. Record any UIKit scene
   events available in the device console and note any debugger disconnect.
4. For each settled display, inspect `AppShell` and the open `AppSheet` in
   Flutter DevTools. Record their incoming constraints in Layout Explorer.
   At their build contexts, use a debugger logpoint/evaluation of
   `MediaQuery.of(context)` and `View.of(context).physicalSize` to record
   logical size, orientation, DPR, `padding`, `viewPadding`, and `viewInsets`
   (all four edges). Compare the observed drawer/sidebar to the shell's
   measured width and the 900-logical-pixel switch. Record what was measured;
   do not infer a transition from an expected display size.
5. Confirm the ledger still has zero POSTs/creations. Tap the sheet's
   **Request** once. Wait for the delayed response and status refresh.
   Require precisely one `POST /api/requests` followed by one `creation` line.
   Verify **Pending Approval**, then Back to the same scrolled Discover row
   and reopen to confirm status.

| Field | Movie | TV |
| --- | --- | --- |
| `tmdb_id`, `media_type` | `70101`, `movie` | `70102`, `tv` |
| `instance_id` | `movie-alternate` | `tv-alternate` |
| `destination_key` | `archive-folder` | `archive-folder` |
| `destination_revision` | `movie-alternate-r1` | `tv-alternate-r1` |
| `quality_profile_id` | `72` | `72` |
| TV-only fields | absent | `tvdb_id: 71002`, `season_scope: latest` |

On a reset TV fixture, also select exactly seasons 1 and 3 in detail. Open
review, cancel, and confirm zero writes and the same selection. Reopen review
and submit to **Archive folder** in **Default library**. Require one creation
with `seasons: [1, 3]`, `instance_id: tv-default`, `destination_revision:
tv-default-r1`, and no `season_scope`.

Repeat the connection, relaunch, navigation and one-write control on an
ordinary iPhone simulator, rotating via its supported orientation controls
while the sheet is open. Keep a private table with run/SHA, stop, device/PID,
lifecycle, logical dimensions/insets and local constraints, sidebar state,
visible anchors/options, POST/creation counts, and result. Record the exact
last successful step and blocker if native verification fails.
