from collections import Counter
from contextlib import redirect_stdout
from datetime import datetime, timezone
import hashlib
from http.client import RemoteDisconnected
import io
import json
from pathlib import Path
import subprocess
import sys
from textwrap import dedent
from threading import Barrier, Lock
import unittest
from unittest.mock import MagicMock, Mock, call, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import preview_cleanup as cleanup


IMAGE = "application/vnd.oci.image.manifest.v1+json"
INDEX = "application/vnd.oci.image.index.v1+json"
STAMP = "2026-12-10T00:00:00Z"


def manifest(media_type, **fields):
    body = json.dumps({"schemaVersion": 2, "mediaType": media_type, **fields}).encode()
    digest = "sha256:" + hashlib.sha256(body).hexdigest()
    return digest, body, {"Docker-Content-Digest": digest, "Content-Type": media_type}


PREVIEW = manifest(IMAGE, config={}, layers=[])
OTHER = manifest(IMAGE, config={}, layers=[], annotations={"example": "other"})
NESTED = manifest(INDEX, manifests=[{"digest": PREVIEW[0], "mediaType": IMAGE}])
RELEASE = manifest(INDEX, manifests=[{"digest": NESTED[0], "mediaType": INDEX}])


def version(version_id, digest, *tags):
    return {"id": version_id, "name": digest, "updated_at": STAMP,
            "metadata": {"container": {"tags": list(tags)}}}


def pull(number, state="closed"):
    return {"number": number, "state": state, "closed_at": STAMP if state == "closed" else None,
            "updated_at": STAMP}


class Fixture:
    """Only this in-memory transport can record DELETE calls in the tests."""

    def __init__(self):
        self.versions = [version(52, PREVIEW[0], "pr-792")]
        self.tags = ["pr-792"]
        self.manifests = {"pr-792": PREVIEW, PREVIEW[0]: PREVIEW}
        self.pulls = [pull(792), pull(792)]
        self.other_pulls = {}
        self.deletes = []
        self.inventory_reads = 0
        self.change = lambda: None

    def github(self, path, *, method="GET"):
        if path.startswith(cleanup.PACKAGE_VERSIONS + "?per_page=100&page="):
            start = (int(path.rsplit("=", 1)[1]) - 1) * 100
            if start == 0:
                self.inventory_reads += 1
                if self.inventory_reads == 2:
                    self.change()
            return self.versions[start:start + 100]
        if path == "/repos/windoze95/cantinarr/pulls/792":
            return self.pulls.pop(0)
        if path.startswith("/repos/windoze95/cantinarr/pulls/"):
            return self.other_pulls[int(path.rsplit("/", 1)[1])]
        for row in self.versions:
            if path == f"{cleanup.PACKAGE_VERSIONS}/{row['id']}":
                if method == "GET":
                    return row
                if method == "DELETE":
                    self.deletes.append(path)
                    self.versions.remove(row)
                    self.tags.remove(row["metadata"]["container"]["tags"][0])
                    return None
        raise AssertionError((path, method))

    def registry(self, path):
        if path.startswith("/v2/windoze95/cantinarr/tags/list?n=100"):
            last = path.partition("&last=")[2]
            start = self.tags.index(last) + 1 if last else 0
            return json.dumps({"name": "windoze95/cantinarr", "tags": self.tags[start:start + 100]}).encode(), {}
        key = path.removeprefix("/v2/windoze95/cantinarr/manifests/")
        if key not in self.manifests:
            raise cleanup.CleanupError("missing manifest fixture")
        _, body, headers = self.manifests[key]
        return body, headers

    def add(self, version_id, tag, image):
        self.versions.append(version(version_id, image[0], tag))
        self.tags.append(tag)
        self.manifests[tag] = self.manifests[image[0]] = image

    def run(self, *, dry_run=False):
        output = io.StringIO()
        with redirect_stdout(output):
            cleanup.sweep(self.github, self.registry, dry_run=dry_run)
        return output.getvalue()


