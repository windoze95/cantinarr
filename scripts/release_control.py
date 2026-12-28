#!/usr/bin/env python3
"""Release routing and provenance shared by the publishing workflows.

GitHub run artifacts are receipts, not user-supplied build selectors. Production
accepts only successful candidate runs from the expected workflow and commit.
All GitHub reads fail closed; an unavailable API is never an empty release list.
"""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
from urllib.parse import urlencode
import zipfile

VERSION = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\Z")
SHA = re.compile(r"[0-9a-f]{40}\Z")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
PRERELEASE = re.compile(r"v" + VERSION.pattern.removesuffix(r"\Z") + r"-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*\Z")
WORKFLOWS = {"server": "docker.yml", "ios": "testflight.yml", "android": "playstore.yml"}


class ReleaseError(Exception):
    pass


class ReleasePaused(ReleaseError):
    """A release freeze has taken public beta ownership from an unchanged main."""


class ArtifactMissing(ReleaseError):
    pass


def command(*args):
    result = subprocess.run(args, capture_output=True, check=False)
    if result.returncode:
        raise ReleaseError(f"{args[0]} failed: {result.stderr.decode(errors='replace')[:500]}")
    return result.stdout


def api(path):
    return json.loads(command("gh", "api", path))


def pages(path):
    return json.loads(command("gh", "api", "--paginate", "--slurp", path))


def repo_path(suffix):
    return f"repos/{os.environ['GITHUB_REPOSITORY']}/{suffix}"


def select_pr_preview(run_id, attempt):
    workflow = api(repo_path("actions/workflows/docker.yml"))
    run = api(repo_path(f"actions/runs/{run_id}"))
    repository = os.environ["GITHUB_REPOSITORY"]
    if (run["id"] != run_id or run["run_attempt"] != attempt or run["workflow_id"] != workflow["id"]
            or run["path"].split("@", 1)[0] != ".github/workflows/docker.yml"
            or run["repository"]["full_name"] != repository
            or run["event"] != "pull_request" or run["status"] != "completed" or run["conclusion"] != "success"
            or not SHA.fullmatch(run["head_sha"])):
        raise ReleaseError("Preview needs the exact successful Docker PR run and attempt")
    attempt_run = api(repo_path(f"actions/runs/{run_id}/attempts/{attempt}"))
    if (attempt_run["id"] != run_id or attempt_run["run_attempt"] != attempt
            or attempt_run["status"] != "completed" or attempt_run["conclusion"] != "success"
            or attempt_run["head_sha"] != run["head_sha"]):
        raise ReleaseError("Docker run attempt no longer matches the completed event")
    head_repo, head_branch = run["head_repository"], run["head_branch"]
    if not head_repo or not head_branch:
        raise ReleaseError("Preview run has no head repository or branch")
    query = urlencode({"state": "open", "head": f"{head_repo['owner']['login']}:{head_branch}", "per_page": 100})
    matches = [pr for page in pages(repo_path(f"pulls?{query}")) for pr in page
               if (pr["head"]["repo"] or {}).get("id") == head_repo["id"] and pr["head"]["ref"] == head_branch]
    if len(matches) != 1:
        raise ReleaseError("Preview run must match exactly one open PR")
    pr = matches[0]
    number, revision = pr["number"], pr["merge_commit_sha"]
    if (type(number) is not int or number < 1 or pr["state"] != "open"
            or pr["base"]["repo"]["full_name"] != repository
            or not (pr["base"]["ref"] == "main" or pr["base"]["ref"].startswith("release/"))
            or pr["head"]["sha"] != run["head_sha"] or not SHA.fullmatch(revision or "")
            or pr["created_at"] > run["created_at"]
            or (run.get("pull_requests") and {item["number"] for item in run["pull_requests"]} != {number})):
        raise ReleaseError("Preview run does not match the current open PR revision")
    query = urlencode({"event": "pull_request", "head_sha": run["head_sha"], "per_page": 100})
    for page in pages(repo_path(f"actions/workflows/docker.yml/runs?{query}")):
        if any(other["run_number"] > run["run_number"] and other["head_branch"] == head_branch
               and (other["head_repository"] or {}).get("id") == head_repo["id"]
               for other in page["workflow_runs"]):
            raise ReleaseError("A newer Docker run superseded this preview")
    name = f"pr-preview-image-{attempt}"
    artifacts = [artifact for page in pages(repo_path(f"actions/runs/{run_id}/artifacts?per_page=100"))
                 for artifact in page["artifacts"] if artifact["name"] == name]
    if (len(artifacts) != 1 or artifacts[0]["expired"] is not False
            or not DIGEST.fullmatch(artifacts[0].get("digest") or "")
            or type(artifacts[0]["id"]) is not int or artifacts[0]["id"] < 1
            or not attempt_run["run_started_at"] < artifacts[0]["created_at"] <= attempt_run["updated_at"]):
        raise ReleaseError("Preview needs one retained, checksummed image artifact from this attempt")
    return {"number": number, "revision": revision, "artifact_id": artifacts[0]["id"],
            "artifact_digest": artifacts[0]["digest"]}


