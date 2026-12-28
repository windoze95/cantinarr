"""ASC beta operations used by protected-main ios_beta.py after producer validation."""

import json
import os
import time
import urllib.error
import urllib.parse
import urllib.request

from release_control import ReleaseError, ReleasePaused, current

API = "https://api.appstoreconnect.apple.com"

# externalBuildState values, grouped by what they mean for us. Apple can add new ones, so
# anything unrecognized is treated as "keep waiting" and reported if we time out.
STATES_WAIT = {"PROCESSING", "IN_EXPORT_COMPLIANCE_REVIEW"}
STATES_READY = {
    "READY_FOR_BETA_SUBMISSION",  # needs a beta review submission before it can be distributed
    "WAITING_FOR_BETA_REVIEW",
    "IN_BETA_REVIEW",
    "BETA_APPROVED",
    "READY_FOR_BETA_TESTING",
    "IN_BETA_TESTING",
}
STATES_FAIL = {
    "PROCESSING_EXCEPTION",
    "MISSING_EXPORT_COMPLIANCE",
    "BETA_REJECTED",
    "EXPIRED",
}

POLL_SECONDS = 30


class ApiError(Exception):
    pass


def log(msg):
    print(msg, flush=True)


class Client:
    def __init__(self, key_id, issuer_id, private_key):
        self._key_id = key_id
        self._issuer_id = issuer_id
        self._private_key = private_key
        self._token = None
        self._token_expiry = 0.0

    def _bearer(self):
        import jwt
        # ASC caps token lifetime at 20 minutes; mint a fresh one well before expiry so a long
        # poll doesn't start 401ing halfway through.
        now = time.time()
        if self._token is None or now > self._token_expiry - 60:
            exp = int(now) + 15 * 60
            self._token = jwt.encode(
                {"iss": self._issuer_id, "iat": int(now), "exp": exp, "aud": "appstoreconnect-v1"},
                self._private_key,
                algorithm="ES256",
                headers={"kid": self._key_id, "typ": "JWT"},
            )
            self._token_expiry = exp
        return self._token

    def request(self, method, path, body=None, allow_status=()):
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(API + path, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self._bearer())
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req) as resp:
                raw = resp.read()
                return resp.status, (json.loads(raw) if raw else None)
        except urllib.error.HTTPError as e:
            raw = e.read().decode(errors="replace")
            if e.code in allow_status:
                return e.code, _try_json(raw)
            raise ApiError(f"{method} {path} -> HTTP {e.code}") from None

    def get(self, path, allow_status=()):
        return self.request("GET", path, allow_status=allow_status)

    def get_all(self, path):
        """Follow ASC pagination. Never pass `sort` to /betaGroups/{id}/builds — it silently
        returns an empty page."""
        out = []
        url = API + path
        seen = set()
        total = None
        while url:
            if not url.startswith(API + "/v1/") or url in seen:
                raise ApiError("Invalid ASC pagination")
            seen.add(url)
            status, body = self.request("GET", url[len(API):])
            n = body["meta"]["paging"]["total"]
            if total is not None and total != n:
                raise ApiError("Changed ASC pagination")
            total = n
            out.extend(body["data"])
            url = (body.get("links") or {}).get("next")
        if len(out) != total or len({r["id"] for r in out}) != total:
            raise ApiError("Incomplete ASC pagination")
        return out


def _try_json(raw):
    try:
        return json.loads(raw)
    except ValueError:
        return {"raw": raw}


def resolve_group(client, group_id, expected_name):
    """Look the group up by id and assert its name and externality.

    The id is the address and the name is the assertion: a rename or a recreated group must fail
    the run loudly rather than push a build at an audience nobody meant to reach.
    """
    _, body = client.get(f"/v1/betaGroups/{urllib.parse.quote(group_id)}?include=app")
    attrs = body["data"]["attributes"]
    name = attrs.get("name")
    if name != expected_name:
        raise ApiError(
            f"beta group {group_id} is named {name!r}, expected {expected_name!r}. "
            "Refusing to distribute — reconcile the workflow with App Store Connect first."
        )
    if attrs.get("isInternalGroup") is not False:
        raise ApiError(
            f"beta group {name!r} is internal. Internal groups reject build adds by design "
            "(422 'Cannot add internal group to a build') and already receive every build when "
            "created with automatic distribution."
        )
    apps = [i for i in body.get("included", []) if i["type"] == "apps"]
    if len(apps) != 1:
        raise ApiError(f"beta group {name!r} has no app relationship")
    return name, apps[0]["id"], apps[0]["attributes"].get("bundleId")


