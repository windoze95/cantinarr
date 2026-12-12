"""Reap closed-PR previews using package, pull request and registry metadata."""

import base64
from contextlib import closing
from dataclasses import dataclass
import hashlib
from http.client import HTTPException, HTTPSConnection
import json
import os
import re
import sys
from urllib.parse import urlencode


REPO = "windoze95/cantinarr"
PACKAGE_VERSIONS = "/users/windoze95/packages/container/cantinarr/versions"
REGISTRY = f"/v2/{REPO}"
PAGE_SIZE = 100
MAX_PAGES = 200
MAX_PR_CHECKS = 100
MAX_DELETES = 3
MAX_MANIFESTS = 8000
MAX_INDEX_DEPTH = 16
MAX_BODY = 8 * 1024 * 1024
TAG = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}")
PREVIEW = re.compile(r"pr-([1-9][0-9]{0,18})")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
TIMESTAMP = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z")
BEARER_TOKEN = re.compile(r"[A-Za-z0-9._~+/-]+=*")
INDEX_TYPES = ("application/vnd.oci.image.index.v1+json",
               "application/vnd.docker.distribution.manifest.list.v2+json")
IMAGE_TYPES = ("application/vnd.oci.image.manifest.v1+json",
               "application/vnd.docker.distribution.manifest.v2+json")
MANIFEST_TYPES = INDEX_TYPES + IMAGE_TYPES


class CleanupError(Exception):
    pass


def matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def json_object(body):
    def unique_keys(pairs):
        result = dict(pairs)
        if len(result) != len(pairs):
            raise CleanupError("Duplicate JSON field in metadata")
        return result

    try:
        return json.loads(body, object_pairs_hook=unique_keys)
    except (ValueError, RecursionError) as exc:
        raise CleanupError("Invalid JSON metadata") from exc


@dataclass(frozen=True)
class Version:
    id: int
    digest: str
    tags: frozenset
    updated_at: str


def read_version(row):
    try:
        version_id = row["id"]
        digest = row["name"]
        tags = row["metadata"]["container"]["tags"]
        updated_at = row["updated_at"]
    except (KeyError, TypeError) as exc:
        raise CleanupError("Missing package version metadata") from exc
    if (type(version_id) is not int or version_id <= 0 or not matches(DIGEST, digest)
            or not matches(TIMESTAMP, updated_at) or not isinstance(tags, list)
            or not all(matches(TAG, tag) for tag in tags) or len(set(tags)) != len(tags)):
        raise CleanupError("Malformed package version metadata")
    return Version(version_id, digest, frozenset(tags), updated_at)


def package_versions(github):
    versions, digests, tags = {}, set(), set()
    for page in range(1, MAX_PAGES + 1):
        rows = github(f"{PACKAGE_VERSIONS}?per_page={PAGE_SIZE}&page={page}")
        if not isinstance(rows, list) or len(rows) > PAGE_SIZE:
            raise CleanupError("Malformed package version page")
        if not rows:
            return versions
        for row in rows:
            version = read_version(row)
            if version.id in versions or version.digest in digests or tags & version.tags:
                raise CleanupError("Duplicate package version ID, digest or tag")
            versions[version.id] = version
            digests.add(version.digest)
            tags.update(version.tags)
    raise CleanupError("Package version pagination limit reached")


def registry_tags(registry):
    tags = set()
    query = {"n": PAGE_SIZE}
    for _ in range(MAX_PAGES):
        body, headers = registry(f"{REGISTRY}/tags/list?{urlencode(query)}")
        result = json_object(body)
        if not isinstance(result, dict) or result.get("name") != REPO:
            raise CleanupError("Unexpected registry tag inventory")
        page = result.get("tags")
        if (not isinstance(page, list) or len(page) > PAGE_SIZE
                or not all(matches(TAG, tag) for tag in page)
                or len(set(page)) != len(page) or tags.intersection(page)):
            raise CleanupError("Malformed or duplicate registry tags")
        tags.update(page)
        # Construct the OCI cursor ourselves; never follow a server-supplied URL.
        if not headers.get("Link") and len(page) < PAGE_SIZE:
            return tags
        if not page:
            raise CleanupError("Missing registry pagination cursor")
        query["last"] = page[-1]
    raise CleanupError("Registry tag pagination limit reached")