def extract_preview_archive(archive, digest, payload):
    with archive.open("rb") as stream:
        if f"sha256:{hashlib.file_digest(stream, 'sha256').hexdigest()}" != digest:
            raise ReleaseError("Preview artifact checksum mismatch")
    with zipfile.ZipFile(archive) as zipped:
        if zipped.namelist() != ["pr-preview-image.tar.zst"]:
            raise ReleaseError("Preview artifact must contain only the compressed image")
        with zipped.open("pr-preview-image.tar.zst") as source, payload.open("wb") as destination:
            shutil.copyfileobj(source, destination)


def branch_state():
    branches = [b for page in pages(repo_path("branches?per_page=100")) for b in page]
    return {b["name"]: b["commit"]["sha"] for b in branches}


def release_branch_version(branch):
    version = branch.removeprefix("release/")
    if not branch.startswith("release/") or not VERSION.fullmatch(version):
        raise ReleaseError("Candidate branch must be release/X.Y.Z")
    return version


def channel_for(ref, sha, branches):
    """A single live release branch owns public betas until it is deleted."""
    active = [name for name in branches if name.startswith("release/")]
    for name in active:
        release_branch_version(name)
    if len(active) > 1:
        raise ReleaseError("Multiple release branches exist; keep only one active candidate")
    branch = ref.removeprefix("refs/heads/")
    if not ref.startswith("refs/heads/") or branch not in {"main", *active}:
        raise ReleaseError("Publishing is allowed only from main or the active release branch")
    if branches.get(branch) != sha:
        return "superseded"
    if branch == "main":
        return "paused" if active else "beta"
    return "candidate"


def emit(values):
    if output := os.environ.get("GITHUB_OUTPUT"):
        with open(output, "a") as stream:
            for key, value in values.items():
                value = str(value)
                if "\n" in value or "\r" in value:
                    raise ReleaseError("Workflow output must be a single line")
                stream.write(f"{key}={value}\n")


def preview_source(pr, reviewed_sha):
    if not SHA.fullmatch(reviewed_sha or "") or pr["head"]["sha"] != reviewed_sha:
        raise ReleaseError("Reviewed head SHA must equal the PR's current full head SHA")
    if pr["state"] != "open" or pr.get("draft") or not SHA.fullmatch(pr.get("merge_commit_sha") or ""):
        raise ReleaseError("Preview requires an open, ready PR with a merge commit")
    if pr["base"]["ref"] != "main" and not pr["base"]["ref"].startswith("release/"):
        raise ReleaseError("Preview PR must target main or a release branch")
    return {"sha": pr["merge_commit_sha"], "ci_head": reviewed_sha,
            "ref": f"refs/pull/{pr['number']}/merge", "channel": "preview",
            "pr": pr["number"], "reviewed_sha": reviewed_sha}


