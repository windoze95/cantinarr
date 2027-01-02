"""Bind main's pre-build selection to one upload, then to trusted beta completion."""
import hashlib
import io
import json
import os
from datetime import datetime, timedelta, timezone
from pathlib import Path
import re
import sys
import zipfile

import release_control as rc

REPO = "windoze95/cantinarr"
MAIN = "refs/heads/main"
FASTLANE = "app/ios/fastlane/"
ENV = os.environ
RECOVERY_RUN = 53224736116
RECOVERY_BASE = "a1b26b941ef5471ed2467d205b1c25170c3b8305"
RECOVERY_EXPIRY = "2027-01-09T00:00:00Z"
RECOVERY_ZIP = (351, "sha256:75226672937ddc708fe84aa79fdface9099c2ed29fcb0b52b657078346ece2b6")
RECOVERY_ARTIFACTS = {
    "Seal intent": (18436023022, "2027-01-02T01:03:23Z"),
    "Record upload": (18436412908, "2027-01-02T01:09:54Z"),
}
RECOVERY_DELTA = "807f999ea292e51ffc8d379600ee159dba3d1d7d825dff8471d5c4425a5ea198"
RECOVERY_PATHS = {
    "docs/store-release.md", "scripts/ios_beta.py", "scripts/ios_evidence.py", "scripts/tests/test_release_ios.py",
}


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


def verify_ci(source, *, original=False):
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
    if original:
        require((run["id"], attempt) == (53224736099, 1), "Original CI attempt is required")
    jobs = rc.pages(rc.repo_path(f"actions/runs/{run['id']}/attempts/{attempt}/jobs?per_page=100"))
    job = one(j for p in jobs for j in p["jobs"] if j["name"] == "Test catalog")
    require(job["conclusion"] == "success" and job["run_id"] == run["id"] and job["head_sha"] == head)
    proof = artifact(run, job, "Record CI evidence", f"ci-source-{attempt}", "ci-source.json",
                     expected_id=18435612974 if original else None)
    require(proof == {"sha": source["sha"]}, "CI tested another checkout")


def completion_context(event):
    return (ENV.get("GITHUB_EVENT_NAME") == event
            and ENV.get("GITHUB_WORKFLOW_REF") == f"{REPO}/.github/workflows/testflight-complete.yml@{MAIN}")


def recovery_request(rid, attempt):
    return (rid, attempt) == (RECOVERY_RUN, 1) and completion_context("workflow_dispatch")


def recovery_delta(base, tip):
    paths = rc.command("git", "diff-tree", "--no-commit-id", "--name-only", "-r", "-z", "--no-renames", base, tip)
    paths = paths.decode().split("\0")[:-1]
    require(set(paths) == RECOVERY_PATHS, "Unexpected recovery squash paths")
    digest = hashlib.sha256()
    for path in sorted(paths):
        mode, kind, oid = rc.command("git", "ls-tree", tip, "--", path).split(b"\t", 1)[0].split()
        require(mode == b"100644" and kind == b"blob")
        data = rc.command("git", "cat-file", "blob", oid.decode())
        if path == "scripts/ios_evidence.py":
            data, count = re.subn(rb'^RECOVERY_DELTA = "[0-9a-f]{64}"$', b'RECOVERY_DELTA = ""', data, flags=re.M)
            require(count == 1)
        digest.update(path.encode() + b"\0" + mode + b"\0" + hashlib.sha256(data).digest())
    return digest.hexdigest()


def require_recovery_squash():
    trusted()
    require(ENV.get("GITHUB_RUN_ATTEMPT") == "1" and datetime.now(timezone.utc) < date(RECOVERY_EXPIRY),
            "The exact beta recovery requires a first attempt before expiry")
    tip = ENV["GITHUB_SHA"]
    require(rc.command("git", "rev-list", "--parents", "-n", "1", tip).decode().split() == [tip, RECOVERY_BASE]
            and recovery_delta(RECOVERY_BASE, tip) == RECOVERY_DELTA,
            "The exact beta recovery requires the reviewed single-parent squash")


