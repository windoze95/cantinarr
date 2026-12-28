"""Finish TestFlight on protected main. Never sign, upload or run the selected tree here."""
import base64
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import time

import ios_evidence as ev
from ios_evidence import require, one, date
import mobile_release_notes
import testflight_distribute as tf

APP = "6744379934"
BUNDLE = "codes.julian.cantinarr"
GROUP = "c0601f06-139f-4d1d-b95a-210f717af8b7"


def verify(client, record, bid):
    preview = record["channel"] == "preview"
    version, number = record["version"], record["build_number"]
    require(tf.find_build(client, APP, version, number) == bid)
    _, body = client.get(f"/v1/builds/{bid}?include=preReleaseVersion,app")
    row = body["data"]
    attrs = row["attributes"]
    app = one(i for i in body["included"] if i["type"] == "apps")
    train = one(i for i in body["included"] if i["type"] == "preReleaseVersions")
    require(row["type"] == "builds" and row["id"] == bid and app["id"] == APP
            and app["attributes"]["bundleId"] == BUNDLE
            and row["relationships"]["app"]["data"]["id"] == APP
            and row["relationships"]["preReleaseVersion"]["data"]["id"] == train["id"]
            and train["attributes"]["version"] == version and train["attributes"]["platform"] == "IOS"
            and attrs["version"] == number and attrs["processingState"] == "VALID"
            and attrs["expired"] is False and date(attrs["expirationDate"]) > datetime.now(timezone.utc)
            and attrs["usesNonExemptEncryption"] is False
            and attrs["buildAudienceType"] == ("INTERNAL_ONLY" if preview else "APP_STORE_ELIGIBLE")
            and date(record["upload_start"]) <= date(attrs["uploadedDate"]).replace(microsecond=0)
            <= date(record["upload_end"]), "Apple upload does not match the sealed intent")
    if not preview:
        require(tf.resolve_group(client, GROUP, "Public Beta") == ("Public Beta", APP, BUNDLE))


def finish(client, record, notes, deadline, guard):
    bid = tf.wait_for_build(client, APP, record["version"], record["build_number"], deadline)
    preview = record["channel"] == "preview"
    if preview:
        while True:
            _, response = client.get(f"/v1/builds/{bid}/buildBetaDetail", allow_status=(404,))
            state = (response or {}).get("data", {}).get("attributes", {}).get("internalBuildState")
            if state in ("READY_FOR_BETA_TESTING", "IN_BETA_TESTING"):
                break
            require(time.time() < deadline, "Internal build is not ready")
            time.sleep(30)
    else:
        tf.wait_for_processing(client, bid, deadline)

    def check():
        guard()
        verify(client, record, bid)

    def copy():
        rows = client.get_all(f"/v1/builds/{bid}/betaBuildLocalizations")
        require(all(r["type"] == "betaBuildLocalizations" for r in rows))
        matches = [r for r in rows if r["attributes"]["locale"] == "en-US"]
        return one(matches) if matches else None

    check()
    existing = copy()
    kind = "betaBuildLocalizations"
    data = {"type": kind, "attributes": {"whatsNew": notes}}
    if existing is None:
        data["attributes"]["locale"] = "en-US"
        data["relationships"] = {"build": {"data": {"type": "builds", "id": bid}}}
        check()
        client.request("POST", f"/v1/{kind}", {"data": data})
    elif existing["attributes"].get("whatsNew") != notes:
        data["id"] = existing["id"]
        check()
        client.request("PATCH", f"/v1/{kind}/{existing['id']}", {"data": data})
    require(copy()["attributes"]["whatsNew"] == notes)
    if not preview:
        if tf.wait_for_processing(client, bid, deadline) == "READY_FOR_BETA_SUBMISSION":
            check()
            tf.submit_for_beta_review(client, bid)
        if not tf.already_in_group(client, GROUP, bid):
            check()
            tf.add_to_group(client, GROUP, bid)
        require(tf.already_in_group(client, GROUP, bid), "Public Beta membership not confirmed")
        require(tf.wait_for_processing(client, bid, deadline) in
                {"BETA_APPROVED", "READY_FOR_BETA_TESTING", "IN_BETA_TESTING"},
                "Beta review pending. Retry completion only after approval.")
    check()
    require(copy()["attributes"]["whatsNew"] == notes)
    return bid


def triggered_upload(trigger, run):
    require(all(trigger[k] == run[k] for k in ("id", "workflow_id", "path", "head_branch", "head_sha",
                                              "run_attempt", "conclusion", "event")))
    require(trigger["head_repository"]["full_name"] == ev.REPO and trigger["head_branch"] == "main"
            and trigger["conclusion"] == "success" and trigger["event"] in ("push", "workflow_dispatch")
            and trigger["path"] in (".github/workflows/mobile-preview.yml", ".github/workflows/testflight.yml"))
    # Frozen main runs and Android-only previews legitimately have no iOS upload.
    pages = ev.rc.pages(ev.rc.repo_path(f"actions/runs/{run['id']}/artifacts?per_page=100"))
    return any(a["name"].startswith("ios-release-record-") for page in pages for a in page["artifacts"])


def main():
    env = os.environ
    ev.trusted()
    rid, attempt = int(env["PRODUCER"]), int(env["ATTEMPT"])
    run = ev.rc.api(ev.rc.repo_path(f"actions/runs/{rid}"))
    preview = run["path"] == ".github/workflows/mobile-preview.yml"
    if env["GITHUB_EVENT_NAME"] == "workflow_run":
        trigger = json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text())["workflow_run"]
        if not triggered_upload(trigger, run):
            print("No iOS upload recorded. No beta completion issued.")
            return
    record = ev.upload(rid, attempt, preview)
    require(not ev.named(f"ios-beta-{rid}-{attempt}"), "Completion already recorded; do not repeat it")
    require(all(record[k] == v for k, v in ev.materialize(record).items()))
    notes = mobile_release_notes.render("ios", "frozen", record["version"], record["build_number"],
                                        record["channel"], str(record.get("pr", "")), record["sha"]).strip()
    require(all(env[k] for k in ("ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_KEY_B64")))
    client = tf.Client(env["ASC_KEY_ID"], env["ASC_ISSUER_ID"], base64.b64decode(env["ASC_KEY_B64"]).decode())

    def guard():
        ev.trusted()
        require(ev.upload(rid, attempt, preview) == record)

    bid = finish(client, record, notes, time.time() + 2700, guard)
    ev.save(dict(record, apple_build=bid, beta_run=int(env["GITHUB_RUN_ID"]),
                 beta_attempt=int(env["GITHUB_RUN_ATTEMPT"])))
    ev.rc.emit({"completed": "true"})


if __name__ == "__main__":
    main()
