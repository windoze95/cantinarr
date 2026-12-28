import hashlib
import json
import os
from pathlib import Path
import sys
import subprocess
import tempfile
import textwrap
import unittest
from unittest.mock import patch
import zipfile

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import release_control as rc

SHA = "a" * 40
MERGE = "b" * 40
DIGEST = "sha256:" + "c" * 64
REPO = "owner/repo"


class PreviewTests(unittest.TestCase):
    def setUp(self):
        env = patch.dict(os.environ, {"GITHUB_REPOSITORY": REPO})
        env.start()
        self.addCleanup(env.stop)
        self.run_data = {
            "id": 25, "run_attempt": 2, "run_number": 7, "workflow_id": 9,
            "event": "pull_request", "status": "completed", "conclusion": "success",
            "path": ".github/workflows/docker.yml", "head_sha": SHA, "head_branch": "patch/test",
            "created_at": "2026-12-23T10:00:00Z",
            "run_started_at": "2026-12-23T10:05:00Z", "updated_at": "2026-12-23T10:09:00Z",
            "repository": {"full_name": REPO},
            "head_repository": {"id": 51, "owner": {"login": "fork"}},
        }
        self.pr = {
            "number": 821, "state": "open", "merge_commit_sha": MERGE,
            "created_at": "2026-12-23T09:00:00Z",
            "head": {"ref": "patch/test", "sha": SHA, "repo": {"id": 51}},
            "base": {"ref": "main", "repo": {"full_name": REPO}},
        }
        self.artifact = {"id": 71, "name": "pr-preview-image-2", "expired": False, "digest": DIGEST,
                         "created_at": "2026-12-23T10:08:00Z"}

    def select(self, *, prs=None, artifacts=None, runs=None):
        with patch.object(rc, "api", side_effect=[{"id": 9}, self.run_data, self.run_data]), patch.object(
            rc, "pages", side_effect=[
                [prs if prs is not None else [self.pr]],
                [{"workflow_runs": runs if runs is not None else [self.run_data]}],
                [{"artifacts": artifacts if artifacts is not None else [self.artifact]}],
            ]
        ):
            return rc.select_pr_preview(25, 2)

    def test_same_repo_and_fork_get_exact_current_attempt_artifact(self):
        for owner in ["owner", "fork"]:
            with self.subTest(owner=owner):
                self.run_data["head_repository"]["owner"]["login"] = owner
                self.assertEqual(self.select(), {"number": 821, "revision": MERGE,
                                                "artifact_id": 71, "artifact_digest": DIGEST})

    def test_wrong_or_superseded_run_cannot_publish(self):
        for field, value in {"event": "push", "path": ".github/workflows/other.yml",
                             "run_attempt": 3, "conclusion": "failure", "workflow_id": 10}.items():
            with self.subTest(field=field), patch.dict(self.run_data, {field: value}):
                with self.assertRaises(rc.ReleaseError):
                    self.select()
        with self.assertRaises(rc.ReleaseError):
            self.select(runs=[self.run_data, {**self.run_data, "run_number": 8}])

    def test_missing_ambiguous_or_stale_pr_and_artifact_fail_closed(self):
        for prs in [[], [self.pr, {**self.pr, "number": 822}],
                    [{**self.pr, "head": {**self.pr["head"], "sha": MERGE}}],
                    [{**self.pr, "merge_commit_sha": None}],
                    [{**self.pr, "created_at": "2026-12-23T11:00:00Z"}]]:
            with self.subTest(prs=prs), self.assertRaises(rc.ReleaseError):
                self.select(prs=prs)
        for artifacts in [[], [self.artifact, {**self.artifact, "id": 72}],
                          [{**self.artifact, "name": "pr-preview-image-1"}],
                          [{**self.artifact, "expired": True}], [{**self.artifact, "digest": ""}]]:
            with self.subTest(artifacts=artifacts), self.assertRaises(rc.ReleaseError):
                self.select(artifacts=artifacts)

    def test_archive_checksum_and_exact_payload(self):
        with tempfile.TemporaryDirectory() as temp:
            archive, payload = Path(temp) / "artifact.zip", Path(temp) / "image.zst"
            for names in [["pr-preview-image.tar.zst"], ["../pr-preview-image.tar.zst"],
                          ["pr-preview-image.tar.zst", "extra"]]:
                with zipfile.ZipFile(archive, "w") as zipped:
                    for name in names:
                        zipped.writestr(name, b"fixture")
                digest = "sha256:" + hashlib.sha256(archive.read_bytes()).hexdigest()
                if len(names) == 1 and names[0] == "pr-preview-image.tar.zst":
                    rc.extract_preview_archive(archive, digest, payload)
                    self.assertEqual(payload.read_bytes(), b"fixture")
                    with self.assertRaises(rc.ReleaseError):
                        rc.extract_preview_archive(archive, DIGEST, payload)
                else:
                    with self.assertRaises(rc.ReleaseError):
                        rc.extract_preview_archive(archive, digest, payload)

    def test_an_older_attempt_cannot_spoof_the_current_artifact_name(self):
        for timestamp in ["2026-12-23T10:04:00Z", "2026-12-23T10:10:00Z"]:
            with self.subTest(timestamp=timestamp), self.assertRaises(rc.ReleaseError):
                self.select(artifacts=[{**self.artifact, "created_at": timestamp}])


