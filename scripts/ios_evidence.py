"""Bind main's pre-build selection to one upload, then to trusted beta completion."""
import hashlib
import io
import json
import os
from datetime import datetime
from pathlib import Path
import re
import sys
import zipfile

import release_control as rc

REPO = "windoze95/cantinarr"
MAIN = "refs/heads/main"
FASTLANE = "app/ios/fastlane/"
ENV = os.environ


def require(ok, message="Invalid iOS publishing evidence"):
    if not ok:
        raise rc.ReleaseError(message)


def one(rows):
    rows = list(rows)
    require(len(rows) == 1, "Expected exactly one iOS evidence record")
    return rows[0]


def date(text):
    value = datetime.fromisoformat(text.replace("Z", "+00:00"))
    require(value.tzinfo)
    return value


def protected_main():
    require(ENV["GITHUB_REPOSITORY"] == REPO and ENV["GITHUB_REF"] == MAIN
            and ENV["GITHUB_REF_PROTECTED"] == "true"
            and rc.command("git", "rev-parse", "HEAD").decode().strip() == ENV["GITHUB_SHA"]
            and rc.api(rc.repo_path("branches/main"))["commit"]["sha"] == ENV["GITHUB_SHA"],
            "Use current protected main after credential cutover")


def trusted():
    require(ENV["IOS_READY"] == "true", "iOS publishing readiness is disabled")
    protected_main()


def source_check(source):
    rc.current(source)
    if source["channel"] == "preview":
        expected = rc.preview_source(rc.api(rc.repo_path(f"pulls/{source['pr']}")), source["reviewed_sha"])
        require(all(source[k] == v for k, v in expected.items()))
    else:
        require(source["channel"] in ("candidate", "beta") and source["ci_head"] == source["sha"])
    verify_ci(source)


def verify_ci(source):
    # The shared gate waits. At the write boundary require the current successful
    # attempt's own checkout evidence, not a suffix match from a prior attempt.
    head = source["ci_head"]
    preview = source["channel"] == "preview"
    event = "pull_request" if preview else "push"
    runs = rc.api(rc.repo_path(f"actions/workflows/ci.yml/runs?head_sha={head}&event={event}&per_page=100"))
    run = next((r for r in runs["workflow_runs"] if r["head_sha"] == head and
                (preview or r["head_branch"] == source["ref"].removeprefix("refs/heads/"))), None)
    require(run and run["event"] == event and run["repository"]["full_name"] == REPO
            and run["path"] == ".github/workflows/ci.yml" and run["status"] == "completed"
            and run["conclusion"] == "success", "Require current green CI for the selected source")
    attempt = run["run_attempt"]
    jobs = rc.pages(rc.repo_path(f"actions/runs/{run['id']}/attempts/{attempt}/jobs?per_page=100"))
    job = one(j for p in jobs for j in p["jobs"] if j["name"] == "Test catalog")
    require(job["conclusion"] == "success" and job["run_id"] == run["id"] and job["head_sha"] == head)
    proof = artifact(run, job, "Record CI evidence", f"ci-source-{attempt}", "ci-source.json")
    require(proof == {"sha": source["sha"]}, "CI tested another checkout")


def check_main_beta_source(record):
    tip = ENV["GITHUB_SHA"]
    require(rc.channel_for(MAIN, tip, rc.branch_state()) == "beta",
            "Completion recovery requires current main and no release freeze")
    # run_job already proved the producer SHA is on this checkout's first-parent history.
    changed = rc.command("git", "log", "--first-parent", "--diff-merges=first-parent", "--no-renames",
                         "--format=", "--name-only", "-z", f"{record['sha']}..{tip}")
    require(all(path in (b"AGENTS.md", b"README.md")
                or (path.startswith(b"docs/") and path.endswith(b".md"))
                for path in changed.split(b"\0") if path),
            "Since upload, main changed outside the permitted documentation paths")


