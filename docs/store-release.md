# Store release playbook

`main` is the ongoing development branch. Short feature PRs merge there; one temporary
`release/X.Y.Z` branch freezes a release while development continues. Stable releases promote
artifacts already tested from that frozen commit. The server and native apps can ship independent
patches; a coordinated release records the exact combination rather than assuming equal version
numbers guarantee compatibility.

## Branches and audiences

| Source | Server image | iOS | Android |
|---|---|---|---|
| Green `main`, no release branch | `edge` | Public Beta + existing internal group | Open `beta` + closed `alpha` |
| Green `main`, release branch active | `edge` | Public publishing paused | Public publishing paused |
| Active `release/X.Y.Z` | `X.Y.Z-rc.<run>` | Manual dispatch to Public Beta + existing internal group | Manual dispatch of one AAB to `alpha`, `beta`, and owner `internal` |
| PR | Automatic `pr-N` image | On-demand Internal Only build | On-demand `internal` build |
| Stable `vX.Y.Z` tag | Tested candidate digest → `X.Y.Z`, `X.Y`, `latest` | Separate explicit submission | Separate explicit production promotion |

`latest` follows stable releases. Installing this workflow leaves its existing image in place;
the next deliberate stable release replaces it. Existing catalog installs keep using `latest`
and therefore follow stable releases too. Use `edge` to follow development.

### PR Docker previews

The Docker workflow builds and smoke-tests same-repository and fork PRs with
read-only permissions. After a successful run, the default-branch **Publish PR
preview image** workflow verifies the exact run attempt and its image artifact,
then checks GitHub for one current open PR before publishing `pr-N`. The listener
does not check out the PR or run its image. Missing, stale or ambiguous evidence
stops the publish and leaves any existing preview tag in place.

On rollout, the listener becomes active only after its workflow reaches `main`.
The PR's Docker run also needs the updated workflow to upload the attempt-specific
artifact. Update older PR branches from their base before rerunning the Docker
workflow with **Re-run all jobs**; artifacts from previous attempts are not reused.
Fork runs still require maintainer approval when GitHub marks them as awaiting approval.

### PR preview cleanup

The **Cleanup PR Docker Image** workflow runs hourly from the default branch with
read-only package access by default. Enable scheduled deletion only after a successful
default-branch dry run authenticates with the real `GITHUB_TOKEN` and verifies the GHCR
inventory. A local replay of public metadata is insufficient. Only the exact lowercase
value `true` for the repository Actions variable `CANTINARR_PREVIEW_CLEANUP_DELETE`
selects the scheduled job with package write access.

Both scheduled modes consider only PRs confirmed closed within the past 30 days (UTC).
They skip older, future, or invalid closure times and recheck the cutoff before deletion.
If no candidate on the page qualifies, cleanup skips the manifest scan.

Manual dispatch is independent of the variable, restricted to the default branch, and
defaults to a read-only dry run. Both manual dry runs and explicit manual deletion include
older closures.
Each workflow run rotates to a page of up to 100 candidates in PR-number order and deletes
at most three eligible versions. A version needs exactly one `pr-N` tag and a confirmed
closed PR. Cleanup retains SHA aliases and any digest referenced by another tag or its
nested image indexes, including previews for open or unknown PRs.

On the first eligible closure and before each deletion, cleanup checks every GitHub
Packages tag against its GHCR digest. It reads up to eight manifests in parallel and
reuses verified immutable children by digest. A stale connection permits one GET retry.
DELETE is never retried.

Cleanup stops on metadata errors, disagreement, or scan limits. A stopped run may have
already removed earlier eligible versions. If a preview remains, check the workflow log
and use a dry run to inspect that run's page. GitHub Packages does not provide a conditional
version delete, so a tag or PR change after the final checks can still race deletion.

There can be **only one** active release branch. Its existence gives it ownership of public
mobile betas and listing updates. Main keeps running CI and publishing `edge`; mobile/listing
workflows exit without publishing while frozen. Release-branch pushes run CI and build server
candidates, but hold mobile builds and listing changes until a manual workflow dispatch. This
lets a coordinated release verify its server candidate before the matching apps reach testers.
Before each upload, the workflow checks the
branch head and ownership again. TestFlight checks again after Apple processing, immediately
before its external review submission and group assignment. An obsolete queued build cannot overwrite a newer source.
If a freeze starts after a main mobile run begins, its remaining publishing steps are skipped
at the upload gate. A late freeze blocks completion evidence too. A skipped upload creates no
uploaded-build receipt and cannot start TestFlight distribution. Source changes, invalid release
ownership, and unreadable ownership state still fail the publishing check.
After deleting the release branch, main publishing resumes on its next relevant push or manual
dispatch. Public TestFlight and Play opt-in links stay the same.

## Docker build dependencies

