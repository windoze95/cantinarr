"""Release attachment fails closed on a different tag, signer, or existing asset."""

import json
import os
from pathlib import Path
from subprocess import CompletedProcess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import publish_android_apk as publish


class AndroidApkReleaseTest(unittest.TestCase):
    tag = "v1.2.0"
    sha = "a" * 40
    release = {"tag_name": tag, "draft": False, "prerelease": False, "assets": []}

    def test_stable_release_requires_exact_candidate(self):
        with patch.dict(os.environ, {"GITHUB_REPOSITORY": "test/repo"}), patch.object(publish, "api") as api:
            api.side_effect = [self.release, {"sha": self.sha}]
            self.assertEqual(publish.stable_release(self.tag, self.sha), self.release)
            api.side_effect = [self.release, {"sha": "b" * 40}]
            with self.assertRaisesRegex(publish.ReleaseError, "does not point"):
                publish.stable_release(self.tag, self.sha)
            for state in ("prerelease", "draft"):
                api.side_effect = [self.release | {state: True}]
                with self.assertRaisesRegex(publish.ReleaseError, "public stable"):
                    publish.stable_release(self.tag, self.sha)

    def test_selects_exact_record_and_skips_pre_unifiedpush_releases(self):
        ref = "refs/heads/release/1.2.0"
        android = {"schema": 1, "platform": "android", "channel": "candidate",
                   "repository": "test/repo", "sha": self.sha, "ref": ref,
                   "version": "1.2.1", "build_number": "512"}
        manifest = {"schema": 1, "sha": self.sha, "ref": ref, "components": {"android": android}}
        release = self.release | {"assets": [{"name": "release-candidate.json"}]}
        with patch.dict(os.environ, {"GITHUB_REPOSITORY": "test/repo"}), \
             patch.object(publish, "api") as api, patch.object(publish, "command") as gh, \
             patch.object(publish, "emit") as emit:
            api.side_effect = [[release], {"sha": self.sha}, {"status": "behind"}]
            publish.select("")
            gh.assert_not_called()
            emit.assert_called_once_with({"candidates": "[]"})
            emit.reset_mock()
            api.side_effect = [[release], {"sha": self.sha}, {"status": "ahead"}]
            gh.return_value = json.dumps(manifest)
            publish.select("")
            self.assertEqual(json.loads(emit.call_args.args[0]["candidates"]),
                             [{"tag": self.tag, "version": "1.2.1", "version_code": "512", "sha": self.sha}])
            api.side_effect = [[release], {"sha": self.sha}, {"status": "ahead"}]
            android["sha"] = "b" * 40
            gh.return_value = json.dumps(manifest)
            with self.assertRaisesRegex(publish.ReleaseError, "exact Android candidate"):
                publish.select("")

    def test_server_only_latest_does_not_hide_older_android_candidate(self):
        latest = self.release | {"tag_name": "v1.2.1", "assets": [{"name": "release-candidate.json"}]}
        coordinated = self.release | {"assets": [{"name": "release-candidate.json"}]}
        ref = "refs/heads/release/1.2.0"
        android = {"schema": 1, "platform": "android", "channel": "candidate",
                   "repository": "test/repo", "sha": self.sha, "ref": ref,
                   "version": "1.2.0", "build_number": "512"}
        manifest = {"schema": 1, "sha": self.sha, "ref": ref, "components": {"android": android}}
        with patch.dict(os.environ, {"GITHUB_REPOSITORY": "test/repo"}), \
             patch.object(publish, "api", side_effect=[
                 [latest, coordinated], {"sha": "b" * 40}, {"status": "ahead"},
                 {"sha": self.sha}, {"status": "ahead"},
             ]) as api, patch.object(publish, "command", side_effect=[
                 json.dumps({"components": {"server": {}}}), json.dumps(manifest),
             ]), patch.object(publish, "emit") as emit:
            publish.select("")
            self.assertEqual(api.call_args_list[0].args, ("repos/test/repo/releases?per_page=100",))
            self.assertEqual([item["tag"] for item in json.loads(emit.call_args.args[0]["candidates"])],
                             ["v1.2.0"])

    def test_pending_play_release_never_attaches(self):
        with patch.dict(os.environ, {"GITHUB_REPOSITORY": "test/repo"}), \
             patch.object(publish, "stable_release"), patch.object(publish, "attach") as attach, \
             patch.object(publish.subprocess, "run", return_value=CompletedProcess([], 3, "", "")):
            publish.publish(self.tag, "1.2.0", "512", self.sha, "/sdk")
            attach.assert_not_called()

    def test_validates_play_signer_and_candidate_identity(self):
        cert = "c" * 64
        signer = f"Signer #1 certificate SHA-256 digest: {cert}\n"
        badging = "package: name='codes.julian.cantinarr' versionCode='512' versionName='1.2.0'\n"
        with patch.object(publish, "command", side_effect=[signer, badging] * 2) as command:
            publish.verify(Path("app.apk"), cert, "1.2.0", "512", Path("/sdk"))
            with self.assertRaisesRegex(publish.ReleaseError, "version code"):
                publish.verify(Path("app.apk"), cert, "1.2.0", "513", Path("/sdk"))
            command.side_effect = [signer + signer.replace("#1", "#2")]
            with self.assertRaisesRegex(publish.ReleaseError, "APK signer"):
                publish.verify(Path("app.apk"), cert, "1.2.0", "512", Path("/sdk"))

    def test_existing_conflicting_asset_prevents_all_uploads(self):
        with TemporaryDirectory() as directory:
            staged = Path(directory) / "app.apk"
            staged.write_bytes(b"new")
            checksum = staged.with_suffix(".apk.sha256")

            def github(*args):
                self.assertEqual(args[2], "download")
                (Path(args[-1]) / staged.name).write_bytes(b"old")

            release = self.release | {"assets": [{"name": staged.name}]}
            with patch.object(publish, "command", side_effect=github):
                with self.assertRaisesRegex(publish.ReleaseError, "not replacing"):
                    publish.attach([checksum, staged], release, self.tag, "test/repo", self.sha)

    def test_attaches_only_missing_assets_and_checks_result(self):
        with TemporaryDirectory() as directory:
            apk = Path(directory) / "app.apk"
            checksum = apk.with_suffix(".apk.sha256")
            apk.write_bytes(b"verified apk")
            checksum.write_bytes(b"checksum")
            existing = self.release | {"assets": [{"name": apk.name}]}

            def github(*args):
                if args[2] == "download":
                    (Path(args[-1]) / apk.name).write_bytes(apk.read_bytes())
                elif args[2] == "upload":
                    self.assertEqual(Path(args[4]), checksum)
                else:
                    self.fail(f"Unexpected GitHub call: {args}")

            verified = self.release | {"assets": [
                {"name": path.name, "digest": "sha256:" + publish.digest(path),
                 "browser_download_url": "https://example.invalid/" + path.name}
                for path in (apk, checksum)
            ]}
            with patch.object(publish, "command", side_effect=github) as command, \
                 patch.object(publish, "stable_release", side_effect=[existing, verified]), \
                 patch("builtins.print") as output:
                publish.attach([apk, checksum], existing, self.tag, "test/repo", self.sha)
                self.assertEqual([call.args[2] for call in command.call_args_list], ["download", "upload"])
                output.assert_called_once_with("https://example.invalid/app.apk")


    def test_only_zero_byte_starter_is_removed_before_retry(self):
        with TemporaryDirectory() as directory:
            apk = Path(directory) / "app.apk"
            apk.write_bytes(b"verified apk")
            starter = {"name": apk.name, "state": "starter", "size": 0, "id": 540}
            initial = self.release | {"assets": [starter]}
            after = self.release | {"assets": [
                {"name": apk.name, "digest": "sha256:" + publish.digest(apk),
                 "browser_download_url": "https://example.invalid/app.apk"}
            ]}
            with patch.dict(os.environ, {"GITHUB_REPOSITORY": "test/repo"}), \
                 patch.object(publish, "stable_release", side_effect=[initial, after]), \
                 patch.object(publish, "command") as gh:
                publish.attach([apk], initial, self.tag, "test/repo", self.sha)
                self.assertEqual(gh.call_args_list[0].args,
                                 ("gh", "api", "--method", "DELETE", "repos/test/repo/releases/assets/540"))
                self.assertEqual(gh.call_args_list[1].args[2], "upload")
            self.assertFalse(publish.empty_starter(starter | {"state": "uploaded"}))
            self.assertFalse(publish.empty_starter(starter | {"size": 1}))