def prepare():
    number = os.environ.get("PREVIEW_PR", "")
    if candidate := os.environ.get("IOS_CANDIDATE", ""):
        if (number or os.environ["GITHUB_REF"] != "refs/heads/main"
                or os.environ["GITHUB_EVENT_NAME"] != "workflow_dispatch"):
            raise ReleaseError("Select iOS candidates from main only")
        release_branch_version(candidate)
        sha = branch_state()[candidate]
        source = {"sha": sha, "ci_head": sha, "ref": f"refs/heads/{candidate}", "channel": "candidate"}
    elif number:
        if not number.isdigit() or int(number) <= 0:
            raise ReleaseError("PR number must be positive")
        if os.environ["GITHUB_REF"] != "refs/heads/main":
            raise ReleaseError("Dispatch phone previews from main")
        actor = os.environ.get("GITHUB_TRIGGERING_ACTOR") or os.environ["GITHUB_ACTOR"]
        permission = api(repo_path(f"collaborators/{actor}/permission"))["permission"]
        if permission not in {"admin", "maintain", "write"}:
            raise ReleaseError("Only a repository maintainer may authorize a phone preview")
        source = preview_source(api(repo_path(f"pulls/{number}")), os.environ.get("REVIEWED_SHA", ""))
    else:
        ref, sha = os.environ["GITHUB_REF"], os.environ["GITHUB_SHA"]
        source = {"sha": sha, "ci_head": sha, "ref": ref,
                  "channel": channel_for(ref, sha, branch_state())}
    enabled = source["channel"] not in {"paused", "superseded"}
    if source["channel"] == "candidate" and os.environ.get("GITHUB_EVENT_NAME") != "workflow_dispatch":
        enabled = False
        message = ("Candidate mobile builds and store listings require manual workflow dispatch. "
                   "For a coordinated release, verify this commit's server candidate first.")
        print(f"::notice::{message}")
        if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
            with open(summary, "a") as stream:
                stream.write(f"### Candidate publishing held\n\n{message}\n\n")
    print(f"Publishing channel: {source['channel']} ({source['sha']})")
    emit({**source, "enabled": str(enabled).lower(), "source": json.dumps(source)})


def current(source, *, server=False):
    if source["channel"] == "preview":
        pr = api(repo_path(f"pulls/{source['pr']}"))
        checked = preview_source(pr, source["reviewed_sha"])
        if checked["sha"] != source["sha"]:
            raise ReleaseError("PR merge changed after testing; dispatch and review the new revision")
    else:
        channel = channel_for(source["ref"], source["sha"], branch_state())
        allowed = {source["channel"]}
        if server and source["ref"] == "refs/heads/main":
            allowed |= {"paused", "beta"}
        if channel not in allowed or channel == "superseded":
            if source["channel"] == "beta" and channel == "paused":
                raise ReleasePaused("Publishing paused: a release branch now owns public betas")
            raise ReleaseError(f"Publishing stopped: source is now {channel}")


def report_pause():
    message = ("A release branch now owns public beta publishing. This main run "
               "skipped further publishing; resume it after the release closes.")
    print(f"::notice::{message}")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(summary, "a") as stream:
            stream.write(f"### Publishing paused\n\n{message}\n\n")


def artifact_json(run, name, filename):
    # Rerunning failed jobs may reuse a receipt from an earlier successful job
    # in the same run. Prefer the newest attempt that actually produced one.
    stem = name.rsplit("-", 1)[0] + "-"
    artifacts = [a for page in pages(repo_path(f"actions/runs/{run['id']}/artifacts?per_page=100"))
                 for a in page["artifacts"] if a["name"].startswith(stem)
                 and a["name"][len(stem):].isdigit()
                 and int(a["name"][len(stem):]) <= run["run_attempt"] and not a["expired"]]
    if not artifacts:
        raise ArtifactMissing(f"No retained {name} artifact on run {run['id']}")
    artifacts.sort(key=lambda a: int(a["name"][len(stem):]), reverse=True)
    raw = command("gh", "api", repo_path(f"actions/artifacts/{artifacts[0]['id']}/zip"))
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        return json.loads(archive.read(filename))