def check_main_beta_source(record, *, exact_recovery=False):
    tip = ENV["GITHUB_SHA"]
    require(rc.channel_for(MAIN, tip, rc.branch_state()) == "beta",
            "Completion recovery requires current main and no release freeze")
    # run_job already proved the producer SHA is on this checkout's first-parent history.
    changed = rc.command("git", "log", "--first-parent", "--diff-merges=first-parent", "--no-renames",
                         "--format=", "--name-only", "-z", f"{record['sha']}..{tip}")
    require(all((exact_recovery and path.decode() in RECOVERY_PATHS)
                or path in (b"AGENTS.md", b"README.md")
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


def run_job(rid, attempt, workflow, event, name, *, failed=False, exact_recovery=False):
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
        if exact_recovery:
            require(recovery_request(rid, attempt) and workflow == "testflight" and sha == RECOVERY_BASE)
            require_recovery_squash()
            policy.remove("scripts/ios_evidence.py")  # Already compared by the exact squash check.
        require(not rc.command("git", "diff", "--name-only", sha, "HEAD", "--", *policy))
    jobs = rc.pages(rc.repo_path(f"{prefix}/attempts/{attempt}/jobs?per_page=100"))
    job = one(j for page in jobs for j in page["jobs"] if j["name"] == name)
    require(job["run_id"] == rid and job["head_sha"] == sha and (failed or job["conclusion"] == "success"))
    return run, job


def successful_step(job, name):
    result = one(s for s in job["steps"] if s["name"] == name)
    require(result["conclusion"] == "success")
    return result


def step(job, name):
    result = successful_step(job, name)
    start, end = date(result["started_at"]), date(result["completed_at"])
    require(start <= end)
    return start, end


def artifact(run, job, label, name, filename="release.json", *, rounded=None, expected_id=None):
    pages = rc.pages(rc.repo_path(f"actions/runs/{run['id']}/artifacts?per_page=100"))
    a = one(a for p in pages for a in p["artifacts"] if a["name"] == name)
    start, end = step(job, label)
    created = date(a["created_at"])
    require(not a["expired"] and a["workflow_run"]["id"] == run["id"]
            and a["workflow_run"]["head_sha"] == run["head_sha"]
            and a["size_in_bytes"] < 65536 and (expected_id is None or a["id"] == expected_id))
    if rounded is None:
        require(start <= created.replace(microsecond=0) <= end)
    else:
        require(re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?Z", a["created_at"]))
        require(start <= created <= end + timedelta(seconds=1))
        rounded(label, a, start, end, created)
    raw = rc.command("gh", "api", rc.repo_path(f"actions/artifacts/{a['id']}/zip"))
    require(a["digest"] == "sha256:" + hashlib.sha256(raw).hexdigest())
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        require(z.namelist() == [filename] and z.infolist()[0].file_size < 65536)
        return json.loads(z.read(filename))


def upload_log_attribution(run, job):
    """Only the named upload action's platform-separated step log can bind a late artifact ID."""
    raw = rc.command("gh", "api", rc.repo_path(f"actions/runs/{run['id']}/attempts/{run['run_attempt']}/logs"))
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        for label in ("Seal intent", "Record upload"):
            number = successful_step(job, label)["number"]
            require(type(number) is int and number > 0)
            entry = one(i for i in z.infolist() if re.fullmatch(rf"deploy/0*{number}_{label}\.txt", i.filename))
            require(entry.file_size < 65536)
            yield label, z.read(entry).decode()


def require_recovery_job(job):
    require(job["id"] == 164830004155 and job["started_at"] == "2027-01-02T01:02:30Z"
            and job["completed_at"] == "2027-01-02T01:10:04Z")
    for label, number, start, end in (
        ("Seal intent", 7, "01:03:21", "01:03:22"),
        ("Checkout selected source", 8, "01:03:22", "01:03:32"),
        ("Upload to TestFlight", 21, "01:08:26", "01:09:52"),
        ("Record upload", 22, "01:09:52", "01:09:53"),
    ):
        row = successful_step(job, label)
        require(row["number"] == number and row["started_at"] == f"2027-01-02T{start}Z"
                and row["completed_at"] == f"2027-01-02T{end}Z")


def upload(rid, attempt, preview, *, recover_main=False):
    workflow = "mobile-preview" if preview else "testflight"
    exact_recovery = recover_main and recovery_request(rid, attempt)
    run, job = run_job(rid, attempt, workflow, ["push"] if exact_recovery else ["workflow_dispatch", "push"],
                       "ios / deploy" if preview else "deploy", exact_recovery=exact_recovery)
    if exact_recovery:
        require_recovery_job(job)
    start, end = step(job, "Upload to TestFlight")
    require(step(job, "Seal intent")[1] <= step(job, "Checkout selected source")[0] <= start
            and end <= step(job, "Record upload")[0])
    logs = {}

    def corroborate(label, item, step_start, step_end, created):
        if created <= step_end and not exact_recovery:
            return
        upload_step = successful_step(job, "Upload to TestFlight")
        recording = successful_step(job, "Record upload")
        numbers = [s["number"] for s in job["steps"]]
        require(numbers == sorted(set(numbers)) and recording["number"] == upload_step["number"] + 1)
        if label == "Seal intent":
            seal = successful_step(job, label)
            checkout = successful_step(job, "Checkout selected source")
            checkout_start, checkout_end = step(job, "Checkout selected source")
            require(checkout["number"] == seal["number"] + 1
                    and checkout_start <= created < checkout_end <= start
                    and all(s["number"] in (seal["number"], checkout["number"])
                            or date(s["completed_at"]) <= step_start or date(s["started_at"]) > created
                            for s in job["steps"]))
        if exact_recovery:
            # The reviewed high-resolution output binds these immutable IDs.
            # Check the pins even if a replacement claims an in-window timestamp.
            require((item["id"], item["created_at"]) == RECOVERY_ARTIFACTS[label]
                    and (item["size_in_bytes"], item["digest"]) == RECOVERY_ZIP)
            return
        if not logs:
            logs.update(upload_log_attribution(run, job))
        line = (rf"(\S+) Artifact {re.escape(item['name'])} has been successfully uploaded! "
                r"Final size is (\d+) bytes\. Artifact ID is (\d+)")
        stamp, size, aid = one(m.groups() for text in logs[label].splitlines() if (m := re.fullmatch(line, text)))
        require(int(size) == item["size_in_bytes"] and int(aid) == item["id"]
                and step_end <= date(stamp) < created)

    completion = completion_context("workflow_dispatch" if recover_main else "workflow_run")
    rounded = corroborate if not preview and completion else None
    record = artifact(run, job, "Seal intent", f"ios-intent-{attempt}", rounded=rounded)
    require(artifact(run, job, "Record upload", f"ios-release-record-{attempt}", rounded=rounded) == record)
    require(record["repository"] == REPO and record["platform"] == "ios" and record["schema"] == 1
            and record["policy"] == run["head_sha"] and record["run_id"] == rid
            and record["run_attempt"] == attempt == 1
            and re.fullmatch("[1-9][0-9]*", record["build_number"]) and rc.SHA.fullmatch(record["sha"]))
    if exact_recovery:
        require(record["channel"] == "beta" and record["version"] == "1.5.0" and record["build_number"] == "460")
    if preview:
        require(run["event"] == "workflow_dispatch" and record["channel"] == "preview"
                and run["display_title"] == f"Phone preview PR {record['pr']} at {record['reviewed_sha']}")
        approvals = [a for a in rc.api(rc.repo_path(f"actions/runs/{rid}/approvals"))
                     if any(e["name"] == "mobile-preview" for e in a["environments"])]
        require(approvals and all(a["state"].lower() == "approved" and a["user"]["login"] == "windoze95"
                                  for a in approvals))
    elif record["channel"] == "candidate":
        require(not logs)
        require(run["event"] == "workflow_dispatch" and record["ref"].startswith("refs/heads/release/"))
    else:
        require(record["channel"] == "beta" and record["ref"] == MAIN and record["sha"] == run["head_sha"])
    if recover_main and record["channel"] == "beta":
        require(not preview and record["ci_head"] == record["sha"])
        check_main_beta_source(record, exact_recovery=exact_recovery)
        if exact_recovery:
            verify_ci(record, original=True)
            verify_ci(dict(record, sha=ENV["GITHUB_SHA"], ci_head=ENV["GITHUB_SHA"]))
        else:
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