@patch.dict("os.environ", GITHUB_EVENT_NAME="schedule")
class ScheduledClosureTests(unittest.TestCase):
    # STAMP is exactly 30 days before this instant.
    now = datetime(2027, 1, 9, tzinfo=timezone.utc).timestamp()

    def test_scheduled_dry_run_keeps_window_and_revalidates_without_deleting(self):
        fixture = Fixture()
        fixture.add(53, "pr-800", OTHER)
        fixture.other_pulls[800] = dict(pull(800), closed_at="2026-12-09T23:59:59Z")
        dry_run = cleanup.workflow_mode(cleanup.REPO, "refs/heads/main", "main", "schedule", "true")
        with patch("time.time", return_value=self.now):
            output = fixture.run(dry_run=dry_run)
        self.assertIn("Would delete pr-792", output)
        self.assertNotIn("Would delete pr-800", output)
        self.assertEqual(fixture.inventory_reads, 2)
        self.assertFalse(fixture.pulls)
        self.assertFalse(fixture.deletes)

    def test_schedule_only_removes_recent_closures(self):
        fixture = Fixture()
        fixture.add(53, "pr-800", OTHER)
        fixture.other_pulls[800] = dict(pull(800), closed_at="2026-12-09T23:59:59Z")
        with patch("time.time", return_value=self.now):
            fixture.run()
        self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/52"])

    def test_historical_future_and_invalid_closures_skip_manifest_scan(self):
        for stamp in ("2026-12-09T23:59:59Z", "2027-01-09T00:00:01Z", "2026-12-32T00:00:00Z"):
            with self.subTest(stamp=stamp), patch("time.time", return_value=self.now):
                fixture = Fixture()
                fixture.pulls = [dict(pull(792), closed_at=stamp)] * 2
                fixture.registry = Mock(wraps=fixture.registry)
                fixture.run()
                self.assertFalse(fixture.deletes)
                self.assertFalse(any("/manifests/" in c.args[0] for c in fixture.registry.call_args_list))

    def test_closure_can_age_out_before_delete(self):
        fixture = Fixture()
        with patch("time.time", side_effect=[self.now, self.now + 1]):
            fixture.run()
        self.assertFalse(fixture.deletes)

    @patch.dict("os.environ", GITHUB_EVENT_NAME="workflow_dispatch")
    def test_manual_dry_run_and_apply_still_include_historical_closures(self):
        with patch("time.time", return_value=self.now + 1):
            self.assertIn("Would delete pr-792", Fixture().run(dry_run=True))
            fixture = Fixture()
            fixture.run()
            self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/52"])