def validate_record(record, run, platform):
    expected_path = f".github/workflows/{WORKFLOWS[platform]}"
    if run["conclusion"] != "success" or run["event"] not in {"push", "workflow_dispatch"}:
        raise ReleaseError("Production requires a successful branch build, never a PR preview")
    if run["path"].split("@")[0] != expected_path:
        raise ReleaseError("Build came from the wrong workflow")
    if (record.get("schema") != 1 or record.get("platform") != platform
            or record.get("repository") != os.environ["GITHUB_REPOSITORY"]
            or record.get("run_id") != run["id"]
            or not 1 <= record.get("run_attempt", 0) <= run["run_attempt"]
            or record.get("sha") != run["head_sha"]
            or record.get("ref") != f"refs/heads/{run['head_branch']}"
            or record.get("channel") != "candidate"):
        raise ReleaseError("Build receipt does not match its successful candidate run")
    release_branch_version(run["head_branch"])
    if not SHA.fullmatch(record["sha"]) or not VERSION.fullmatch(record.get("version", "")):
        raise ReleaseError("Invalid candidate version or source commit")
    if platform == "server":
        if record["version"] != release_branch_version(run["head_branch"]):
            raise ReleaseError("Server version must match its release branch")
        if not DIGEST.fullmatch(record.get("digest", "")):
            raise ReleaseError("Invalid server image digest")
    elif not re.fullmatch(r"[1-9]\d*", record.get("build_number", "")):
        raise ReleaseError("Invalid mobile build number")
    return record


def select_record(platform, run_id):
    if platform == "ios":
        from ios_evidence import completed
        return completed(int(run_id))
    run = api(repo_path(f"actions/runs/{int(run_id)}"))
    record = artifact_json(run, f"{platform}-release-record-{run['run_attempt']}", "release.json")
    return validate_record(record, run, platform)


def write_record(source, platform):
    version = os.environ["BUILD_VERSION"]
    if not VERSION.fullmatch(version):
        raise ReleaseError("Build version must be X.Y.Z")
    record = {**source, "schema": 1, "platform": platform, "version": version,
              "run_id": int(os.environ["GITHUB_RUN_ID"]),
              "run_attempt": int(os.environ["GITHUB_RUN_ATTEMPT"]),
              "repository": os.environ["GITHUB_REPOSITORY"]}
    if platform == "server":
        record["digest"] = os.environ["IMAGE_DIGEST"]
    else:
        record["build_number"] = os.environ["BUILD_NUMBER"]
    record["min_app_version"] = re.search(r'const MinAppVersion = "([^"]+)"',
        Path("server/internal/version/version.go").read_text())[1]
    record["min_server_version"] = re.search(r"const String minServerVersion = '([^']+)'",
        Path("app/lib/core/utils/version_compat.dart").read_text())[1]
    Path("release.json").write_text(json.dumps(record, indent=2) + "\n")
    print(json.dumps(record, indent=2))


def wait_ci(sha, ci_head, minutes):
    deadline = time.monotonic() + minutes * 60
    while True:
        runs = api(repo_path(f"actions/workflows/ci.yml/runs?head_sha={ci_head}&per_page=100"))["workflow_runs"]
        for run in runs:
            if run["conclusion"] == "success":
                try:
                    receipt = artifact_json(run, f"ci-source-{run['run_attempt']}", "ci-source.json")
                except ArtifactMissing:
                    continue
                if receipt.get("sha") == sha:
                    print(f"CI proved {sha}: {run['html_url']}")
                    return
        # Branch pushes test their head directly. PR runs need the checkout
        # receipt because GitHub records their head, not the tested merge SHA.
        relevant = [r for r in runs if r["event"] == "push" and r["head_sha"] == sha]
        if relevant and all(r.get("status") == "completed" for r in relevant):
            raise ReleaseError(f"CI did not pass for {sha}; fix or rerun CI before publishing")
        if time.monotonic() >= deadline:
            raise ReleaseError(f"No successful CI run proved the exact checkout {sha}")
        print(f"Waiting for CI evidence for {sha}", flush=True)
        time.sleep(20)


def find_server(sha, version):
    # A rebuild of the same commit can have a different digest. The maintainer's
    # recorded selection, rather than the newest Docker run, decides what ships.
    runs = [run for page in pages(repo_path("actions/workflows/release-candidate.yml/runs"
        "?branch=main&event=workflow_dispatch&status=success&per_page=100")) for run in page["workflow_runs"]]
    for run in runs:
        if (run["conclusion"] != "success" or run["head_branch"] != "main"
                or run["event"] != "workflow_dispatch"
                or run["path"].split("@")[0] != ".github/workflows/release-candidate.yml"):
            continue
        manifest = artifact_json(run, f"release-candidate-{run['run_attempt']}", "release-candidate.json")
        chosen = manifest.get("components", {}).get("server", {})
        if chosen.get("sha") == sha and chosen.get("version") == version:
            verified = combine_records(manifest["components"], manifest.get("verification", ""))
            if verified != manifest or select_record("server", chosen["run_id"]) != chosen:
                raise ReleaseError("Recorded server candidate no longer matches its build receipt")
            return manifest
    raise ReleaseError("Record a verified server candidate for this tag's exact commit and version before tagging")