class BinaryEvidenceTests(unittest.TestCase):
    def setUp(self):
        env = patch.dict(os.environ, {"GITHUB_REPOSITORY": REPO})
        env.start()
        self.addCleanup(env.stop)
        self.stable = {"schema": 1, "platform": "server", "channel": "candidate", "version": "1.2.3",
                       "ref": "refs/heads/release/1.2.3", "sha": SHA, "repository": REPO, "digest": DIGEST}
        self.archived = {"release.json": self.stable, "release-candidate.json": {
            "schema": 1, "sha": SHA, "ref": self.stable["ref"],
            "components": {"server": dict(self.stable)}, "verification": "tested on device",
        }}
        self.pre = {**self.stable, "version": "1.2.3-rc.1", "channel": "prerelease",
                    "ref": "refs/tags/v1.2.3-rc.1"}

    def test_same_sha_prerelease_retry_cannot_replace_the_recoverable_image(self):
        # Replay the publish job up to its first registry write. The same source
        # can produce a different index on a rebuild (e.g. new attestations).
        workflow = (ROOT / ".github/workflows/docker.yml").read_text()
        publish = workflow.split("\n  publish:\n")[1].split("\n  promote:\n")[0]
        before, push = publish.split("      - name: Build and push\n")
        push = push.split("\n      - ", 1)[0]
        self.assertIn("push: true", push)
        tag = "v1.2.3-rc.1"
        target = f"ghcr.io/{REPO}:{tag[1:]}"
        registry = {target: DIGEST}
        evidence = {"prerelease-release.json": self.pre}
        with tempfile.TemporaryDirectory() as temp, patch.object(rc, "inspect_image", side_effect=registry.get), \
                patch.object(rc, "read_binary_evidence", return_value=evidence) as read:
            output = Path(temp) / "output"
            if "if:" not in push:
                write = True
            else:
                self.assertIn("if: startsWith(github.ref, 'refs/heads/') || steps.prerelease.outputs.publish == 'true'", push)
                self.assertIn("id: prerelease", before)
                self.assertIn("run: python3 scripts/release_control.py check-prerelease", before)
                with patch.dict(os.environ, {"GITHUB_REF_NAME": tag, "GITHUB_SHA": SHA, "GITHUB_OUTPUT": str(output)}), \
                        patch.object(sys, "argv", ["release_control.py", "check-prerelease"]):
                    rc.main()
                write = output.read_text().strip() == "publish=true"
            if write:
                registry[target] = "sha256:" + "d" * 64
            self.assertEqual(registry[target], DIGEST)
            read.assert_called_once_with(tag, SHA, minutes=0)
            self.assertEqual(rc.binary_image(tag, SHA, minutes=0), f"ghcr.io/{REPO}@{DIGEST}")
        self.assertIn("publish_prerelease: ${{ steps.prerelease.outputs.publish }}", publish)
        self.assertIn("needs.publish.outputs.publish_prerelease == 'true'", workflow.split("\n  release:\n")[1])

    def test_first_prerelease_requires_both_the_image_and_release_to_be_absent(self):
        tag = "v1.2.3-rc.1"
        with patch.object(rc, "inspect_image", return_value=None), patch.object(rc, "pages") as releases:
            releases.return_value = [[{"tag_name": "v1.2.2"}]]
            self.assertTrue(rc.check_prerelease(tag, SHA))
            releases.return_value = [[{"tag_name": "v1.2.2"}], [{"tag_name": tag}]]
            with self.assertRaisesRegex(rc.ReleaseError, "missing its numbered image"):
                rc.check_prerelease(tag, SHA)
            releases.side_effect = rc.ReleaseError("API unavailable")
            with self.assertRaisesRegex(rc.ReleaseError, "API unavailable"):
                rc.check_prerelease(tag, SHA)

    def test_prerelease_retry_never_infers_proof_from_the_numbered_tag(self):
        tag = "v1.2.3-rc.1"
        with patch.object(rc, "inspect_image", return_value=DIGEST), patch.object(rc, "read_binary_evidence") as read:
            for field, value in [("sha", MERGE), ("digest", "sha256:" + "d" * 64), ("ref", "refs/tags/v1.2.3")]:
                read.return_value = {"prerelease-release.json": {**self.pre, field: value}}
                with self.subTest(field=field), self.assertRaises(rc.ReleaseError):
                    rc.check_prerelease(tag, SHA)
            read.side_effect = rc.ArtifactMissing("No archived receipt")
            with self.assertRaises(rc.ArtifactMissing):
                rc.check_prerelease(tag, SHA)

    def test_a_matching_revision_cannot_substitute_another_digest(self):
        with patch.object(rc, "read_binary_evidence", return_value=self.archived), patch.object(
            rc, "inspect_image", return_value="sha256:" + "d" * 64):
            with self.assertRaisesRegex(rc.ReleaseError, "digest"):
                rc.binary_image("v1.2.3", SHA, minutes=0)

    def test_archived_stable_and_prerelease_recovery_use_only_the_numbered_tag_and_recorded_digest(self):
        for tag, evidence in [("v1.2.3", self.archived), ("v1.2.3-rc.1", {"prerelease-release.json": self.pre})]:
            with self.subTest(tag=tag), patch.object(rc, "read_binary_evidence", return_value=evidence), patch.object(
                rc, "inspect_image", return_value=DIGEST
            ) as inspect:
                self.assertEqual(rc.binary_image(tag, SHA, minutes=0), f"ghcr.io/{REPO}@{DIGEST}")
                inspect.assert_called_once_with(f"ghcr.io/{REPO}:{tag[1:]}")

    def test_receipt_must_match_the_release_commit_and_exact_selected_candidate(self):
        with patch.object(rc, "read_binary_evidence", return_value=self.archived), patch.object(
            rc, "inspect_image"
        ) as inspect:
            with self.assertRaisesRegex(rc.ReleaseError, "version and commit"):
                rc.binary_image("v1.2.3", MERGE, minutes=0)
            self.stable["digest"] = "sha256:" + "d" * 64
            with self.assertRaisesRegex(rc.ReleaseError, "combined candidate record"):
                rc.binary_image("v1.2.3", SHA, minutes=0)
            inspect.assert_not_called()

    def test_waits_for_archival_and_reads_exact_release_asset_ids(self):
        asset = {"name": "release.json", "id": 71, "state": "uploaded", "uploader": {"login": "github-actions[bot]"}}
        manifest = {**asset, "name": "release-candidate.json", "id": 72}
        release = {"id": 70, "draft": False, "prerelease": False, "tag_name": "v1.2.3"}
        with patch.object(rc, "api", return_value=release), patch.object(
            rc, "pages", side_effect=[[[asset]], [[asset], [manifest]]]
        ), patch.object(rc.time, "sleep"), patch.object(rc, "command", side_effect=[
            json.dumps(self.stable), json.dumps(self.archived["release-candidate.json"])
        ]) as command:
            self.assertEqual(rc.read_binary_evidence("v1.2.3", SHA, minutes=1), self.archived)
            self.assertEqual([call.args[-1] for call in command.call_args_list],
                             [f"repos/{REPO}/releases/assets/71", f"repos/{REPO}/releases/assets/72"])
        with patch.object(rc, "api", return_value=release), patch.object(
            rc, "pages", return_value=[[asset]]
        ), patch.object(rc, "command") as command:
            with self.assertRaises(rc.ArtifactMissing):
                rc.read_binary_evidence("v1.2.3", SHA, minutes=0)
            command.assert_not_called()
        with patch.object(rc, "api", return_value=release), patch.object(
            rc, "pages", return_value=[[{**asset, "uploader": {"login": "some-user"}}]]
        ):
            with self.assertRaisesRegex(rc.ReleaseError, "GitHub Actions"):
                rc.read_binary_evidence("v1.2.3", SHA, minutes=0)