@patch.dict("os.environ", GITHUB_EVENT_NAME="workflow_dispatch")
class SweepTests(unittest.TestCase):
    def test_open_or_unknown_preview_index_protects_another_preview(self):
        for parent, state in ((NESTED, pull(800, "open")), (RELEASE, None)):
            with self.subTest(state=state):
                fixture = Fixture()
                fixture.add(53, "pr-800", parent)
                fixture.manifests[NESTED[0]] = NESTED
                fixture.other_pulls[800] = state
                fixture.add(54, "pr-801", OTHER)
                fixture.other_pulls[801] = pull(801)
                fixture.run()
                self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/54"])

    def test_other_preview_mapping_must_match_on_every_pass(self):
        for changed_on in (1, 2, 3):
            with self.subTest(changed_on=changed_on):
                fixture = Fixture()
                fixture.add(53, "pr-800", OTHER)
                fixture.other_pulls[800] = pull(800, "open")
                fixture.add(54, "pr-801", manifest(IMAGE, config={"id": 801}, layers=[]))
                fixture.other_pulls[801] = pull(801)
                reads = 0

                def registry(path):
                    nonlocal reads
                    if path.endswith("/manifests/pr-800"):
                        reads += 1
                        if reads == changed_on:
                            return NESTED[1:]
                    return fixture.registry(path)

                with redirect_stdout(io.StringIO()), self.assertRaises(cleanup.CleanupError):
                    cleanup.sweep(fixture.github, registry, dry_run=False)
                expected = [cleanup.PACKAGE_VERSIONS + "/52"] if changed_on == 3 else []
                self.assertEqual(fixture.deletes, expected)

    def test_run_after_first_hundred_open_prs_reaches_candidate_101(self):
        fixture = Fixture()
        for number in range(1, 101):
            fixture.add(1000 + number, f"pr-{number}", manifest(IMAGE, config={"id": number}, layers=[]))
            fixture.other_pulls[number] = pull(number, "open")
        with patch.dict("os.environ", GITHUB_RUN_NUMBER="1"):
            fixture.run()
        self.assertFalse(fixture.deletes)
        with patch.dict("os.environ", GITHUB_RUN_NUMBER="2"):
            fixture.run()
        self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/52"])

    def test_large_inventory_parallel_checks_every_tag_but_reads_immutable_children_once(self):
        fixture = Fixture()
        for number in range(800, 832):
            fixture.add(number, f"pr-{number}", manifest(IMAGE, config={"id": number}, layers=[]))
            fixture.other_pulls[number] = pull(number)
        for number in range(832):
            children = []
            for platform in range(4):
                image = manifest(IMAGE, config={"id": [number, platform]}, layers=[])
                fixture.manifests[image[0]] = image
                children.append({"digest": image[0], "mediaType": IMAGE})
            fixture.add(1000 + number, f"sha-{number}", manifest(INDEX, manifests=children))

        reads, lock, rendezvous = Counter(), Lock(), Barrier(2, timeout=2)

        def registry(path):
            if "/manifests/" in path:
                ref = path.rsplit("/", 1)[1]
                with lock:
                    reads[ref] += 1
                    first_pair = len(reads) <= 2 and reads[ref] == 1
                if first_pair:
                    rendezvous.wait()
            return fixture.registry(path)

        with redirect_stdout(io.StringIO()):
            cleanup.sweep(fixture.github, registry, dry_run=False)
        self.assertEqual(len(fixture.deletes), 3)
        self.assertEqual([reads[tag] for tag in ("pr-792", "pr-800", "pr-801")], [2, 3, 4])
        self.assertTrue(all(reads[tag] == 4 for tag in fixture.tags))
        self.assertEqual(sum(reads.values()), 865 + 865 + 864 + 863 + 832 * 4)

    def test_closed_preview_gets_one_delete_after_revalidation(self):
        fixture = Fixture()
        fixture.run()
        self.assertEqual(fixture.inventory_reads, 2)
        self.assertEqual(fixture.pulls, [])
        self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/52"])

    def test_dry_run_performs_checks_without_delete(self):
        fixture = Fixture()
        self.assertIn("Would delete pr-792 (version 52).", fixture.run(dry_run=True))
        self.assertEqual(fixture.inventory_reads, 2)
        self.assertEqual(fixture.pulls, [])
        self.assertFalse(fixture.deletes)

    def test_sha_aliases_on_old_previews_are_preserved(self):
        for number in range(792, 796):
            with self.subTest(number=number):
                fixture = Fixture()
                tag, alias = f"pr-{number}", "sha-09f0f86d"
                fixture.versions = [version(52, PREVIEW[0], tag, alias)]
                fixture.tags = [tag, alias]
                fixture.manifests[alias] = PREVIEW
                fixture.run()
                self.assertFalse(fixture.deletes)

    def test_release_index_protects_nested_preview_digest(self):
        fixture = Fixture()
        fixture.versions.append(version(53, RELEASE[0], "1.0.0"))
        fixture.tags.append("1.0.0")
        fixture.manifests.update({"1.0.0": RELEASE, NESTED[0]: NESTED})
        self.assertIn("reachable from a protected tag", fixture.run())
        self.assertFalse(fixture.deletes)

    def test_missing_or_mislabeled_release_index_child_blocks_delete(self):
        for child_type in (IMAGE, INDEX):
            with self.subTest(child_type=child_type):
                fixture = Fixture()
                release = manifest(INDEX, manifests=[{"digest": NESTED[0], "mediaType": child_type}])
                fixture.versions.append(version(53, release[0], "1.0.0"))
                fixture.tags.append("1.0.0")
                fixture.manifests["1.0.0"] = release
                if child_type == IMAGE:
                    fixture.manifests[NESTED[0]] = NESTED
                with self.assertRaises(cleanup.CleanupError):
                    fixture.run()
                self.assertFalse(fixture.deletes)

    def test_unrelated_release_does_not_block_cleanup(self):
        fixture = Fixture()
        fixture.versions.append(version(53, OTHER[0], "latest"))
        fixture.tags.append("latest")
        fixture.manifests["latest"] = OTHER
        fixture.run()
        self.assertEqual(len(fixture.deletes), 1)

    def test_invalid_or_ambiguous_inventory_fails_closed(self):
        for versions in (
            [version(52, "not-a-digest", "pr-792")],
            [version(52, PREVIEW[0], "pr-792", "pr-792")],
            [version(52, PREVIEW[0], "pr-792"), version(52, OTHER[0])],
            [version(52, PREVIEW[0], "pr-792"), version(53, PREVIEW[0])],
            [version(52, PREVIEW[0], "pr-792"), version(53, OTHER[0], "pr-792")],
            [{"id": 52, "name": PREVIEW[0]}],
        ):
            with self.subTest(versions=versions):
                fixture = Fixture()
                fixture.versions = versions
                with self.assertRaises(cleanup.CleanupError):
                    fixture.run()
                self.assertFalse(fixture.deletes)

    def test_malformed_preview_tags_are_not_candidates(self):
        for tag in ("pr-0792", "pr-792-extra", "PR-792", "pr-0"):
            with self.subTest(tag=tag):
                fixture = Fixture()
                fixture.versions = [version(52, PREVIEW[0], tag)]
                fixture.tags = [tag]
                fixture.run()
                self.assertFalse(fixture.deletes)

    def test_registry_disagreement_or_unreadable_release_fails_closed(self):
        for tag, value in (("latest", None), ("latest", PREVIEW), ("pr-792", OTHER)):
            with self.subTest(tag=tag, value=value):
                fixture = Fixture()
                if tag == "latest":
                    fixture.tags.append(tag)
                    if value is not None:
                        fixture.versions.append(version(53, OTHER[0], tag))
                if value is not None:
                    fixture.manifests[tag] = value
                with self.assertRaises(cleanup.CleanupError):
                    fixture.run()
                self.assertFalse(fixture.deletes)

    def test_unknown_open_reopened_or_changed_pr_is_preserved(self):
        for reads in ([None], [pull(999)], [pull(792, "open")],
                      [pull(792), pull(792, "open")],
                      [pull(792), dict(pull(792), updated_at="2026-12-11T00:00:00Z")]):
            with self.subTest(reads=reads):
                fixture = Fixture()
                fixture.pulls = list(reads)
                fixture.run()
                self.assertFalse(fixture.deletes)

    def test_changed_version_or_new_release_reference_blocks_delete(self):
        for changed in ("version", "timestamp", "release"):
            with self.subTest(changed=changed):
                fixture = Fixture()

                def change():
                    if changed == "version":
                        fixture.versions[0] = version(59, PREVIEW[0], "pr-792")
                    elif changed == "timestamp":
                        fixture.versions[0]["updated_at"] = "2026-12-11T00:00:00Z"
                    else:
                        fixture.versions.append(version(53, RELEASE[0], "latest"))
                        fixture.tags.append("latest")
                        fixture.manifests.update({"latest": RELEASE, NESTED[0]: NESTED})

                fixture.change = change
                with self.assertRaises(cleanup.CleanupError):
                    fixture.run()
                self.assertFalse(fixture.deletes)

    def test_version_detail_must_still_match(self):
        fixture = Fixture()
        github = Mock(wraps=fixture.github)
        github.side_effect = lambda path, **kwargs: (
            version(52, PREVIEW[0], "pr-792", "edge")
            if path == cleanup.PACKAGE_VERSIONS + "/52" else fixture.github(path, **kwargs)
        )
        with redirect_stdout(io.StringIO()), self.assertRaises(cleanup.CleanupError):
            cleanup.sweep(github, fixture.registry, dry_run=False)
        self.assertFalse(fixture.deletes)

    def test_registry_release_tag_is_resolved_again_before_delete(self):
        fixture = Fixture()
        fixture.versions.append(version(53, OTHER[0], "latest"))
        fixture.tags.append("latest")
        fixture.manifests["latest"] = OTHER
        path = f"{cleanup.REGISTRY}/manifests/latest"
        release_reads = iter([OTHER, RELEASE])

        def registry(request_path):
            if request_path == path:
                _, body, headers = next(release_reads)
                return body, headers
            return fixture.registry(request_path)

        with redirect_stdout(io.StringIO()), self.assertRaises(cleanup.CleanupError):
            cleanup.sweep(fixture.github, registry, dry_run=False)
        self.assertFalse(fixture.deletes)

    def test_inventory_error_or_page_bound_blocks_delete(self):
        fixture = Fixture()
        with patch.object(cleanup, "MAX_PAGES", 1), self.assertRaises(cleanup.CleanupError):
            fixture.run()
        with patch.object(cleanup, "MAX_MANIFESTS", 1), self.assertRaises(cleanup.CleanupError):
            fixture.run()
        with self.assertRaises(cleanup.CleanupError):
            cleanup.sweep(fixture.github, Mock(side_effect=cleanup.CleanupError("timeout")), dry_run=False)
        self.assertFalse(fixture.deletes)