The Docker image workflow configures Google's public Docker Hub cache,
[`mirror.gcr.io`](https://docs.cloud.google.com/artifact-registry/docs/pull-cached-dockerhub-images),
for both the Docker daemon and BuildKit. The daemon uses it when starting BuildKit and QEMU;
BuildKit uses it for Dockerfile base images. Image references stay canonical, and cache misses
fall back to Docker Hub. GHCR pulls and publishing use GHCR directly.

If a run fails pulling an image, check which step failed. A failure in **Set up Docker Buildx**
or **Set up QEMU** uses the daemon's `registry-mirrors` configuration; a failure during a build
uses `buildkitd-config-inline`. Both are configured in `.github/workflows/docker.yml`.

## Release procedure

Release workflows install Fastlane 2.241.2 with Ruby 3.3. CI and Play build checks
install Minitest 6.0.6 for their lane tests. TestFlight distribution installs
PyJWT 2.15.1 and cryptography 50.0.2 from binary wheels for App Store Connect
token signing. These are direct package pins; transitive dependencies are still
resolved at run time, not fully locked. Update the pins with the release-tooling
tests and verify the publishing workflows before shipping.

### Server-only patch while a phone build awaits review

Keep the submitted phone version/build, original stable tag, and archived candidate receipts
unchanged. Start the server patch from that stable tag and backport only its fixes; do not
pull unrelated main development into the patch or bump the native marketing version.

Once the previous server release is promoted and backmerged, its temporary freeze can be
replaced by the new server patch freeze. Update the new `release/X.Y.Z` ref and delete the
previous temporary release ref in one atomic Git push so mobile publishing never resumes
between freezes and two candidate owners never coexist. Verify the expected old ref before
the push and the single active freeze afterward. The submitted phone build remains identified
by its immutable source tag and archived receipt, rather than the temporary branch name.

Run exact-source CI, build and test the new server candidate, and record only `server_run`.
Identify the unchanged phone versions/builds and the compatibility checks actually performed
in the verification notes. Do not dispatch phone builds, listings, or store submission workflows
for a web/server-only correction. Promote a new patch tag after validation; never move the old tag.

### 1. Prepare and freeze

For a coordinated launch, merge preparation changes through normal CI with the current app
version and release notes. A native version bump on unfrozen main starts public beta builds,
so put the launch's version/release-notes PR on the release branch instead.

After fetching and verifying the selected main SHA and its green CI run, a maintainer creates
`release/X.Y.Z` at that SHA and pushes it. Do not create a permanent `dev` branch. Candidate fixes
go through PRs targeting the release branch; merge those fixes back to main through a PR as well.
Every source change invalidates the previous candidate combination and requires new builds and
verification. Keep unrelated features on main.

For an iOS production update, write the customer-facing What’s New text in the frozen
candidate’s `app/ios/fastlane/metadata/en-US/release_notes.txt`. Start with
`Cantinarr X.Y.Z` on its own line and describe the actual changes below it. TestFlight
`what_to_test.txt` is separate. The production workflow rejects stale notes before upload and
checks the exact editable version and its uploaded en-US text before submitting for review.

Merge the version/release-notes PR into the release branch. `app/pubspec.yaml` supplies the iOS
and Android marketing version; build numbers are allocated by each store workflow. The release
branch name supplies the server version. For the first coordinated 1.0 release, use
`release/1.0.0` and native version `1.0.0`. Routine server-only or app-only patches need not bump
the other component. Compatibility floors change only with the breaking change that requires
them and remain warn-only.

For a coordinated release, wait for that final commit's green CI and successful multi-arch
Docker candidate. Install its recorded digest in the test environment and verify server health
and the applicable upgrade checks before starting the phone builds. A later candidate fix
requires this step again; a server image from an older SHA does not prove the new candidate.
If no server build ran, dispatch it explicitly:

```bash
gh workflow run docker.yml --ref release/X.Y.Z
```

After server verification, manually dispatch the matching mobile builds and listings:

```bash
gh workflow run testflight.yml --ref main -f candidate=release/X.Y.Z
gh workflow run playstore.yml --ref release/X.Y.Z
gh workflow run storelisting.yml --ref main -f platform=ios -f ios_candidate=release/X.Y.Z
gh workflow run storelisting.yml --ref release/X.Y.Z -f platform=android
```

Run only the components being released. Candidate Android builds always go to both public testing
tracks and the owner-only internal track, even if a single-track dispatch option was selected.
Candidates intended for production use `completed`, not `draft`.
Candidate pushes never start these uploads automatically, including after a version bump.
The explicit dispatch is the maintainer's checkpoint for coordinating the components; each
workflow still verifies exact-source CI and current branch ownership before publishing.

### 2. Test and record the exact combination

Wait for **successful workflow completion and actual tester availability**, including the separate **Complete TestFlight** run. App Store/Play
processing or review can outlast an upload. Install the candidate image by digest on a test
server, install the recorded mobile builds on real devices, and run the applicable
[release and upgrade cases](testing/catalog/baseline-operations-release.md). Verify old app ↔ new
server, new app ↔ old supported server, and the candidate pair, including login/session retention,
passkeys, push, deep links, requests, and a populated database upgrade. Record failures and
unavailable environments explicitly.

Each successful component run retains a `*-release-record-<attempt>` artifact containing its
exact source SHA, version, build number or multi-architecture digest, run ID/attempt, and both
compatibility minima. Dispatch **Record release candidate** (`release-candidate.yml`) from main,
select those run IDs, and enter the verification actually performed. Omit components unchanged in
an independent patch, identifying the existing supported counterparts in the verification notes.
The workflow rejects failed, preview, mismatched-workflow, mixed-commit, or superseded candidates.
Its `release-candidate-<attempt>` artifact is the release's combined record.

Save this record with the release evidence. Actions artifacts expire after 90 days; a stable
GitHub Release automatically archives both the server receipt as `release.json` and the combined
`release-candidate.json`. The server tag selects the run named in that combined record, so a later
rebuild of the same SHA cannot silently replace the digest that was tested. For a mobile-only release,
retain the combined record with the release issue or other permanent release evidence.

### 3. Promote the selected builds

For a coordinated public launch, finish all candidate acceptance and store declarations first.
Use the selected builds for store review, arrange the stores' available release controls, and
keep the stable server tag unpublished until the apps are ready for the agreed launch window.
Then release the selected apps and promote that same candidate's server digest. Store review
and propagation can delay availability; verify actual installs before announcing completion.

From main, dispatch **Submit App Store Release** (`appstore-release.yml`) with the successful iOS
candidate **upload** `build_run` and `confirm=submit`. Confirm device acceptance, current declarations
and reviewer access first. Choose `mode=MANUAL` for a coordinated launch; the default
`AFTER_APPROVAL` starts release automatically on approval. Both make the version available to all
eligible users at launch without a phased rollout. See [App Store release](#app-store-release)
for status and release.

Dispatch **Publish Play Production Release** (`playstore-release.yml`) from main with the Android
candidate `build_run` and `confirm=publish`. It promotes that exact version code from alpha to
production without uploading another AAB. Repeating an already completed promotion is a no-op;
a newer production version prevents an older promotion. Verify Play review/publishing state and
that users can actually install the release.

For a coordinated release, **Publish stable Android APK** (`android-apk.yml`) checks
the 12 most recent stable GitHub releases daily, so a server-only patch does not hide an
Android build still in review. It uses the Android build recorded in each release's candidate manifest and waits until the exact version code is live on Play production. Then
it downloads the Play distribution-signed universal APK, verifies the certificate, package and
version, and attaches the APK and its SHA-256 checksum. PR and beta builds cannot publish an
APK. The optional `PLAY_APP_SIGNING_CERT_SHA256` repository variable pins the Play app signing
certificate, not the upload certificate. Set it if Play offers universal APKs signed with
different keys.

To attach immediately once both releases are live, or retry an older coordinated release,
dispatch the workflow from main with its existing `vX.Y.Z` tag. Reruns accept identical assets
and refuse to overwrite different ones. The workflow does not create releases or change the
latest server tag, so mobile-only promotions without a matching stable GitHub release do not
get an APK here. For the first UnifiedPush APK, test the actual release asset on Android
without Google Play Services: fresh install, working ntfy delivery and notification taps,
and in-place upgrade from an earlier Play-signed build.

For a server release, tag the tested candidate SHA:

```bash
git tag vX.Y.Z <candidate-sha>
git push origin vX.Y.Z
```

The Docker workflow requires a recorded candidate with this exact version and SHA, verifies
CI again, and promotes its existing multi-arch digest. It verifies every resulting tag, refuses
to replace an existing numbered image, and refuses to move `latest` backward, including after a
partial release. Only then does it create the GitHub Release and archive the server receipt
and combined candidate record. A prerelease archives its own published image receipt and
does not move `latest`. Verify the corresponding receipts appear with the release assets.
Rerunning the Docker workflow for a prerelease verifies the existing image against that
receipt and skips publication. If only the image or the release exists, or the receipt is
missing or conflicts with the image, the retry stops before pushing.

**Attach Release Binaries** requires green CI for the tag's exact commit and waits for the
archived image evidence. For a stable release, the server receipt must match the server
selected in the combined candidate record. The numbered registry tag must agree with the
recorded digest, which is the only index used for extraction. The workflow pulls each
architecture by its child digest and checks both the source revision and platform before
packaging. It verifies identical existing assets on retry and refuses to replace different ones.

If packaging needs a workflow repair after publication, dispatch the repaired **Attach Release
Binaries** workflow from `main` with the existing tag. This also works for older stable releases
with their original archived receipts and retained exact-commit CI evidence, even after
`latest` advances. A release missing its original image evidence, including a prerelease
published before receipts were archived, cannot use the numbered image tag as a substitute.
Recover the original evidence from the trusted publisher before retrying; leave the tag
and image immutable.

**Order by compatibility.** Ship additive server support first if old clients continue working.
If a server change raises the minimum app version, make the new app available in both stores
first, including Apple's approval and actual release, then release the server. Approval alone
is insufficient. New clients must continue working with supported old servers during rollout;
otherwise split the change into compatible stages. This keeps a self-hosted server upgrade from
requiring a mobile update users cannot obtain.

### 4. Close the release

Verify the GHCR digests, GitHub Release assets, store availability, and the recorded versions on
real installations. On the public App Store, verify both the version and its What’s New text.
Update [Umbrel](#app-catalogs) for the stable release. If the release branch gained fixes,
merge it back to main through a PR using
**Create a merge commit**. This retains the released commit and its tag in main's history,
so `git describe` on subsequent edge builds recognizes the release. Verify the candidate SHA
is an ancestor of main before deleting the release branch. Then dispatch
main's TestFlight, Play, and listing workflows once to resume immediately, or let the next
relevant push do it. Stable `latest` stays on the released version while `edge` continues forward.

Never move/delete a published version tag or replace its artifact. A bad release gets a new patch;
restoring a server requires the pre-upgrade database and matching encryption key when migrations
are not backward compatible. For an urgent patch during another candidate's freeze, finish or
abandon that candidate before opening the patch branch; two competing release branches fail closed.

### Failures and retries

All TestFlight uploads/submissions/listing writes share `testflight-deploy`; all Play writes share
`playstore-deploy`. They do not cancel an in-flight upload. GitHub concurrency keeps one running
and one pending member, so a later request can replace a pending request; inspect the selected
run and dispatch again if it was cancelled. These are publishing locks, not a durable job queue.

Robot sequences merges around the writes that still depend on the current source. Hold the
relevant ref through the Docker registry push, through all requested Play track commits, and
through listing writes. For TestFlight upload alone, wait for the accepted upload and its
receipt. Public Beta completion has separate guards for What to Test, beta review submission,
group assignment, and the completion receipt. Do not hold unrelated merges merely for store
processing or review. If a later guarded write is still required, recheck its source and
ownership before proceeding.

For example, Docker run `53179788013` was superseded by the `AGENTS.md`-only merge `0f93fdf`.
It correctly stopped before publishing, and that push did not trigger a successor. To catch up
`edge`, dispatch the stock Docker workflow on current `main` after its exact CI passes. Verify
the published revision and both architectures. Do not rerun the superseded run or move a
stable tag.

For TestFlight retry **Complete TestFlight** only, with `producer` set to the original successful
upload run ID. Dispatch from fresh protected `main`. An accepted main beta can recover after
changes limited to `AGENTS.md`, `README.md`, or Markdown under `docs/`. Completion uses the
original upload, exact CI and notes, and stops for a release freeze, a policy change, or a
newer or possibly overlapping upload. This exception does not apply to previews, candidates
or production. An upload predating the current evidence policy can still fail its policy
check. Never rerun the producer or dispatch a replacement just to complete it. A higher build
number cannot reopen a closed Apple train such as `1.4.2`. For a Play upload that reached alpha
before a later promotion failed, a fresh build run allocates a new version code. Only a fully
successful run is eligible for production.
Failed-job retries can use a receipt from an earlier successful job in that same run. Store
submissions never silently substitute a different build. If branch ownership or source changed,
dispatch the current source instead of retrying an obsolete one.

For Cantinarr `1.5.0 (460)`, obtain separate maintainer approval before any dispatch.
Confirm protected `main` is the single reviewed squash directly over the producer's commit,
both exact checkouts have green CI, and no completion receipt exists. If approved, dispatch
**Complete TestFlight** on `main` with `producer=53224736116`. Keep `main` on that squash
through completion. The exception expires at **2027-01-09 00:00 UTC**. A release freeze,
another possible upload or any change to `main` stops recovery.

This check uses the original first attempt's reviewed job, step times, artifact IDs, ZIP
sizes and digests, and original CI receipt ID. The previously reviewed high-resolution
step output ties those IDs to the two uploads even if logs are unavailable. Replacement
artifacts with identical contents cannot substitute. Apple's upload time was 51 seconds
after the successful upload step ended. Only that exact instant qualifies, and the unique
build lookup, direct record and complete iOS build history must agree on the build.
No other build gets extra time. Reconcile any partial writes in App Store Connect before
retrying completion. Remove the incident exception after completion or expiry.

## App catalogs

Image channels publish an amd64 and arm64 index, except `pr-N` previews, which are amd64.
The stable release determines when the catalog entries need a version update:

| Catalog | Release action |
|---|---|
| [Unraid Community Applications](https://github.com/windoze95/cantinarr-unraid), [Portainer](https://github.com/lissy93/portainer-templates), [CasaOS](https://github.com/IceWhaleTech/CasaOS-AppStore) | None; these track stable `latest`. |
| [TrueNAS](https://github.com/truenas/apps/tree/master/ix-dev/community/cantinarr) | Its catalog bot updates the required version pin. |
| BigBear | Its required version pin was updated by a catalog bot. The last known entry was `apps/cantinarr/` in `bigbeartechworld/big-bear-universal-apps`; verify the current upstream entry before relying on it. |
| [Umbrel](https://github.com/getumbrel/umbrel-apps) (`cantinarr/`) | Open a small PR for each stable release updating `version` and the image `tag@<multi-arch index digest>`. Read the digest with `docker buildx imagetools inspect ghcr.io/windoze95/cantinarr:<tag>`. Keep `releaseNotes` empty while the [initial listing PR](https://github.com/getumbrel/umbrel-apps/pull/5998) is unmerged. |

When a change affects the published port, `/config` volume contract, or an environment variable
offered to admins, update the separate Unraid template and open matching PRs for the other five
catalogs as part of that change. Note the companion changes and any unavailable upstream in the
Cantinarr PR because its CI does not check those repositories. For a TrueNAS variable rename,
change the question label and emitted environment variable while preserving the `variable:` key
that stores existing answers. Get the Cantinarr maintainer's approval for the text before
commenting on an external catalog PR.

The Unraid template lives separately because the Community Applications scanner walks every `*.xml`
and would flag Flutter's Android resources as `not_unraid_application`. The catalog rereads the
template independently of Cantinarr releases.

## Test a PR on a phone

Automatic PR checks build the server preview and, when Android plumbing changes, an Android
build-only artifact without store/signing credentials. Signed mobile previews are on demand:

1. Review the PR's **full current head SHA**, including build scripts and dependencies. This is
   deliberate authorization to build that code with signing/upload credentials, including for a
   fork; approving an ordinary fork CI run alone does not authorize a signed build.
2. Wait for CI on its current merge checkout. Dispatch **Test a PR on my phone**
   (`mobile-preview.yml`) from **main** with `pr_number`, `reviewed_sha`, and `platform`.
3. The workflow resolves that exact PR merge SHA, verifies CI's checkout receipt, checks the
   maintainer's repository permission, and rechecks head/merge identity before upload. A head or
   base change needs fresh CI and a new dispatch. A conflicted, closed, or draft PR is refused.
4. Install from the owner-only internal audience. The tester notes identify the PR and SHA;
   connect it to the matching `pr-N` server image when testing coordinated changes.

An iOS preview is exported with `testFlightInternalTestingOnly=true`; Apple prevents it from
reaching external testers or the App Store. Completion writes its test notes but skips external distribution, and
production selection also rejects preview receipts. Android previews upload only to `internal`;
production selection accepts only successful candidate branch runs, never phone-preview runs.

These use the existing app IDs, so each phone has one installed Cantinarr build at a time. After
preview testing, select the desired public/candidate build in TestFlight. Android internal testers
cannot simultaneously receive open/closed test builds; candidates are therefore also copied to
internal. To return the owner to current main outside a freeze, dispatch Play from main with
`track=internal` (a fresh higher version code), or leave the internal test and rejoin the public beta.
Public testers' enrollment is unchanged.

### Owner-only audience setup

- TestFlight: the existing **Cantinarr Testers** internal group contains only the owner and uses
  automatic distribution for Xcode builds. Keep that membership owner-only and leave all external
  groups/public links in place. Do not add another internal group that auto-receives PR builds.
- Play: **Internal testing → Testers** selects only **Cantinarr Owner**, an email list containing
  the owner's Google account. Existing closed/open tester lists remain separate. The owner joins
  at <https://play.google.com/apps/internaltest/4701092996294643927>.
- GitHub: the `mobile-preview` environment allows the `main` branch and carries environment
  variable `MOBILE_PREVIEW_READY=true` after both audiences are verified. The workflows refuse
  previews without that flag. Clear it before altering internal audiences and re-audit membership
  before enabling it again. No personal email addresses or signing material belong in the repo.

Both store pipelines use the SDK in `app/.flutter-version`, install the committed `app/pubspec.lock` with
`flutter pub get --enforce-lockfile` and build with `--no-pub`. Dependency or package
hash drift fails the install instead of changing the versions being shipped.
SDK version and lockfile changes also trigger the Android build-only PR check.

## Android (Google Play)

### Pipeline

`.github/workflows/playstore.yml` runs on `main` and `release/**` pushes that touch Android-relevant
`app/**` paths (web/ios/desktop subdirs, tests, dev tooling, and markdown excluded), and on manual dispatch (inputs: track
`both` (default, open + closed testing)/`beta` (open testing)/`alpha` (closed testing)/`internal`,
release status `completed`/`draft`).
Release-branch push runs stop at source selection; candidate builds require manual dispatch.

0. A `gate` job waits for the `CI` run on that exact commit and fails the workflow if it isn't
   green, so nothing is built or uploaded from an unproven commit. The build-only PR check is
   exempt (it uploads nothing).
1. Version code = max version code across all Play tracks + 1 (`next_build_number` lane in
   `app/android/fastlane/Fastfile`); version name = `pubspec.yaml` version minus the `+` suffix.
2. The AAB is signed with the upload keystore from the `ANDROID_KEYSTORE_*` secrets and attached
   to the run as an artifact — every run, upload or not.
3. With `PLAY_SERVICE_ACCOUNT_JSON` set, the `beta` lane uploads the AAB once to **alpha**
   (closed testing), then copies that exact release to **beta** (open testing) without uploading
   the bundle again. Both groups receive the same version code and release notes. The workflow
   passes its build number as `PLAY_VERSION_CODE` so promotion cannot select another release;
   `draft` stays draft on both tracks. Either publishing step failing fails the workflow; if
   promotion fails, the successful closed-track upload remains in Play.
   Manual dispatch can target a single track: `beta`, `alpha`, or `internal`. Without credentials, an ordinary main
   beta build can remain artifact-only; candidate and phone-preview delivery fail closed.

Runs are serialized (`concurrency: playstore-deploy`) because two concurrent runs would compute
the same version code. The Play workflow also runs
`ruby scripts/tests/test_playstore_release.rb` (from the repo root) against Fastlane with an
in-memory Play client, including on build-only PRs. This verifies distribution to both tracks,
single-track dispatch, release notes, draft status, exact version selection, and failure handling
without store credentials or a live upload.

### Push (Firebase)

Android push needs two Google artifacts, deliberately kept apart:

- **`app/android/app/google-services.json`** — committed in this repo. Firebase project
  identifiers for the registered Android app (`codes.julian.cantinarr`); not a secret. Self-built
  APKs against a different backend swap in their own Firebase app's file.
- **The FCM service-account key** — the send credential. It never lives in this repo: it belongs
  to the push gateway's deploy secrets (see the push-gateway repo's `docs/FCM-SETUP.md`, which
  also covers the Firebase-console walkthrough and the Play-key-vs-FCM-key trap).

Store impact: include the `firebase-messaging` SDK, device and user identifiers, push tokens,
notification content, and the configured gateway in the **Data safety** reassessment below.
The community relay receives delivery data and keeps device registrations and delivery records,
including notification titles. Check the privacy policy against the current relay behavior before
the next console submission.

### Signing material

| Secret | Contents |
|---|---|
| `ANDROID_KEYSTORE_BASE64` | base64 of `upload-keystore.jks` |
| `ANDROID_KEYSTORE_PASSWORD` / `ANDROID_KEY_PASSWORD` | keystore/key password (same value; PKCS12) |
| `ANDROID_KEY_ALIAS` | `upload` |
| `PLAY_SERVICE_ACCOUNT_JSON` | Google Cloud service-account JSON key with Play publish access |

The keystore is only the Play **upload key** — Google Play App Signing holds the actual app
signing key, so a lost upload key is recoverable (Play Console → "Request upload key reset").
The `.jks` and password live outside the repo; back them up to a password manager.
Never commit either; `app/android/.gitignore` already
ignores `key.properties` and `*.jks`.

### One-time Play Console setup (human)

1. Register a Google Play developer account (one-time $25) at play.google.com/console.
2. Play Console → **Create app** — name `Cantinarr`, app (free). The package name binds as
   `codes.julian.cantinarr` on first upload and can never change.
3. Download the `.aab` artifact from any **Deploy to Play Store** run. The very first bundle of a
   new app must be uploaded by hand (the publisher API can't create it): Testing → Closed testing
   → Manage the pre-made "Closed testing - Alpha" track → create release → upload the AAB. Accepting Play App Signing
   here enrolls the upload key.
4. Google Cloud console: pick/create a project → IAM & Admin → Service accounts → create
   (e.g. `play-publisher`) → Keys → add a JSON key.
5. Play Console → Users and permissions → Invite new users → the service account's email →
   grant release permissions (releases to testing tracks) or Admin.
6. `gh secret set PLAY_SERVICE_ACCOUNT_JSON < key.json` enables automatic uploads. The pipeline
   defaults to both open and closed testing; a new app still completing its closed test must
   explicitly target `alpha` until production access is approved and its open testing track is ready.
7. Finish the listing prerequisites in the console before promoting beyond testing: store
   listing (copy + graphics), data safety form, content rating questionnaire, privacy policy URL.
8. Closed testing → Testers: add an email list or Google Group and share the opt-in link.
9. For native Android passkeys on a deployment: after Play App Signing is enrolled, copy the
   **app signing key** SHA-256 from Play Console → App integrity into the server's
   `CANTINARR_ANDROID_CERT_SHA256_FINGERPRINTS` (the upload key's fingerprint is the wrong one —
   Google re-signs distribution builds).

Personal developer accounts created after Nov 13, 2023 must run a closed test with **12+ opted-in
testers for 14 continuous days** before they can apply for production access (the closed alpha track
satisfies this; the console dashboard tracks progress and then offers a production-access
questionnaire). Cantinarr has completed this requirement and received production access.

### Open beta

Google's [open-testing track ID is `beta`](https://developers.google.com/android-publisher/tracks).
After production access is approved, Play Console → Testing → Open testing needs its own country
selection and tester settings. Add the latest signed, CI-green bundle from the library, preview
and confirm the release, then send the changes for review from Publishing overview. A draft or
an upload alone does not make the open test available; verify the release is available to testers
after Google's review (and publish approved changes if managed publishing is enabled).
If the track is paused, choose **Resume track** and send its activation from Publishing overview
for review too. Confirm the track is **Active** and the release is available before advertising
the beta; a paused track does not deliver installs or updates.

The production download is <https://play.google.com/store/apps/details?id=codes.julian.cantinarr>.
Use that destination for normal installation links and prompts. Beta enrollment is optional
and belongs in tester instructions, not the production acquisition flow.

The tester opt-in link is <https://play.google.com/apps/testing/codes.julian.cantinarr>. Open
testers join there without an email-list or Google Group invitation. Eligible public-beta-owner
builds go to both open and closed testing automatically. Keep the existing **alpha** track
active during the transition: existing closed testers continue receiving the same builds
without needing to change enrollment. Retiring closed testing is a separate deliberate change
after the transition. Production releases remain a separate decision.

## Store listings (both stores)

Listing copy, graphics, and screenshots are code, managed with fastlane's layouts:

Mobile build notes come from the exact source checkout selected for that upload. Update
Android `changelogs/default.txt` and iOS `app/ios/fastlane/what_to_test.txt` when the build's
user-visible behavior changes. The publishing workflow validates nonempty notes and store
character limits before building the binary. Version headings come from the actual build,
so keep handwritten version headings out of these source files. Play candidates carry
readable notes through promotion to production; TestFlight adds the actual build number. Owner-only
previews append their reviewed PR and commit identity after the meaningful notes. Production
and public beta notes do not replace the changelog with internal channel metadata.

- Play: `app/android/fastlane/metadata/android/en-US/` — `title.txt` (30 chars max),
  `short_description.txt` (80), `full_description.txt` (4000), `changelogs/default.txt`
  ("what's new", rides along with every AAB upload), `images/icon.png` (512×512),
  `images/featureGraphic.png` (1024×500), `images/phoneScreenshots/`, `images/tenInchScreenshots/`.
- App Store: `app/ios/fastlane/metadata/en-US/` — `name.txt` (30), `subtitle.txt` (30),
  `description.txt` (4000), `keywords.txt` (100), `promotional_text.txt` (170),
  `release_notes.txt`, `support_url.txt`, `marketing_url.txt`, `privacy_url.txt`,
  `copyright.txt`; categories in `app/ios/fastlane/metadata/{primary,secondary}_category.txt`;
  screenshots in `app/ios/fastlane/screenshots/en-US/`. Fastlane infers device class from
  pixel size: 1320×2868 for iPhone 6.9", 2064×2752 or 2752×2064 for iPad 13", and
  1398×2034 or 2853×2007 for the two iPhone Duo placements.

`.github/workflows/storelisting.yml` pushes the listings to both consoles whenever a merge to
unfrozen `main` touches those paths, or via manual dispatch with a platform picker. Changes on
the active `release/X.Y.Z` require manual dispatch.
The same branch-ownership and exact CI gates apply, and writes share each store's publishing lock.
Main listing changes wait during a candidate freeze. Play sync is skipped
gracefully until `PLAY_SERVICE_ACCOUNT_JSON` exists; App Store sync runs `fastlane metadata` on protected main only.
For a candidate use `platform=ios` with `ios_candidate` on main. Dispatch Play separately
on the candidate branch.

### Screenshots

The iPhone 6.9", iPad 13", Play phone, and Play 10" tablet captures use the screenshot harness.

The original screenshot profiles intentionally have no Music tab or Music module in their navigation.
Preserve that configuration when refreshing their UI or adding the separate Music screenshot: the different navigation
demonstrates that Cantinarr adapts to service access and Discover visibility settings. The shared
profile hides Music explicitly, since admins can browse its catalog without Lidarr. Only
`shot=music` clears that setting and enables Lidarr; keep it out of the shared profile.

1. `app/test/preview/screenshot_main.dart` boots the real app with a stubbed backend that returns
   rich demo data (same pattern as `preview_main.dart`, never shipped).
2. With the pinned Flutter SDK, run `cd app && flutter pub get --enforce-lockfile`, then
   `flutter build web --release --no-pub -t test/preview/screenshot_main.dart -o build/web_screens`.
3. Serve `build/web_screens` (e.g. `python3 -m http.server 8787 -d build/web_screens`) and run
   `cd app/tool/screenshots && npm install && node shoot.js http://localhost:8787 out`.
   `shoot.js` drives system Chrome via Playwright at the capture pixel sizes (viewport ×
   deviceScaleFactor): iPhone 6.9" 1320×2868, iPad 13" 2064×2752, Play phone 1080×2400,
   Play 10" tablet 1600×2560. Routes and per-shot interactions live in `routes.js`.
   To capture only Music, append an empty device filter and `music`:
   `node shoot.js http://localhost:8787 out '' music`.
4. When refreshing a shot, replace its corresponding file in the Fastlane directory above.
   Capture numbering can differ from listing order, so use the committed slot for that shot.
   For iOS, update the reviewed dimensions and SHA-256 in
   `app/ios/fastlane/screenshot_gallery.txt` and the gallery fixture in
   `scripts/tests/test_appstore_release.rb`. The listing workflow syncs the committed directories.

The stores cap what they will show: **10 screenshots per App Store display set, 8 per Play
device type**. A shot's `skip` list in `routes.js` controls which capture profiles include it.
The script numbers captures per device after skips. Demo dates (calendars, import times) are
anchored to the run date because Releases and Recently Added filter by recency.

The App Store iPhone 6.9" and iPad 13" listings both use Music in slot 3. The iPad set uses
landscape for slots 1–5 and portrait for slots 6–10. The Play phone and 10" tablet listings
both use TV Library in slot 5 and Music in slot 8.

The iPhone Duo listing uses the two branded simulator captures in
[`branding/storefront/ios-duo/en-US/`](../branding/storefront/ios-duo/en-US/README.md).
Fastlane uploads them to one `APP_IPHONE_DUO` set, with `iphoneduo_01_outer_portrait.png`
first and `iphoneduo_02_inner_landscape.png` second. The Play listing has only the phone and
10" tablet galleries. Both iOS listing callers read the manifest and originals as regular Git
blobs at the selected SHA. They skip matches and compare paginated ordered relationships
with direct records, globally unique IDs, dimensions, sizes, names, completion and checksums.
Stable drift must survive 100 seconds of fresh reads before targeted repair. Never blanket-retry
an upload. Missing display sets (especially Duo), unexpected assets or ambiguous partial writes
require reconciliation first. Every iOS metadata sync checks the
complete reviewed `en-US` gallery before writing and stops if the editable version, or the
live version a new editable version would inherit, has an unexpected screenshot set.
After sync and again before submission, Fastlane verifies the selected editable version's
screenshot order, processing state, and original-file checksums.

The Downloads screenshot uses the Content view, with artwork and progress grouped by title.

Music uses the real album selection from the README, captured from ListenBrainz on 2026-09-26.
`app/tool/screenshots/music.js` records each Cover Art Archive URL and caches the image in the
system temporary directory before capture. A failed cover fetch stops the capture. These catalog
covers are separate from the public demo's CC0 fixtures; they are not claimed as public domain.

The Play 512 icon and the 1024×500 feature graphic derive from the committed 1024px icon art
(`app/ios/.../appicon.png`, `app/assets/splash_icon.png`).

## iOS (TestFlight / App Store)

### Pipeline

`.github/workflows/testflight.yml` auto-deploys to TestFlight from the public-beta owner for iOS-relevant `app/**`
changes on unfrozen main (web, Android, desktop, tests, dev tooling, Markdown, and store-listing
metadata/screenshots are excluded). Listing copy syncs separately via `storelisting.yml`.
It opens with a `gate` job that waits for the
`CI` run on that exact commit and fails if it isn't green, so no IPA is even built from a commit
the suite hasn't passed — an upload is irreversible and burns a build number permanently.
The `next_build_number` lane in `app/ios/fastlane/Fastfile` reads every page of iOS builds
across all marketing versions and chooses the highest build number + 1. Expired, processing,
and failed uploads remain counted; a marketing version bump never resets the counter.
Historical dotted build numbers contribute their leading integer, so the next integer exceeds
them too. Signing is manual via the `IOS_DIST_CERT_*` and
`IOS_PROVISIONING_PROFILE_BASE64` secrets (team `2M54LKDR89`, bundle `codes.julian.cantinarr`).
Capability/entitlement changes invalidate the provisioning profile — regenerate it and update the
secret.

### Reaching testers

Uploading a build reaches nobody outside the team on its own. The internal group **Cantinarr
Testers** was created with "Enable automatic distribution", so it picks up every upload by
itself; external groups have no such setting, and a build sits in App Store Connect until
somebody adds it to one.

**There is no checkbox to flip on an existing group, so don't go looking for one.** The
underlying attribute is `hasAccessToAllBuilds`, and the API is explicit that it is create-only:
a `PATCH` naming it answers `ENTITY_ERROR.ATTRIBUTE.NOT_ALLOWED` ("can not be included in a
'UPDATE' operation"), while the same attribute passes schema validation on `POST /v1/betaGroups`.
Turning it on for Public Beta would mean deleting and recreating the group, which destroys the
public link every tester joined through and the README advertises — and Apple documents the
setting only for internal testers, so it may not apply to external groups at all. The
protected-main completion workflow handles this separately.

`testflight.yml` runs main policy. Before checkout of selected code it seals the source,
version and allocated number as `ios-intent-1`. Pilot uploads on that same signing runner
without a changelog, build edits or distribution. Never pass a Pilot changelog: even with
`skip_waiting_for_build_processing`, Fastlane 2.241.2 would wait and edit the build.
`ios-release-record-1` is upload evidence only. No IPA crosses jobs.

`testflight-complete.yml` on protected main verifies the successful run, exact attempt, deploy
job, pre-checkout intent, upload step times and matching artifact digests. It checks CI, the
current freeze or approved preview head and merge, and Apple app `6744379934`, iOS train,
number, time, eligibility and audience. A fresh Linux runner renders What to Test from the
selected text blob, including PR and merge identity for previews. Public builds alone use
**Public Beta** (`c0601f06-139f-4d1d-b95a-210f717af8b7`). Pending beta review, an ingestion
timeout (45 minutes), a missing audience or unavailable evidence blocks completion. Retry
completion after processing or approval; the job reads existing notes, review and membership
before writes. Check actual tester access too. Never rerun an already recorded completion.

For automatic main betas and ordinary manual retries, GitHub can report creation of the
two upload artifacts up to one second after their successful steps end. A late artifact
requires its ID and size in the matching attempt's upload step log. For a late intent,
the adjacent trusted checkout must still be running. Missing logs, an unrecognized log
format or ambiguous attribution stop completion. Previews, candidates, production and
other artifact types keep their existing timing checks. These checks cannot prove binary
origin on a compromised signing runner.

Recording and production both require the original upload and its exact `ios-beta-<run>-1`
completion. Old schema-1 receipts and combined records remain historical evidence; they do
not authorize new iOS writes. Retain the artifacts. A changed main policy can invalidate a
selection. Run full CI, not a partial rerun, when fresh checkout evidence is required.

### Owner cutover and rollback

1. The Account Holder enables API access and accepts agreements. An Account Holder or Admin
   provisions **distinct team keys**: **Developer** for numbering and upload (not upload-only),
   **App Manager** for beta edits, listings, review and release. Confirm the Developer key can
   list all iOS builds and upload with the pinned Pilot/Transporter. Team keys apply across the
   team, not just this app. Individual keys inherit the user's app assignments and role and use
   `sub=user` without a team issuer. Spaceship token support alone does not establish Transporter
   support. This pipeline requires team issuer IDs throughout, including Python JWT signing;
   do not substitute an individual key or a fabricated issuer.
2. Pause publishing, drain queued runs and disable old dispatches before merging these workflow
   changes (an unfrozen merge may trigger mobile builds and listings). Protect `main`, review
   workflow changes and pre-create environments with selected **branch main only**, no tags,
   no bypass. Do not rely on automatic environment creation. Use these environment secrets:

   | Environment | Secrets |
   |---|---|
   | `ios-upload` and `mobile-preview` | `IOS_DEVELOPER_KEY_ID`, `IOS_DEVELOPER_ISSUER_ID`, `IOS_DEVELOPER_KEY_B64`, `IOS_DIST_CERT_BASE64`, `IOS_DIST_CERT_PASSWORD`, `IOS_PROVISIONING_PROFILE_BASE64` |
   | `appstore-publishing` only | `IOS_PUBLISH_KEY_ID`, `IOS_PUBLISH_ISSUER_ID`, `IOS_PUBLISH_KEY_B64` |

   Encode each original `.p8` once as base64. Keep the existing owner-only `mobile-preview`
   approval (owner `windoze95`) and `MOBILE_PREVIEW_READY=true` after auditing audiences.
   No extra reviewer for ordinary publishing. Set `IOS_CONTENT_RIGHTS` to the reviewed ASC enum
   and `IOS_REVIEW_NOTES_SHA256` to the SHA-256 of the exact standing UTF-8 review notes in
   `appstore-publishing`. Never put notes, contact details, demo credentials or key material in artifacts.
3. Remove **all** repository, organization, inherited and other environment fallbacks for these
   keys, signing secrets and readiness flags, including the old `APP_STORE_CONNECT_KEY_ID`,
   `APP_STORE_CONNECT_ISSUER_ID` and `APP_STORE_CONNECT_API_KEY_B64`. Rotate previously exposed
   keys. Audit every main workflow that can name the publishing environment. Test with dummy
   values first: non-main and tag deployments must be denied; candidate/preview jobs must see
   no publisher key, privileged jobs no signing key. Verify missing flags, missing issuer, stale
   merge, forged receipt and upload-only selection fail closed. Never print secret values.
4. Enable `IOS_UPLOAD_READY=true` in an upload environment only when authorizing uploads there.
   In `appstore-publishing`, `IOS_NONPRODUCTION_READY=true` authorizes beta/candidate completion
   and listing sync. It does not authorize uploads, preview completion or production. Enable
   `IOS_PUBLISHING_READY=true` separately only when authorizing production operations; preview
   completion also needs that flag and the existing owner-approved preview producer. Retain
   environment protection and do not set either flag as a repository or organization fallback.
   Exercise an authorized future build and readback. To roll back, clear readiness, stop new dispatches,
   drain running jobs, reconcile existing Apple writes and revoke suspect credentials. Restore
   only reviewed main policy; never restore broad secret access or replay an uncertain write.

A compromised signing runner can misuse Developer and signing privileges or substitute different
bytes under the same expected identity. Independent GitHub and Apple checks prove identity and
timing, not binary origin. Review selected scripts and dependencies. Apple offers no cross-resource
transaction: operator edits after the final read can race a write. Avoid concurrent console edits.

### App Store release

The production workflow never rebuilds or selects latest. It uses the frozen content and the
completed beta's exact build ID. Automatic work stops on a manual hold. The workflow verifies
standing App Review readiness before production edits. If it needs to create a version, it
checks the live predecessor first and then checks the new version before any further writes.
If the new version's review details are missing or differ, the workflow stops after creation.
Standalone listing sync does not require production readiness inputs. Both listing sync and
production require App Store Connect to confirm the target has no phased release configured.
When App Store Connect returns several historical live versions, both use the unique highest
numeric version for the predecessor notes and creation checks. Invalid live version strings,
a tie for the highest version, or a target that is not strictly newer stop before any write.
Even an inactive phased release, a scheduled hold, or an unreadable rollout setting stops the
workflow. The workflow leaves existing phases and holds in place. Ask the release owner to
review the target in App Store Connect if a guard stops the run.
Production rechecks readiness, timing and full rollout before submitting one owned draft item.
Do not adopt or cancel another draft. `ios-submit-intent-<build-id>` precedes submission; the final
`appstore-submission-1` records the verified submission ID, date, state, item and source.

**Observe App Store review** (`appstore-status.yml`) reads the most recent retained intent every
six hours, or accepts `submission_run` from main, even after the freeze ends. A scheduled run
with no retained intent stops before Apple access and does not need publishing readiness.
Explicit dispatches and observations still require protected current main, publishing readiness
and valid evidence. The observer only reads Apple. If `appstore-release.yml` is disabled,
**Release approved coordinated App Store build** is not a substitute for submission: it can only release a
previously approved manual submission and remains separately guarded by the same production flag.
For a coordinated launch dispatch `appstore-coordinate.yml` on main with the same `build_run`,
successful `submission_run` and `confirm=release` while the freeze still holds. This requires
that exact approved item, manual Pending Developer Release, unchanged content, no configured
phased release, and an eligible build. Older phased-release records remain usable for status
checks only. Never retry a release request after its intent was recorded. After lost
responses inspect status and stop on uncertain identity; escalate ambiguous creates or a
missing final receipt to the owner. Verify the public storefront and device availability.

### One-time App Store Connect setup (human)

1. App Review contact: App Store Connect → the app → App Information / the version's App Review
   section → set contact first/last name, email, and **phone number** (Apple requires the phone;
   that's why it isn't committed to the repo — creating review details via the API without it
   fails, see fastlane#20538, so the listing sync deliberately leaves review details to the
   console). In App Review Information, set **Sign-in required** and provide both the demo
   account name and password for the native reviewer journey. Keep the standing instructions
   and all four contact fields populated. The release guard requires both nonblank demo
   fields, **Parental Controls: No**, the reviewed content rights declaration, and a SHA-256
   match for the exact UTF-8 review notes. Keep review details in App Store Connect.
2. App Privacy (App Store Connect → the app → App Privacy): **reassess this form before the next
   submission** against Apple's current [App privacy details](https://developer.apple.com/app-store/app-privacy-details/)
   definitions. Account for optional AI prompts/context, the self-hosted server's retained data,
   and the community push relay's stored identifiers, tokens, notification titles, and delivery
   records. Review **User ID**, **Device ID**, and applicable **User Content** categories and their
   **App Functionality** purpose against the actual data flow. An optional feature does not
   automatically qualify for Apple's optional-disclosure exception; ongoing collection after
   permission is granted still needs review. Confirm linked-to-user answers and the live console
   selections before submission. Do not reuse the previous categorical "Data Not Collected"
   answer without that review. See [the privacy policy](privacy-policy.md).
3. Age rating questionnaire: review Apple's current questions against the app's actual features
   and catalog artwork/descriptions. Account for household issue messaging and server-enforced
   kids content controls. The app has no unrestricted web access, public social feed, advertising,
   or gambling. Do not reuse an all-None questionnaire or assume a fixed rating across operating
   systems and regions. Verify **Parental Controls: No** and the calculated ratings before saving.
4. Content rights: the app shows third-party content (TMDB metadata/artwork) → confirm you have
   the necessary permissions. **Settings > About** includes TMDB's approved logo and required
   notice; keep both with the app under [TMDB's attribution requirements](https://developer.themoviedb.org/docs/faq).
5. App availability + price (free), and App Review notes: reviewers need a reachable Cantinarr
   server. Verify the native reviewer journey on a clean device when setting it up or changing
   the demo access or instructions. Stop and update the reviewed configuration if access or
   declarations change.

## Google Play — remaining console forms (human, one-time)

Prepared answers, in console order:

- **Data safety**: **reassess before the next submission** against Google's current
  [Data safety definitions](https://support.google.com/googleplay/android-developer/answer/10787469).
  Google defines collection around off-device transmission, not only data received by the app
  developer. Review optional AI prompts/context, server-side retention, the native FCM SDK,
  and push gateway registration and delivery. The community relay stores identifiers and tokens
  plus delivery records containing notification titles. Assess **User IDs**, **Device or other
  IDs**, applicable **Other user-generated content**, and the **App functionality** purpose.
  Confirm whether collection is optional and whether a sharing exception applies to each actual
  flow; an optional feature alone does not establish an exception. Do not reuse the previous
  categorical "No data collected" answer without this review. Verify the live console selections
  and [privacy policy](privacy-policy.md) agree before submission. Ads remain No.
- **Content rating (IARC)**: category "Utility, Productivity, Communication, or Other"; no
  violence/sexuality/language/gambling in app content; users can exchange text only with members
  of their own private server (no public UGC, no location sharing). Expected result: Everyone.
- **Target audience**: 18+ (do not tick under-13 age bands — that triggers Families policy).
- **Privacy policy URL**:
  `https://github.com/windoze95/cantinarr/blob/main/docs/privacy-policy.md`