def find_build(client, app_id, app_version, build_number):
    query = urllib.parse.urlencode(
        {
            "filter[app]": app_id,
            "filter[preReleaseVersion.version]": app_version,
            "filter[preReleaseVersion.platform]": "IOS",
            "filter[version]": build_number,
            "limit": 2,
        }
    )
    _, body = client.get(f"/v1/builds?{query}")
    data = body.get("data", [])
    if len(data) > 1 or body.get("links", {}).get("next") or body.get("meta", {}).get("paging", {}).get("total") != len(data):
        raise ApiError(f"{len(data)} builds match {app_version} ({build_number}); expected one")
    return data[0]["id"] if data else None


def wait_for_build(client, app_id, app_version, build_number, deadline):
    """Wait for the upload to surface as a build record."""
    while True:
        build_id = find_build(client, app_id, app_version, build_number)
        if build_id:
            log(f"build {app_version} ({build_number}) is {build_id}")
            return build_id
        if time.time() > deadline:
            raise ApiError(
                f"build {app_version} ({build_number}) never appeared in App Store Connect. "
                "The upload succeeded, so this is Apple-side ingestion, not a signing or "
                "export failure — check the build list in App Store Connect."
            )
        log(f"build {app_version} ({build_number}) not listed yet; waiting {POLL_SECONDS}s")
        time.sleep(POLL_SECONDS)


def wait_for_processing(client, build_id, deadline):
    """Wait until the build leaves processing, and return its externalBuildState.

    A 404 on buildBetaDetail is the honest signal that Apple's TestFlight handoff has not
    materialized the build yet: the upload is `Complete` and the build can still be distributed
    by nobody, automatically or manually.
    """
    last = None
    while True:
        status, body = client.get(f"/v1/builds/{build_id}/buildBetaDetail", allow_status=(404,))
        if status == 404:
            state = None
            last = "no buildBetaDetail (Apple's TestFlight handoff has not materialized)"
        else:
            state = (body.get("data") or {}).get("attributes", {}).get("externalBuildState")
            last = f"externalBuildState={state}"
            if state in STATES_FAIL:
                raise ApiError(
                    f"build {build_id} is {state}; it cannot be distributed to external testers. "
                    "Resolve it in App Store Connect (export compliance, beta review, or a fresh "
                    "upload) — this run made no changes."
                )
            if state in STATES_READY:
                log(f"build is ready to distribute ({state})")
                return state
            if state not in STATES_WAIT:
                log(f"unrecognized externalBuildState {state!r}; treating as still processing")
        if time.time() > deadline:
            raise ApiError(
                f"timed out waiting for build {build_id} to finish processing ({last}). "
                "Nothing was distributed; re-run this workflow once App Store Connect shows the "
                "build as ready, or add it to the group by hand."
            )
        log(f"{last}; waiting {POLL_SECONDS}s")
        time.sleep(POLL_SECONDS)


def check_publishing_source():
    # Apple's processing can take most of an hour. A check at job start is
    # too early: a new head or release freeze may now own this public group.
    if source := os.environ.get("SOURCE_JSON"):
        try:
            current(json.loads(source))
        except ReleasePaused:
            raise
        except ReleaseError as error:
            raise ApiError(str(error)) from error


def submit_for_beta_review(client, build_id):
    check_publishing_source()
    body = {
        "data": {
            "type": "betaAppReviewSubmissions",
            "relationships": {"build": {"data": {"type": "builds", "id": build_id}}},
        }
    }
    status, resp = client.request(
        "POST", "/v1/betaAppReviewSubmissions", body=body, allow_status=(409,)
    )
    if status == 409:
        log("build was already submitted for beta review")
        return
    state = ((resp or {}).get("data") or {}).get("attributes", {}).get("betaReviewState")
    log(f"submitted for beta review (betaReviewState={state})")


def already_in_group(client, group_id, build_id):
    builds = client.get_all(f"/v1/betaGroups/{urllib.parse.quote(group_id)}/builds?limit=200")
    return any(b["id"] == build_id for b in builds)


def add_to_group(client, group_id, build_id):
    check_publishing_source()
    client.request(
        "POST",
        f"/v1/betaGroups/{urllib.parse.quote(group_id)}/relationships/builds",
        body={"data": [{"type": "builds", "id": build_id}]},
    )