@patch.dict("os.environ", GITHUB_EVENT_NAME="workflow_dispatch")
class MetadataTests(unittest.TestCase):
    def test_stale_get_reconnects_once_but_delete_is_never_retried(self):
        api = Mock(host="api.github.com")
        response = MagicMock(status=200, headers={})
        response.__enter__.return_value = response
        response.read.return_value = b"[]"
        api.getresponse.side_effect = [RemoteDisconnected(), response]
        self.assertEqual(cleanup.request(api, "/fixture", "fixture", "application/json"), (b"[]", {}))
        api.close.assert_called_once()
        self.assertEqual(api.request.call_count, 2)
        for method, attempts in (("GET", 2), ("DELETE", 1)):
            api.reset_mock()
            api.getresponse.side_effect = RemoteDisconnected()
            with self.assertRaises(cleanup.CleanupError):
                cleanup.request(api, "/fixture", "fixture", "application/json", method=method)
            self.assertEqual(api.request.call_count, attempts)

    def test_package_inventory_reads_all_pages_including_short_pages(self):
        github = Mock(side_effect=[[version(52, PREVIEW[0])], [version(53, OTHER[0])], []])
        self.assertEqual(set(cleanup.package_versions(github)), {52, 53})
        self.assertEqual(github.call_args_list, [
            call(f"{cleanup.PACKAGE_VERSIONS}?per_page=100&page={page}") for page in (1, 2, 3)
        ])
        github.side_effect = [[version(52, PREVIEW[0])], [version(52, PREVIEW[0])], []]
        with self.assertRaises(cleanup.CleanupError):
            cleanup.package_versions(github)

    def test_registry_pagination_uses_fixed_endpoint_and_validated_cursor(self):
        def page(tags, headers):
            return json.dumps({"name": cleanup.REPO, "tags": tags}).encode(), headers

        first = page(["latest"], {"Link": '<https://elsewhere.invalid/tags/list>; rel="next"'})
        registry = Mock(side_effect=[first, page(["pr-792"], {})])
        self.assertEqual(cleanup.registry_tags(registry), {"latest", "pr-792"})
        self.assertEqual(registry.call_args_list, [
            call(f"{cleanup.REGISTRY}/tags/list?n=100"),
            call(f"{cleanup.REGISTRY}/tags/list?n=100&last=latest"),
        ])
        registry.side_effect = [first, page(["latest"], {})]
        with self.assertRaises(cleanup.CleanupError):
            cleanup.registry_tags(registry)

    def test_github_and_registry_auth_have_separate_scopes(self):
        api, ghcr = Mock(host="api.github.com"), Mock(host="ghcr.io")
        fixture = Fixture()

        def response(status, body, headers=None):
            response = Mock(status=status, headers=headers or {})
            response.read.return_value = body
            return response

        def connection_reply(connection, handle):
            method, path = connection.request.call_args.args
            reply = handle(method, path, connection.request.call_args.kwargs["headers"])
            context = Mock()
            context.__enter__ = Mock(return_value=reply)
            context.__exit__ = Mock(return_value=False)
            return context

        def github_reply(method, path, headers):
            self.assertEqual(headers["Authorization"], "Bearer fixture-github-token")
            body = fixture.github(path, method=method)
            return response(204 if method == "DELETE" else 200, json.dumps(body).encode())

        def registry_reply(method, path, headers):
            self.assertEqual(method, "GET")
            if path.startswith("/token?"):
                self.assertEqual(path, "/token?service=ghcr.io&scope=repository%3Awindoze95%2Fcantinarr%3Apull")
                self.assertEqual(headers["Authorization"], "Basic YWN0b3I6Zml4dHVyZS1naXRodWItdG9rZW4=")
                return response(200, b'{"token":"fixture-registry-token"}')
            self.assertEqual(headers["Authorization"], "Bearer fixture-registry-token")
            if "/manifests/" in path:
                self.assertIn(INDEX, headers["Accept"])
            body, metadata = fixture.registry(path)
            return response(200, body, metadata)

        api.getresponse.side_effect = lambda: connection_reply(api, github_reply)
        ghcr.getresponse.side_effect = lambda: connection_reply(ghcr, registry_reply)
        with patch.object(cleanup, "HTTPSConnection"), redirect_stdout(io.StringIO()):
            cleanup.run_authenticated(api, ghcr, "actor", "fixture-github-token", dry_run=False)
        self.assertEqual(fixture.deletes, [cleanup.PACKAGE_VERSIONS + "/52"])

    def test_html_or_redirect_from_registry_stops_without_api_calls(self):
        for status in (200, 302, 401):
            with self.subTest(status=status):
                api, ghcr = Mock(host="api.github.com"), Mock(host="ghcr.io")
                response = Mock(status=status, headers={"Location": "https://elsewhere.invalid"})
                response.read.return_value = b"<html>Login</html>"
                context = Mock()
                context.__enter__ = Mock(return_value=response)
                context.__exit__ = Mock(return_value=False)
                ghcr.getresponse.return_value = context
                with self.assertRaises(cleanup.CleanupError):
                    cleanup.run_authenticated(api, ghcr, "actor", "fixture-github-token", dry_run=False)
                ghcr.request.assert_called_once()
                api.request.assert_not_called()