def combine_records(records, verification):
    if not records or not verification.strip():
        raise ReleaseError("Select candidate runs and record the actual verification performed")
    if len({(r["sha"], r["ref"]) for r in records.values()}) != 1:
        raise ReleaseError("Candidate components were built from different commits")
    first = next(iter(records.values()))
    return {"schema": 1, "sha": first["sha"], "ref": first["ref"],
            "components": records, "verification": verification}


def candidate_manifest():
    records = {}
    for platform in WORKFLOWS:
        if run_id := os.environ.get(platform.upper() + "_RUN", ""):
            record = select_record(platform, int(run_id))
            current(record)
            records[platform] = record
    manifest = combine_records(records, os.environ.get("VERIFICATION", ""))
    Path("release-candidate.json").write_text(json.dumps(manifest, indent=2) + "\n")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(summary, "a") as stream:
            stream.write(f"## Release candidate\n\nCommit: `{manifest['sha']}`\n\n")
            for name, record in records.items():
                stream.write(f"- {name}: {record['version']} ({record.get('build_number', record.get('digest'))})\n")


def inspect_image(image, *, config=False):
    args = ["docker", "buildx", "imagetools", "inspect"]
    if config:
        args += ["--format", "{{json .Image}}"]
    result = subprocess.run([*args, image], capture_output=True, text=True, check=False)
    if result.returncode == 0:
        if config:
            return json.loads(result.stdout)
        match = re.search(r"^Digest:\s+(sha256:[0-9a-f]{64})", result.stdout, re.MULTILINE)
        if match:
            return match[1]
        raise ReleaseError("Registry returned no image digest")
    error = result.stderr.lower()
    if any(word in error for word in ("unauthorized", "denied", "forbidden", "authenticate", "authorize")):
        raise ReleaseError("Could not inspect the published image; registry access failed")
    if "manifest unknown" in error or "not found" in error:
        return None
    raise ReleaseError("Could not inspect the published image; registry access failed")


def promote_server(record):
    image = "ghcr.io/" + os.environ["GITHUB_REPOSITORY"].lower()
    source = f"{image}@{record['digest']}"
    manifest = json.loads(command("docker", "buildx", "imagetools", "inspect", "--raw", source))
    architectures = {m.get("platform", {}).get("architecture") for m in manifest.get("manifests", [])}
    if not {"amd64", "arm64"}.issubset(architectures):
        raise ReleaseError("Candidate is not a multi-architecture image")
    releases = [r for page in pages(repo_path("releases?per_page=100")) for r in page
                if not r["draft"] and not r["prerelease"] and VERSION.fullmatch(r["tag_name"].removeprefix("v"))]
    target = tuple(map(int, record["version"].split(".")))
    if any(tuple(map(int, r["tag_name"].removeprefix("v").split("."))) > target for r in releases):
        raise ReleaseError("A newer stable release already exists; refusing to roll latest backward")
    # A previous run may have moved latest before GitHub Release creation
    # failed. Inspect its actual configs as well as the release list.
    configs = inspect_image(f"{image}:latest", config=True)
    if configs:
        for config in configs.values():
            version = config["config"]["Labels"]["org.opencontainers.image.version"].removeprefix("v").split("-")[0]
            if not VERSION.fullmatch(version):
                raise ReleaseError("Cannot establish the version currently published as latest")
            if tuple(map(int, version.split("."))) > target:
                raise ReleaseError("A newer image is already latest; refusing an older retry")
    # Published numbered images are immutable, including retries after partial publication.
    existing = inspect_image(f"{image}:{record['version']}")
    if existing and existing != record["digest"]:
        raise ReleaseError("Numbered image already exists with another digest")
    for tag in (record["version"], ".".join(record["version"].split(".")[:2]), "latest"):
        command("docker", "buildx", "imagetools", "create", "--tag", f"{image}:{tag}", source)
        if inspect_image(f"{image}:{tag}") != record["digest"]:
            raise ReleaseError(f"Published {tag} does not match the tested candidate digest")
    print(f"Promoted tested image {record['digest']} as {record['version']} and latest")