def materialize(source, listing=False, *, retained_main=False):
    """Read regular Git blobs only. No selected Fastfile, checkout, filters or symlinks."""
    sha = source["sha"]
    require(rc.SHA.fullmatch(sha))
    if not retained_main:
        rc.command("git", "fetch", "--no-tags", f"https://github.com/{REPO}.git", source["ref"])
        require(rc.command("git", "rev-parse", "FETCH_HEAD").decode().strip() == sha)
    root = Path("frozen")
    paths = ["app/pubspec.yaml", FASTLANE + "what_to_test.txt", "server/internal/version/version.go",
             "app/lib/core/utils/version_compat.dart"]
    if listing:
        paths.extend(FASTLANE + p for p in ("metadata", "screenshots", "screenshot_gallery.txt"))
    for row in rc.command("git", "ls-tree", "-rz", sha, "--", *paths).split(b"\0"):
        if not row:
            continue
        mode, kind, entry = row.decode().split(" ", 2)
        oid, path = entry.split("\t", 1)
        require(mode == "100644" and kind == "blob" and re.fullmatch(r"[\w./-]+", path)
                and ".." not in path and not path.startswith("/"))
        dest = root / path
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(rc.command("git", "cat-file", "blob", oid))
    version = one(re.findall(r"^version: ([0-9.]+)(?:\+\d+)?$", (root / paths[0]).read_text(), re.M))
    require(rc.VERSION.fullmatch(version))
    return dict(version=version,
                min_app_version=re.search(r'const MinAppVersion = "([^"]+)"', (root / paths[2]).read_text())[1],
                min_server_version=re.search(r"const String minServerVersion = '([^']+)'", (root / paths[3]).read_text())[1])


def run_job(rid, attempt, workflow, event, name, *, failed=False):
    require(type(rid) is int and rid > 0 and type(attempt) is int and attempt > 0)
    prefix = f"actions/runs/{rid}"
    run = rc.api(rc.repo_path(prefix))
    actual = rc.api(rc.repo_path(f"{prefix}/attempts/{attempt}"))
    wid = rc.api(rc.repo_path(f"actions/workflows/{workflow}.yml"))["id"]
    for r in (run, actual):
        require(r["id"] == rid and r["run_attempt"] == attempt and r["workflow_id"] == wid
                and r["path"] == f".github/workflows/{workflow}.yml" and r["event"] in event
                and r["repository"]["full_name"] == r["head_repository"]["full_name"] == REPO
                and r["head_branch"] == "main" and r["head_sha"] == run["head_sha"]
                and r["status"] == "completed" and (failed or r["conclusion"] == "success"))
    sha = run["head_sha"]
    require(rc.SHA.fullmatch(sha) and sha in rc.command("git", "rev-list", "--first-parent", "HEAD").decode().split())
    # A branch named main in the API alone does not establish trusted policy.
    policy = [f".github/workflows/{workflow}.yml", "scripts/ios_evidence.py"]
    if workflow == "mobile-preview":
        policy.append(".github/workflows/testflight.yml")
    if not failed:  # Historical GET-only observation can outlive a policy change.
        require(not rc.command("git", "diff", "--name-only", sha, "HEAD", "--", *policy))
    jobs = rc.pages(rc.repo_path(f"{prefix}/attempts/{attempt}/jobs?per_page=100"))
    job = one(j for page in jobs for j in page["jobs"] if j["name"] == name)
    require(job["run_id"] == rid and job["head_sha"] == sha and (failed or job["conclusion"] == "success"))
    return run, job


def step(job, name):
    result = one(s for s in job["steps"] if s["name"] == name)
    require(result["conclusion"] == "success")
    return date(result["started_at"]), date(result["completed_at"])