class WorkflowTests(unittest.TestCase):
    def test_pr_image_artifact_and_registry_write_are_separate_jobs(self):
        workflow = (ROOT / ".github/workflows/docker.yml").read_text()
        build = workflow.split("\n  build:\n")[1].split("\n  publish:\n")[0]
        publish = workflow.split("\n  publish:\n")[1].split("\n  promote:\n")[0]
        self.assertNotIn("packages: write", build)
        self.assertNotIn("docker/login-action", build)
        self.assertNotIn("head.repo.full_name", build)
        self.assertIn("pr-preview-image-${{ github.run_attempt }}", build)
        self.assertIn("github.event_name != 'pull_request'", publish.split("steps:", 1)[0])
        listener = (ROOT / ".github/workflows/pr-preview-publish.yml").read_text()
        self.assertNotIn("docker run", listener)
        self.assertNotIn("head.repo.full_name", listener)
        self.assertIn("ref: ${{ github.sha }}", listener)

    def test_binary_workflow_uses_receipt_verifier_and_exact_ci(self):
        workflow = (ROOT / ".github/workflows/release-binaries.yml").read_text()
        self.assertIn("release_control.py binary-image", workflow)
        self.assertIn("uses: ./.github/workflows/require-ci-green.yml", workflow)
        self.assertNotIn('imagetools inspect "$image" >', workflow)

    def test_actual_listener_push_step_rechecks_identity_and_has_one_fixed_destination(self):
        workflow = (ROOT / ".github/workflows/pr-preview-publish.yml").read_text()
        script = textwrap.dedent(workflow.split("      - name: Recheck the PR and push its single preview tag\n")[1]
                                 .split("        run: |\n")[1])
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            selection = {"number": 821, "revision": MERGE, "artifact_id": 71, "artifact_digest": DIGEST}
            (root / "preview-selection.json").write_text(json.dumps(selection) + "\n")
            fake_commands = """
            python3() { printf '%s\\n' "$CURRENT"; }
            docker() { printf '%s\\n' "$*" >> "$RUNNER_TEMP/docker-calls"; }
            """
            env = {**os.environ, "RUNNER_TEMP": temp, "GITHUB_REPOSITORY": REPO,
                   "RUN_ID": "25", "RUN_ATTEMPT": "2", "IMAGE_ID": DIGEST}
            for current in [{**selection, "number": 822}, {**selection, "artifact_id": 72}, selection]:
                result = subprocess.run(["bash", "-c", textwrap.dedent(fake_commands) + script],
                                        env={**env, "CURRENT": json.dumps(current)}, capture_output=True, text=True)
                if current != selection:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse((root / "docker-calls").exists())
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    destination = f"ghcr.io/{REPO}:pr-821"
                    self.assertEqual((root / "docker-calls").read_text().splitlines(),
                                     [f"tag {DIGEST} {destination}", f"push {destination}"])

    def test_actual_listener_load_step_accepts_one_image_for_the_checked_merge_only(self):
        workflow = (ROOT / ".github/workflows/pr-preview-publish.yml").read_text()
        step = workflow.split("      - name: Load and verify the image without executing it\n")[1]
        script = textwrap.dedent(step.split("        run: |\n")[1].split("\n      - uses:")[0])
        fake_commands = """
        zstd() { printf 'image data'; }
        docker() {
          case "$1 ${2-}" in
            'image ls')
              printf 'unrelated:cached sha256:other\\n'
              if [[ -e "$RUNNER_TEMP/loaded" ]]; then printf '%s\\n' "$LOADED"; fi
              ;;
            'load ')
              cat > /dev/null
              touch "$RUNNER_TEMP/loaded"
              ;;
            "image inspect")
              [[ "$3" == "cantinarr-root-smoke:$REVISION" ]] || return 1
              if [[ "$5" == '{{.Id}}' ]]; then printf '%s\\n' "$DIGEST"; else printf '%s\\n' "$IDENTITY"; fi
              ;;
            *) return 1 ;;
          esac
        }
        """
        expected = f"cantinarr-root-smoke:{MERGE} {DIGEST}"
        identity = f"linux/amd64 {MERGE}"
        for loaded, inspected, valid in [
            (expected, identity, True),
            (expected + f"\nghcr.io/{REPO}:latest {DIGEST}", identity, False),
            (expected, f"linux/arm64 {MERGE}", False),
            (expected, f"linux/amd64 {SHA}", False),
        ]:
            with self.subTest(loaded=loaded, inspected=inspected), tempfile.TemporaryDirectory() as temp:
                root = Path(temp)
                (root / "preview-selection.json").write_text(json.dumps({"revision": MERGE}))
                output = root / "outputs"
                env = {**os.environ, "RUNNER_TEMP": temp, "GITHUB_OUTPUT": str(output),
                       "REVISION": MERGE, "DIGEST": DIGEST, "LOADED": loaded, "IDENTITY": inspected}
                result = subprocess.run(["bash", "-c", textwrap.dedent(fake_commands) + script],
                                        env=env, capture_output=True, text=True)
                if valid:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(output.read_text(), f"id={DIGEST}\n")
                else:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(output.exists())