class RegistryManifests:
    def __init__(self, registry):
        self.registry = registry
        self.by_digest = {}
        self.reads = 0

    def read(self, ref, digest):
        if ref == digest and digest in self.by_digest:
            return self.by_digest[digest]
        self.reads += 1
        if self.reads > MAX_MANIFESTS:
            raise CleanupError("Registry manifest read limit reached")
        body, headers = self.registry(f"{REGISTRY}/manifests/{ref}")
        media_type = headers.get("Content-Type", "").split(";", 1)[0].strip()
        if (headers.get("Docker-Content-Digest") != digest or media_type not in MANIFEST_TYPES
                or "sha256:" + hashlib.sha256(body).hexdigest() != digest):
            raise CleanupError("Registry manifest digest or media type does not match")
        data = json_object(body)
        if (not isinstance(data, dict) or type(data.get("schemaVersion")) is not int
                or data["schemaVersion"] != 2 or data.get("mediaType", media_type) != media_type):
            raise CleanupError("Invalid registry manifest")
        children = []
        if media_type in INDEX_TYPES:
            manifests = data.get("manifests")
            if not isinstance(manifests, list) or not manifests:
                raise CleanupError("Invalid registry index")
            for child in manifests:
                if (not isinstance(child, dict) or not matches(DIGEST, child.get("digest"))
                        or child.get("mediaType") not in MANIFEST_TYPES):
                    raise CleanupError("Unsupported registry index descriptor")
                children.append((child["digest"], child["mediaType"]))
        elif ("manifests" in data or not isinstance(data.get("layers"), list)
              or not isinstance(data.get("config"), dict)):
            raise CleanupError("Invalid registry image manifest")
        result = media_type, children
        self.by_digest[digest] = result
        return result

    def protected(self, tags):
        visited = {}

        def visit(ref, digest, depth):
            if depth > MAX_INDEX_DEPTH:
                raise CleanupError("Registry index depth limit reached")
            if ref == digest and digest in visited:
                return visited[digest]
            media_type, children = self.read(ref, digest)
            if digest not in visited:
                for child, child_type in children:
                    if visit(child, child, depth + 1) != child_type:
                        raise CleanupError("Registry index descriptor media type does not match")
                visited[digest] = media_type
            return media_type

        # All non-preview tags are protected, including old SHA tags and any
        # future release tag formats. Untagged children are followed by digest.
        for tag, digest in sorted(tags.items()):
            if not PREVIEW.fullmatch(tag):
                visit(tag, digest, 0)
        return visited.keys()


def closed_pull(github, number):
    pull = github(f"/repos/{REPO}/pulls/{number}")
    if (not isinstance(pull, dict) or type(pull.get("number")) is not int
            or pull["number"] != number or pull.get("state") != "closed"
            or not matches(TIMESTAMP, pull.get("closed_at"))
            or not matches(TIMESTAMP, pull.get("updated_at"))):
        return None
    return pull["closed_at"], pull["updated_at"]