def artifact(run, job, label, name, filename="release.json"):
    pages = rc.pages(rc.repo_path(f"actions/runs/{run['id']}/artifacts?per_page=100"))
    a = one(a for p in pages for a in p["artifacts"] if a["name"] == name)
    start, end = step(job, label)
    require(not a["expired"] and a["workflow_run"]["id"] == run["id"]
            and a["workflow_run"]["head_sha"] == run["head_sha"]
            and start <= date(a["created_at"]).replace(microsecond=0) <= end and a["size_in_bytes"] < 65536)
    raw = rc.command("gh", "api", rc.repo_path(f"actions/artifacts/{a['id']}/zip"))
    require(a["digest"] == "sha256:" + hashlib.sha256(raw).hexdigest())
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        require(z.namelist() == [filename] and z.infolist()[0].file_size < 65536)
        return json.loads(z.read(filename))


def upload(rid, attempt, preview, *, recover_main=False):
    workflow = "mobile-preview" if preview else "testflight"
    run, job = run_job(rid, attempt, workflow, ["workflow_dispatch", "push"], "ios / deploy" if preview else "deploy")
    record = artifact(run, job, "Seal intent", f"ios-intent-{attempt}")
    require(artifact(run, job, "Record upload", f"ios-release-record-{attempt}") == record)
    start, end = step(job, "Upload to TestFlight")
    require(step(job, "Seal intent")[1] <= step(job, "Checkout selected source")[0] <= start
            and end <= step(job, "Record upload")[0])
    require(record["repository"] == REPO and record["platform"] == "ios" and record["schema"] == 1
            and record["policy"] == run["head_sha"] and record["run_id"] == rid
            and record["run_attempt"] == attempt == 1
            and re.fullmatch("[1-9][0-9]*", record["build_number"]) and rc.SHA.fullmatch(record["sha"]))
    if preview:
        require(run["event"] == "workflow_dispatch" and record["channel"] == "preview"
                and run["display_title"] == f"Phone preview PR {record['pr']} at {record['reviewed_sha']}")
        approvals = [a for a in rc.api(rc.repo_path(f"actions/runs/{rid}/approvals"))
                     if any(e["name"] == "mobile-preview" for e in a["environments"])]
        require(approvals and all(a["state"].lower() == "approved" and a["user"]["login"] == "windoze95"
                                  for a in approvals))
    elif record["channel"] == "candidate":
        require(run["event"] == "workflow_dispatch" and record["ref"].startswith("refs/heads/release/"))
    else:
        require(record["channel"] == "beta" and record["ref"] == MAIN and record["sha"] == run["head_sha"])
    if recover_main and record["channel"] == "beta":
        require(not preview and record["ci_head"] == record["sha"])
        check_main_beta_source(record)
        verify_ci(record)
    else:
        source_check(record)
    return dict(record, upload_start=start.isoformat(), upload_end=end.isoformat())


def named(name):
    pages = rc.pages(rc.repo_path(f"actions/artifacts?name={name}&per_page=100"))
    return [a for p in pages for a in p["artifacts"] if a["name"] == name]


def completed(rid):
    record = upload(rid, 1, False)
    require(record["channel"] == "candidate")
    name = f"ios-beta-{rid}-1"
    proof = one(named(name))
    beta_id = proof["workflow_run"]["id"]
    attempt = rc.api(rc.repo_path(f"actions/runs/{beta_id}"))["run_attempt"]
    run, job = run_job(beta_id, attempt, "testflight-complete", ["workflow_run", "workflow_dispatch"], "complete")
    receipt = artifact(run, job, "Record completion", name)
    bid = receipt["apple_build"]
    require(re.fullmatch(r"[a-zA-Z0-9-]+", bid)
            and receipt == dict(record, apple_build=bid, beta_run=beta_id, beta_attempt=attempt))
    return receipt


def save(record):
    Path("release.json").write_text(json.dumps(record))


