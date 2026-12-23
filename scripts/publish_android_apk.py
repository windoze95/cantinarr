#!/usr/bin/env python3
"""Attach the exact verified Play APK to its existing stable GitHub release."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

from release_control import api, emit, repo_path, ReleaseError, SHA, VERSION

PACKAGE = "codes.julian.cantinarr"
# First supported sideload build: avoid backfilling the legacy Play-only releases.
UNIFIEDPUSH = "bc278d3b4fa7d3d5f5edf244b9897463c0d77147"


def command(*args):
    return subprocess.check_output(args, text=True)


def digest(path):
    sha = hashlib.sha256()
    with path.open("rb") as file:
        for chunk in iter(lambda: file.read(1024 * 1024), b""):
            sha.update(chunk)
    return sha.hexdigest()


def verify(apk, cert, version, code, sdk):
    certs = re.findall(r"^Signer #\d+ certificate SHA-256 digest: ([0-9a-fA-F]+)$",
                       command(str(sdk / "apksigner"), "verify", "--print-certs", str(apk)), re.M)
    if [value.lower() for value in certs] != [cert]:
        raise ReleaseError("APK signer does not match the Play app signing certificate")
    badging = command(str(sdk / "aapt"), "dump", "badging", str(apk))
    identity = re.match(r"package: name='([^']+)' versionCode='([^']+)' versionName='([^']+)'", badging)
    if not identity or identity.groups() != (PACKAGE, code, version):
        raise ReleaseError("APK package, version code or version name does not match the production candidate")


def valid_tag(tag):
    return tag.startswith("v") and VERSION.fullmatch(tag[1:])


def stable_release(tag, sha):
    release = api(repo_path(f"releases/tags/{tag}"))
    if release["tag_name"] != tag or release["draft"] or release["prerelease"]:
        raise ReleaseError(f"{tag} is not an existing public stable GitHub release")
    if api(repo_path(f"commits/{tag}"))["sha"] != sha:
        raise ReleaseError(f"{tag} does not point at the tested Play candidate")
    return release


def asset_names(version, code):
    apk = f"cantinarr-android-{version}-{code}-universal.apk"
    return apk, apk + ".sha256"


def is_stable(release):
    return valid_tag(release["tag_name"]) and not release["draft"] and not release["prerelease"]


def select(tag):
    if tag:
        if not valid_tag(tag):
            raise ReleaseError("Use an existing stable vX.Y.Z release tag")
        release = api(repo_path(f"releases/tags/{tag}"))
        if release["tag_name"] != tag or not is_stable(release):
            raise ReleaseError("APK publishing requires an existing stable vX.Y.Z release")
        releases = [release]
    else:
        # A server-only release can become Latest before a previous Android
        # candidate clears Play review. Keep checking both, not just Latest.
        releases = [release for release in api(repo_path("releases?per_page=100"))
                    if is_stable(release)][:12]
    candidates = [item for release in releases if (item := candidate(release, bool(tag)))]
    emit({"candidates": json.dumps(candidates, separators=(",", ":"))})


def candidate(release, explicit):
    repo = os.environ["GITHUB_REPOSITORY"]
    tag = release["tag_name"]
    assets = {asset["name"]: asset for asset in release["assets"]}
    if "release-candidate.json" not in assets:
        print(f"{tag} has no recorded release candidate yet")
        return None
    sha = api(repo_path(f"commits/{tag}"))["sha"]
    if not SHA.fullmatch(sha):
        raise ReleaseError("GitHub did not resolve the stable tag to a commit")
    ancestry = api(repo_path(f"compare/{UNIFIEDPUSH}...{sha}"))["status"]
    if ancestry not in ("ahead", "identical"):
        print(f"{tag} predates UnifiedPush; no sideload asset is due")
        return
    manifest = json.loads(command("gh", "release", "download", tag, "--repo", repo,
                                  "--pattern", "release-candidate.json", "--output", "-"))
    android = manifest["components"].get("android")
    if android is None:
        print(f"{tag} did not include an Android candidate")
        return
    ref = f"refs/heads/release/{tag[1:]}"
    version, code = android.get("version", ""), android.get("build_number", "")
    if (manifest["schema"] != 1 or manifest["sha"] != sha or manifest["ref"] != ref
            or android.get("schema") != 1 or android.get("repository") != repo
            or android.get("platform") != "android" or android.get("channel") != "candidate"
            or android.get("sha") != sha or android.get("ref") != ref
            or not VERSION.fullmatch(version) or not re.fullmatch(r"[1-9][0-9]*", code)):
        raise ReleaseError("Stable release does not identify its exact Android candidate")
    names = asset_names(version, code)
    if all(assets.get(name, {}).get("state") == "uploaded" for name in names) and not explicit:
        print(f"{tag} already has the APK and checksum")
        return
    return {"tag": tag, "version": version, "version_code": code, "sha": sha}


def empty_starter(asset):
    return asset.get("state") == "starter" and asset.get("size") == 0


def attach(staged, release, tag, repo, sha):
    existing = {asset["name"]: asset for asset in release["assets"]}
    with TemporaryDirectory() as directory:
        pending = []
        for path in staged:
            asset = existing.get(path.name)
            if asset is not None and not empty_starter(asset):
                command("gh", "release", "download", tag, "--repo", repo, "--pattern",
                        path.name, "--dir", directory)
                if digest(Path(directory) / path.name) != digest(path):
                    raise ReleaseError(f"Release already has a different {path.name}; not replacing it")
            else:
                pending.append(path)
        for path in pending:
            # Recheck release and source just before each write. Do not clobber a concurrent upload.
            current = stable_release(tag, sha)
            fresh = next((asset for asset in current["assets"] if asset["name"] == path.name), None)
            if fresh is not None and empty_starter(fresh):
                # GitHub may leave a zero-byte starter with this name after a 502.
                # Delete by ID, never by name, and never delete an uploaded asset.
                command("gh", "api", "--method", "DELETE", repo_path(f"releases/assets/{int(fresh['id'])}"))
            command("gh", "release", "upload", tag, str(path), "--repo", repo)
    actual = {asset["name"]: asset for asset in stable_release(tag, sha)["assets"]}
    for path in staged:
        if actual.get(path.name, {}).get("digest") != "sha256:" + digest(path):
            raise ReleaseError(f"Could not verify uploaded digest for {path.name}")
    print(actual[staged[0].name]["browser_download_url"])


def publish(tag, version, code, sha, build_tools):
    if not valid_tag(tag) or not VERSION.fullmatch(version) or not re.fullmatch(r"[1-9][0-9]*", code) or not SHA.fullmatch(sha):
        raise ReleaseError("Invalid release candidate selection")
    release = stable_release(tag, sha)
    repo = os.environ["GITHUB_REPOSITORY"]
    with TemporaryDirectory() as directory:
        apk, checksum = (Path(directory) / name for name in asset_names(version, code))
        # Exit 3 is the explicit pending-review signal. Leave the existing
        # release alone and let the next workflow run check again.
        result = subprocess.run(["ruby", "scripts/play_signed_apk.rb", code, str(apk)],
                                check=False, capture_output=True, text=True)
        if result.returncode == 3:
            print(f"Play production does not offer build {code} yet; no APK published")
            return
        if result.returncode:
            raise ReleaseError(result.stderr.strip() or "Play APK download failed")
        cert = result.stdout.strip()
        if not re.fullmatch(r"[0-9a-f]{64}", cert):
            raise ReleaseError("Invalid Play signing certificate fingerprint")
        verify(apk, cert, version, code, Path(build_tools))
        checksum.write_text(f"{digest(apk)}  {apk.name}\n")
        attach([apk, checksum], release, tag, repo, sha)


def main():
    action, *args = sys.argv[1:]
    {"select": select, "publish": publish}[action](*args)


if __name__ == "__main__":
    try:
        main()
    except (ReleaseError, subprocess.CalledProcessError, OSError, KeyError) as error:
        sys.exit(f"error: {error}")