def verify_published_binary_image(tag, digest):
    image = "ghcr.io/" + os.environ["GITHUB_REPOSITORY"].lower()
    if not DIGEST.fullmatch(digest or "") or inspect_image(f"{image}:{tag[1:]}") != digest:
        raise ReleaseError("Published numbered image does not match the recorded digest")
    return f"{image}@{digest}"


def read_binary_evidence(tag, sha, *, minutes):
    stable = tag.startswith("v") and VERSION.fullmatch(tag[1:]) is not None
    prerelease = PRERELEASE.fullmatch(tag) is not None
    if not (stable or prerelease) or not SHA.fullmatch(sha or ""):
        raise ReleaseError("Binary extraction requires a supported release tag and full SHA")
    names = {"release.json", "release-candidate.json"} if stable else {"prerelease-release.json"}
    deadline = time.monotonic() + minutes * 60
    while True:
        try:
            release = api(repo_path(f"releases/tags/{tag}"))
        except ReleaseError as error:
            if "HTTP 404" not in str(error):
                raise
        else:
            if release["draft"] is not False or release["tag_name"] != tag or release["prerelease"] is not prerelease:
                raise ReleaseError("GitHub Release does not match the requested tag and channel")
            assets = {}
            for page in pages(repo_path(f"releases/{release['id']}/assets?per_page=100")):
                for asset in page:
                    if asset["name"] in names:
                        if asset["name"] in assets:
                            raise ReleaseError("Ambiguous image evidence attached to the release")
                        if asset["uploader"]["login"] != "github-actions[bot]":
                            raise ReleaseError("Image evidence was not attached by GitHub Actions")
                        assets[asset["name"]] = asset
            if set(assets) == names and all(asset["state"] == "uploaded" for asset in assets.values()):
                return {name: json.loads(command("gh", "api", "-H", "Accept: application/octet-stream",
                                                repo_path(f"releases/assets/{asset['id']}")))
                        for name, asset in assets.items()}
        if time.monotonic() >= deadline:
            raise ArtifactMissing("No complete image evidence attached to this published release")
        time.sleep(20)


def binary_image(tag, sha, *, minutes):
    evidence = read_binary_evidence(tag, sha, minutes=minutes)
    if "release.json" in evidence:
        record = evidence["release.json"]
        manifest = evidence["release-candidate.json"]
        components = manifest["components"]
        if (manifest != combine_records(components, manifest["verification"]) or components.get("server") != record
                or record["channel"] != "candidate" or record["ref"] != f"refs/heads/release/{tag[1:]}"):
            raise ReleaseError("Promoted server receipt does not match the combined candidate record")
    else:
        record = evidence["prerelease-release.json"]
        if record["channel"] != "prerelease" or record["ref"] != f"refs/tags/{tag}":
            raise ReleaseError("Published prerelease receipt does not match the requested tag")
    if (record["schema"] != 1 or record["platform"] != "server" or record["sha"] != sha
            or record["version"] != tag[1:] or record["repository"] != os.environ["GITHUB_REPOSITORY"]):
        raise ReleaseError("Published image receipt does not match the requested version and commit")
    return verify_published_binary_image(tag, record["digest"])


def check_prerelease(tag, sha):
    """Only a new prerelease may push. Tag workflows share a concurrency group."""
    if not PRERELEASE.fullmatch(tag) or not SHA.fullmatch(sha):
        raise ReleaseError("Invalid prerelease tag or commit")
    image = "ghcr.io/" + os.environ["GITHUB_REPOSITORY"].lower()
    existing = inspect_image(f"{image}:{tag[1:]}")
    if existing is not None:
        # Reuse the recovery checks, including the archived receipt's uploader,
        # source and digest. Never mint evidence from a tag after a partial push.
        if binary_image(tag, sha, minutes=0) != f"{image}@{existing}":
            raise ReleaseError("Prerelease digest changed during verification")
        print(f"Verified existing prerelease {tag}; skipping publication")
        return False
    # A missing image for an existing release is not a first publication.
    if any(release["tag_name"] == tag for page in pages(repo_path("releases?per_page=100")) for release in page):
        raise ReleaseError("Existing prerelease is missing its numbered image")
    return True