def observe(rid):
    run, job = run_job(rid, 1, "appstore-release", ["workflow_dispatch"], "release", failed=True)
    start = [s for s in job["steps"] if s["name"] == "Persist submission intent" and s["conclusion"] == "success"]
    if not start:
        return False
    items = rc.pages(rc.repo_path(f"actions/runs/{rid}/artifacts?per_page=100"))
    name = one(a["name"] for p in items for a in p["artifacts"] if a["name"].startswith("ios-submit-intent-"))
    plan = artifact(run, job, "Persist submission intent", name)
    if run["conclusion"] == "success":
        submitted = artifact(run, job, "Record submission", "appstore-submission-1")
        require(all(submitted[k] == v for k, v in plan.items()))
        plan = submitted
    require(name == "ios-submit-intent-" + plan["source"]["apple_build"])
    Path("submission.json").write_text(json.dumps(plan))
    save(plan["source"])
    return True


def complete_rows(path, key):
    pages = rc.pages(rc.repo_path(path))
    rows = [item for page in pages for item in page[key]]
    require(pages and all(page["total_count"] == len(rows) for page in pages)
            and len({row["id"] for row in rows}) == len(rows), "Incomplete GitHub publishing inventory")
    return rows


def latest_submission():
    runs = complete_rows(
        "actions/workflows/appstore-release.yml/runs?branch=main&event=workflow_dispatch&per_page=100",
        "workflow_runs",
    )
    for run in runs:
        artifacts = complete_rows(f"actions/runs/{run['id']}/artifacts?per_page=100", "artifacts")
        if any(a["name"].startswith("ios-submit-intent-") and not a["expired"] for a in artifacts):
            return run["id"]
    return None


def main(action):
    if action == "status":
        if ENV["GITHUB_EVENT_NAME"] == "schedule":
            protected_main()
            rid = latest_submission()
            if rid is None:
                print("No retained submission intent")
                return
            trusted()
        else:
            trusted()
            selected = ENV.get("SUBMISSION_RUN")
            rid = int(selected) if selected else latest_submission()
        require(rid is not None and observe(rid), "No verifiable submission intent")
        rc.emit({"observe": "true"})
        return
    trusted()
    if action in ("intent", "listing"):
        source = json.loads(ENV["SOURCE_JSON"])
        source_check(source)
        record = {**source, **materialize(source, action == "listing")}
        if action == "intent":
            require(ENV["GITHUB_RUN_ATTEMPT"] == "1" and re.fullmatch("[1-9][0-9]*", ENV["BUILD_NUMBER"]))
            record.update(run_id=int(ENV["GITHUB_RUN_ID"]), run_attempt=1, repository=REPO, schema=1,
                          platform="ios", policy=ENV["GITHUB_SHA"], build_number=ENV["BUILD_NUMBER"])
            rc.emit({"version": record["version"]})
    elif action == "guard":
        record = json.loads(Path("release.json").read_text())
        if "SOURCE_JSON" in ENV:
            require(all(record[k] == v for k, v in json.loads(ENV["SOURCE_JSON"]).items()))
        if "apple_build" in record:
            require(completed(record["run_id"]) == record)
        else:
            source_check(record)
        return
    else:
        record = completed(int(ENV["BUILD_RUN"]))
        require(all(record[k] == v for k, v in materialize(record, True).items()))
        if action == "coordinate":
            run, job = run_job(int(ENV["SUBMISSION_RUN"]), 1, "appstore-release", ["workflow_dispatch"], "release")
            intent = artifact(run, job, "Persist submission intent", f"ios-submit-intent-{record['apple_build']}")
            receipt = artifact(run, job, "Record submission", "appstore-submission-1")
            require(receipt["source"] == record and receipt["mode"] == "MANUAL"
                    and receipt["submittedDate"] and all(receipt[k] == v for k, v in intent.items())
                    and not named(f"ios-release-intent-{record['apple_build']}"))
            Path("submission.json").write_text(json.dumps(receipt))
        else:
            require(action == "production" and not named(f"ios-submit-intent-{record['apple_build']}"))
        rc.emit({"apple_build": record["apple_build"]})
    save(record)


if __name__ == "__main__":
    main(sys.argv[1])