def sweep(github, registry, *, dry_run):
    def snapshot():
        versions = package_versions(github)
        tags = {tag: version.digest for version in versions.values() for tag in version.tags}
        if registry_tags(registry) != tags.keys():
            raise CleanupError("Package and registry tag inventories disagree")
        return versions, tags

    versions, tags = snapshot()
    manifests = RegistryManifests(registry)
    candidates = []
    for version in versions.values():
        if len(version.tags) == 1:
            tag = next(iter(version.tags))
            match = PREVIEW.fullmatch(tag)
            if match:
                candidates.append((int(match[1]), tag, version))

    print(f"Scanned {len(versions)} versions; {len(candidates)} have exactly one preview tag.")
    if not candidates:
        return
    protected = None
    processed = 0
    for number, tag, version in sorted(candidates)[:MAX_PR_CHECKS]:
        pull = closed_pull(github, number)
        if pull is None:
            print(f"Preserving {tag}: PR is not confirmed closed.")
            continue
        if protected is None:
            protected = manifests.protected(tags)
        if version.digest in protected:
            print(f"Preserving {tag}: reachable from a protected tag.")
            continue
        manifests.read(tag, version.digest)

        # Re-scan, including release tag targets, before each version DELETE.
        if version.digest in manifests.protected(tags) or snapshot() != (versions, tags):
            raise CleanupError("Package metadata or release references changed during cleanup")
        manifests.read(tag, version.digest)
        path = f"{PACKAGE_VERSIONS}/{version.id}"
        if read_version(github(path)) != version:
            raise CleanupError("Package version changed during cleanup")
        if closed_pull(github, number) != pull:
            print(f"Preserving {tag}: PR changed during cleanup.")
            continue

        if dry_run:
            print(f"Would delete {tag} (version {version.id}).")
        else:
            github(path, method="DELETE")
            print(f"Deleted {tag} (version {version.id}).")
            del versions[version.id]
            del tags[tag]
        processed += 1
        if processed == MAX_DELETES:
            break


def workflow_mode(repo, ref, default_branch, event, dry_run):
    if repo != REPO or not default_branch or ref != f"refs/heads/{default_branch}":
        raise CleanupError("Cleanup requires the default branch of windoze95/cantinarr")
    if event == "schedule" and not dry_run:
        return False
    if event == "workflow_dispatch" and dry_run in ("", "true", "false"):
        return dry_run != "false"
    raise CleanupError("Unsupported cleanup event or dry-run input")


def request(connection, path, authorization, accept, *, method="GET", allow_missing=False):
    headers = {"Authorization": authorization, "Accept": accept, "User-Agent": "cantinarr-preview-cleanup"}
    if connection.host == "api.github.com":
        headers["X-GitHub-Api-Version"] = "2022-11-28"
    try:
        connection.request(method, path, headers=headers)
        with connection.getresponse() as response:
            body = response.read(MAX_BODY + 1)
            if len(body) > MAX_BODY:
                raise CleanupError("Metadata response size limit reached")
            if allow_missing and response.status == 404:
                return None, None
            if response.status == (204 if method == "DELETE" else 200):
                return body, response.headers
            raise CleanupError(f"{method} {connection.host}{path} returned HTTP {response.status}")
    except (HTTPException, OSError) as exc:
        raise CleanupError(f"Metadata request failed: {method} {connection.host}{path}") from exc


def run_authenticated(api, ghcr, actor, github_token, *, dry_run):
    basic = base64.b64encode(f"{actor}:{github_token}".encode()).decode()
    query = urlencode({"service": "ghcr.io", "scope": f"repository:{REPO}:pull"})
    token_body, _ = request(ghcr, f"/token?{query}", f"Basic {basic}", "application/json")
    token_data = json_object(token_body)
    token = token_data.get("token") if isinstance(token_data, dict) else None
    if not matches(BEARER_TOKEN, token):
        raise CleanupError("Registry did not return a usable pull token")

    def github(path, *, method="GET"):
        body, _ = request(api, path, f"Bearer {github_token}", "application/vnd.github+json",
                          method=method, allow_missing=path.startswith(f"/repos/{REPO}/pulls/"))
        return None if body is None or method == "DELETE" else json_object(body)

    def registry(path):
        accept = ", ".join(MANIFEST_TYPES) if "/manifests/" in path else "application/json"
        return request(ghcr, path, f"Bearer {token}", accept)

    sweep(github, registry, dry_run=dry_run)


def main():
    try:
        dry_run = workflow_mode(*(os.environ.get(name, "") for name in (
            "GITHUB_REPOSITORY", "GITHUB_REF", "DEFAULT_BRANCH", "GITHUB_EVENT_NAME", "DRY_RUN",
        )))
        with (closing(HTTPSConnection("api.github.com", timeout=15)) as api,
              closing(HTTPSConnection("ghcr.io", timeout=15)) as ghcr):
            run_authenticated(api, ghcr, os.environ["GITHUB_ACTOR"], os.environ["GH_TOKEN"], dry_run=dry_run)
    except (CleanupError, KeyError) as exc:
        print(f"Preview cleanup stopped: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