def record_prerelease():
    tag, sha = os.environ["GITHUB_REF_NAME"], os.environ["GITHUB_SHA"]
    digest = os.environ["IMAGE_DIGEST"]
    if not PRERELEASE.fullmatch(tag) or not SHA.fullmatch(sha):
        raise ReleaseError("Invalid prerelease tag or commit")
    verify_published_binary_image(tag, digest)
    record = {"schema": 1, "platform": "server", "channel": "prerelease", "ref": f"refs/tags/{tag}",
              "sha": sha, "version": tag[1:], "repository": os.environ["GITHUB_REPOSITORY"], "digest": digest}
    Path("prerelease-release.json").write_text(json.dumps(record, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["prepare", "current", "record", "select", "ci", "server", "promote-server",
                                           "manifest", "pr-preview", "preview-archive", "binary-image",
                                           "check-prerelease", "record-prerelease"])
    parser.add_argument("--platform", choices=list(WORKFLOWS))
    parser.add_argument("--run-id", type=int)
    parser.add_argument("--attempt", type=int)
    parser.add_argument("--tag")
    parser.add_argument("--archive", type=Path)
    parser.add_argument("--digest")
    parser.add_argument("--payload", type=Path)
    parser.add_argument("--sha")
    parser.add_argument("--ci-head")
    parser.add_argument("--minutes", type=int, default=45)
    parser.add_argument("--skip-paused", action="store_true",
                        help="For current, emit enabled=false instead of failing an expected beta freeze")
    args = parser.parse_args()
    try:
        if args.action == "prepare":
            prepare()
        elif args.action == "manifest":
            candidate_manifest()
        elif args.action == "current":
            try:
                current(json.loads(os.environ["SOURCE_JSON"]), server=args.platform == "server")
            except ReleasePaused:
                if not args.skip_paused:
                    raise
                emit({"enabled": "false"})
                report_pause()
            else:
                emit({"enabled": "true"})
        elif args.action == "record":
            write_record(json.loads(os.environ["SOURCE_JSON"]), args.platform)
        elif args.action == "ci":
            if not SHA.fullmatch(args.sha or "") or not SHA.fullmatch(args.ci_head or args.sha):
                raise ReleaseError("CI requires full commit SHAs")
            wait_ci(args.sha, args.ci_head or args.sha, args.minutes)
        elif args.action == "promote-server":
            promote_server(json.loads(Path("release.json").read_text()))
        elif args.action == "pr-preview":
            print(json.dumps(select_pr_preview(args.run_id, args.attempt)))
        elif args.action == "preview-archive":
            extract_preview_archive(args.archive, args.digest, args.payload)
        elif args.action == "binary-image":
            emit({"ref": binary_image(args.tag, args.sha, minutes=args.minutes)})
        elif args.action == "check-prerelease":
            publish = check_prerelease(os.environ["GITHUB_REF_NAME"], os.environ["GITHUB_SHA"])
            emit({"publish": "true" if publish else "false"})
        elif args.action == "record-prerelease":
            record_prerelease()
        else:
            if args.action == "server":
                tag = os.environ["GITHUB_REF_NAME"]
                if not tag.startswith("v") or not VERSION.fullmatch(tag[1:]):
                    raise ReleaseError("Stable server releases require vX.Y.Z tags")
                manifest = find_server(os.environ["GITHUB_SHA"], tag[1:])
                record = manifest["components"]["server"]
                current(record)
                Path("release-candidate.json").write_text(json.dumps(manifest, indent=2) + "\n")
            else:
                record = select_record(args.platform, args.run_id)
            Path("release.json").write_text(json.dumps(record, indent=2) + "\n")
            emit({**{k: record[k] for k in ("sha", "version", "ref")},
                  "build_number": record.get("build_number", ""), "digest": record.get("digest", "")})
    except (ReleaseError, KeyError, ValueError, TypeError, OSError, zipfile.BadZipFile) as error:
        sys.exit(f"error: {error}")


if __name__ == "__main__":
    main()