class WorkflowTests(unittest.TestCase):
    def setUp(self):
        workflow = (Path(__file__).resolve().parents[2] / ".github/workflows/docker-cleanup.yml").read_text()
        self.header, jobs = workflow.split("\njobs:\n")
        verify, jobs = jobs.split("\n  dry-run:\n")
        self.verify = verify.removeprefix("  verify-ref:\n")
        self.reader, self.writer = jobs.split("\n  cleanup:\n")

    def test_cleanup_workflow_uses_schedule_and_dispatch(self):
        self.assertNotRegex(self.header, r"(?m)^[ \t]*pull_request_target[ \t]*:")
        self.assertRegex(self.header, r"(?m)^  schedule:")
        self.assertRegex(self.header, r"(?m)^  workflow_dispatch:")
        self.assertIn("      dry_run:", self.header)
        self.assertIn("        default: true", self.header)

    def test_routing_output_selects_only_the_corresponding_package_permission(self):
        self.assertIn("\npermissions: {}\n", self.header)
        self.assertNotIn("permissions:", self.verify)
        self.assertNotIn("uses:", self.verify)
        self.assertIn("mode: ${{ steps.route.outputs.mode }}", self.verify)
        self.assertIn("id: route", self.verify)
        self.assertIn("SCHEDULE_DELETE: ${{ vars.CANTINARR_PREVIEW_CLEANUP_DELETE }}", self.verify)
        self.assertIn("MANUAL_DRY_RUN: ${{ github.event.inputs.dry_run }}", self.verify)
        for job, mode, permission, flag in ((self.reader, "dry-run", "read", "true"),
                                            (self.writer, "apply", "write", "false")):
            self.assertIn("    needs: verify-ref\n", job)
            self.assertIn(f"    if: needs.verify-ref.outputs.mode == '{mode}'\n", job)
            self.assertEqual(job.split("    permissions:\n")[1].split("    steps:")[0].splitlines(),
                             ["      contents: read", f"      packages: {permission}", "      pull-requests: read"])
            self.assertIn("run: python3 scripts/preview_cleanup.py", job)
            self.assertIn(f"DRY_RUN: '{flag}'", job)

    def test_actual_verify_step_routes_schedule_and_manual_independently(self):
        script = dedent(self.verify.split("        run: |\n")[1])
        self.assertNotIn("${{", script)
        env = {"GITHUB_REPOSITORY": cleanup.REPO, "DEFAULT_BRANCH": "main",
               "GITHUB_REF": "refs/heads/main", "GITHUB_OUTPUT": "/dev/stdout"}
        for value in (None, "", "false", "TRUE", "True", "1", " true", "true ", "true\nmode=apply", "true"):
            for event, manual, expected in (
                ("schedule", "", "apply" if value == "true" else "dry-run"),
                ("workflow_dispatch", "", "dry-run"),
                ("workflow_dispatch", "true", "dry-run"),
                ("workflow_dispatch", "false", "apply"),
            ):
                with self.subTest(value=value, event=event, manual=manual):
                    inputs = dict(env, GITHUB_EVENT_NAME=event, MANUAL_DRY_RUN=manual)
                    if value is not None:
                        inputs["SCHEDULE_DELETE"] = value
                    result = subprocess.run(["bash", "-e", "-c", script], env=inputs,
                                            capture_output=True, text=True, check=True)
                    self.assertEqual(result.stdout, f"mode={expected}\n")

    def test_only_fixed_repo_default_branch_and_supported_events(self):
        self.assertTrue(cleanup.workflow_mode("windoze95/cantinarr", "refs/heads/main", "main",
                                              "workflow_dispatch", ""))
        self.assertTrue(cleanup.workflow_mode("windoze95/cantinarr", "refs/heads/main", "main",
                                              "workflow_dispatch", "true"))
        self.assertFalse(cleanup.workflow_mode("windoze95/cantinarr", "refs/heads/main", "main",
                                               "workflow_dispatch", "false"))
        self.assertTrue(cleanup.workflow_mode(cleanup.REPO, "refs/heads/main", "main", "schedule", ""))
        self.assertFalse(cleanup.workflow_mode(cleanup.REPO, "refs/heads/main", "main", "schedule", "false"))
        for repo, ref, event, dry_run in (
            ("fork/cantinarr", "refs/heads/main", "schedule", ""),
            ("windoze95/cantinarr", "refs/heads/other", "workflow_dispatch", ""),
            ("windoze95/cantinarr", "refs/tags/main", "workflow_dispatch", ""),
            ("windoze95/cantinarr", "refs/heads/main", "pull_request_target", ""),
            ("windoze95/cantinarr", "refs/heads/main", "workflow_dispatch", "yes"),
        ):
            with self.subTest(repo=repo, ref=ref, event=event, dry_run=dry_run):
                with self.assertRaises(cleanup.CleanupError):
                    cleanup.workflow_mode(repo, ref, "main", event, dry_run)
