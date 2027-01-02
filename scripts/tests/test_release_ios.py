import hashlib
import io
import json
import os
from fnmatch import fnmatchcase
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import zipfile

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import ios_beta as beta
import ios_evidence as ev
import release_control as rc

SHA, SOURCE = "a" * 40, "b" * 40
START, END = "2026-05-10T10:00:00Z", "2026-05-10T10:01:00Z"
RECORD = dict(policy=SHA, sha=SOURCE, ref="refs/heads/release/2.0.0", ci_head=SOURCE,
              version="2.0.0", channel="candidate", build_number="600", run_id=21, run_attempt=1,
              platform="ios", repository=ev.REPO, schema=1)


def job_step(name, start=START, end=END):
    return dict(name=name, started_at=start, completed_at=end, conclusion="success")


class Evidence(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO))
        self.run_record = dict(id=21, run_attempt=1, event="workflow_dispatch", status="completed",
                               path=".github/workflows/testflight.yml", head_branch="main", head_sha=SHA,
                               repository=dict(full_name=ev.REPO), head_repository=dict(full_name=ev.REPO),
                               workflow_id=7, conclusion="success")
        self.job = dict(name="deploy", run_id=21, head_sha=SHA, conclusion="success",
                        steps=[job_step("Seal intent", START, START), job_step("Checkout selected source", START, START),
                               job_step("Upload to TestFlight"), job_step("Record upload", END, END)])
        self.files = {}
        self.artifacts = []
        self.add("ios-intent-1", START, RECORD)
        self.add("ios-release-record-1", END, RECORD)
        self.enterContext(patch.object(rc, "command", side_effect=self.command))
        self.enterContext(patch.object(rc, "api", side_effect=self.api))
        self.enterContext(patch.object(rc, "pages", side_effect=self.pages))
        self.enterContext(patch.object(rc, "branch_state", return_value={"release/2.0.0": SOURCE}))
        self.ci = self.enterContext(patch.object(ev, "verify_ci"))

    def add(self, name, when, data):
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as f:
            f.writestr("release.json", json.dumps(data))
        raw = buf.getvalue()
        aid = len(self.artifacts) + 1
        self.files[aid] = raw
        self.artifacts.append(dict(id=aid, name=name, size_in_bytes=len(raw), expired=False, created_at=when,
                                   workflow_run=dict(id=21, head_sha=SHA), digest="sha256:" + hashlib.sha256(raw).hexdigest()))

    def command(self, *args):
        if args[0] == "gh":
            return self.files[int(args[-1].split("/")[-2])]
        if args[1] in ("rev-list", "rev-parse"):
            return SHA.encode()
        self.assertEqual(args[1], "diff")
        return b""

    def api(self, path):
        if "workflows/" in path:
            return {"id": 7}
        if path.endswith("branches/main"):
            return {"commit": {"sha": SHA}}
        if path.endswith("approvals"):
            return self.approvals
        if "pulls/" in path:
            return self.pr
        return self.run_record

    def pages(self, path):
        if "jobs?" in path:
            return [{"jobs": [self.job]}]
        if "artifacts?name" in path:
            return [{"artifacts": []}]
        return [{"artifacts": self.artifacts}]

    def test_exact_intent_and_receipt_required_before_completion(self):
        upload = ev.upload(21, 1, False)
        self.assertEqual(upload["build_number"], "600")
        self.ci.assert_called_with(RECORD)
        with self.assertRaises(rc.ReleaseError):
            rc.select_record("ios", 21)
        self.artifacts.pop()
        self.add("ios-release-record-1", END, dict(RECORD, build_number="999"))
        with self.assertRaises(rc.ReleaseError):
            ev.upload(21, 1, False)

    def test_automatic_main_accepts_attributed_rounding_only(self):
        main = dict(RECORD, channel="beta", ref=ev.MAIN, sha=SHA, ci_head=SHA)
        seal = "2026-05-10T10:00:01Z"
        late = "2026-05-10T10:01:01Z"
        self.job["steps"][1]["completed_at"] = "2026-05-10T10:00:10Z"
        self.job["steps"][2]["started_at"] = "2026-05-10T10:00:10Z"
        self.job["steps"] = [dict(s, number=n) for n, s in enumerate(self.job["steps"], 1)]
        self.artifacts.clear()
        self.add("ios-intent-1", seal, main)
        self.add("ios-release-record-1", late, main)
        logs = io.BytesIO()
        with zipfile.ZipFile(logs, "w") as z:
            for number, label, artifact, at in (
                (1, "Seal intent", self.artifacts[0], START),
                (4, "Record upload", self.artifacts[1], END),
            ):
                z.writestr(f"deploy/{number}_{label}.txt",
                           f"{at[:-1]}.9140070Z Artifact {artifact['name']} has been successfully uploaded! "
                           f"Final size is {artifact['size_in_bytes']} bytes. Artifact ID is {artifact['id']}\n")

        def command(*args):
            if args[:2] == ("git", "log"):
                return b"docs/store-release.md\0"
            return logs.getvalue() if args[-1].endswith("/logs") else self.command(*args)

        with (
            patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_run",
                       GITHUB_WORKFLOW_REF=f"{ev.REPO}/.github/workflows/testflight-complete.yml@{ev.MAIN}"),
            patch.object(rc, "branch_state", return_value={"main": SHA}),
            patch.object(rc, "command", side_effect=command),
        ):
            self.assertEqual(ev.upload(21, 1, False)["channel"], "beta")
            for row, changes in (
                (self.artifacts[0], {"created_at": "2026-05-10T09:59:59.999999Z"}),
                (self.artifacts[0], {"created_at": "2026-05-10T10:00:01.000001Z"}),
                (self.artifacts[1], {"created_at": "2026-05-10T10:01:02Z"}),
                (self.artifacts[1], {"created_at": "unknown"}),
                (self.artifacts[0], {"id": 3}),
                (self.artifacts[0], {"expired": True}),
                (self.artifacts[0], {"digest": "sha256:" + SHA}),
                (self.artifacts[0]["workflow_run"], {"id": 22}),
                (self.artifacts[1]["workflow_run"], {"head_sha": SOURCE}),
                (self.run_record, {"run_attempt": 2}),
                (self.job["steps"][1], {"number": 3}),
                (self.job["steps"][1], {"completed_at": seal}),
                (self.job["steps"][1], {"started_at": "2026-05-10T09:59:59Z"}),
                (self.job["steps"][2], {"conclusion": "skipped"}),
                (self.job["steps"][3], {"started_at": START}),
            ):
                with self.subTest(changes=changes), patch.dict(row, changes), self.assertRaises((rc.ReleaseError, ValueError)):
                    ev.upload(21, 1, False)
            self.artifacts.append(self.artifacts[0])
            with self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False)
            self.artifacts.pop()
            wrong_step_logs = io.BytesIO()
            with zipfile.ZipFile(wrong_step_logs, "w") as z:
                with zipfile.ZipFile(logs) as original:
                    z.writestr("deploy/5_Cleanup keychain.txt", original.read("deploy/4_Record upload.txt"))
                    z.writestr("deploy/1_Seal intent.txt", original.read("deploy/1_Seal intent.txt"))
            with patch.object(logs, "getvalue", return_value=wrong_step_logs.getvalue()), self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False)
            with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch"), self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False)
            with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_SHA=SHA):
                self.assertEqual(ev.upload(21, 1, False, recover_main=True)["channel"], "beta")
                with patch.object(logs, "getvalue", return_value=wrong_step_logs.getvalue()), \
                        self.assertRaises(rc.ReleaseError):
                    ev.upload(21, 1, False, recover_main=True)
            self.artifacts[0]["created_at"], self.artifacts[1]["created_at"] = START, END
            self.assertEqual(ev.upload(21, 1, False)["channel"], "beta")

    def test_manual_retry_rounding_excludes_candidates_and_production(self):
        with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch",
                        GITHUB_WORKFLOW_REF=f"{ev.REPO}/.github/workflows/testflight-complete.yml@{ev.MAIN}"):
            self.job["steps"] = [dict(s, number=n) for n, s in enumerate(self.job["steps"], 1)]
            self.artifacts[1]["created_at"] = "2026-05-10T10:01:01Z"
            log = (f"2026-05-10T10:01:00.91Z Artifact ios-release-record-1 has been successfully uploaded! "
                   f"Final size is {len(self.files[2])} bytes. Artifact ID is 2")
            with patch.object(ev, "upload_log_attribution", return_value={"Record upload": log}) as logs:
                with self.assertRaises(rc.ReleaseError):
                    ev.upload(21, 1, False, recover_main=True)
                logs.assert_called_once()
                with self.assertRaises(rc.ReleaseError):
                    rc.select_record("ios", 21)
                logs.assert_called_once()

    def test_incident_recovery_rejects_substitutes_even_with_identical_bytes(self):
        rid = ev.RECOVERY_RUN
        self.run_record.update(id=rid, event="push")
        self.job.update(id=164830004155, run_id=rid, started_at="2027-01-02T01:02:30Z",
                        completed_at="2027-01-02T01:10:04Z")
        for step, number, start, end in zip(self.job["steps"], (7, 8, 21, 22),
                                            ("03:21", "03:22", "08:26", "09:52"),
                                            ("03:22", "03:32", "09:52", "09:53")):
            step.update(number=number, started_at=f"2027-01-02T01:{start}Z", completed_at=f"2027-01-02T01:{end}Z")
        main = dict(RECORD, channel="beta", ref=ev.MAIN, sha=SHA, ci_head=SHA, version="1.5.0",
                    build_number="460", run_id=rid)
        self.artifacts.clear()
        self.add("ios-intent-1", "2027-01-02T01:03:23Z", main)
        intent = self.artifacts[0]
        intent.update(id=18436023022, workflow_run=dict(id=rid, head_sha=SHA))
        receipt = dict(intent, id=18436412908, name="ios-release-record-1", created_at="2027-01-02T01:09:54Z")
        self.artifacts.append(receipt)
        raw = self.files[1]

        def command(*args):
            if args[0] == "gh":
                self.assertTrue(args[-1].endswith("/zip"), "Incident recovery must not require retained logs")
                return raw
            return b"" if args[:2] == ("git", "log") else self.command(*args)

        with (
            patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_SHA=SOURCE,
                       GITHUB_WORKFLOW_REF=f"{ev.REPO}/.github/workflows/testflight-complete.yml@{ev.MAIN}"),
            patch.object(ev, "RECOVERY_BASE", SHA),
            patch.object(ev, "RECOVERY_ZIP", (len(raw), intent["digest"])),
            patch.object(ev, "require_recovery_squash"),
            patch.object(rc, "branch_state", return_value={"main": SOURCE}),
            patch.object(rc, "command", side_effect=command),
        ):
            self.assertEqual(ev.upload(rid, 1, False, recover_main=True)["build_number"], "460")
            for row, changes in (
                (intent, dict(id=123)), (receipt, dict(id=124)),
                (intent, dict(created_at="2027-01-02T01:03:22Z")),
                (receipt, dict(created_at="2027-01-02T01:09:53Z")),
                (receipt, dict(size_in_bytes=len(raw) + 1)),
                (self.job, dict(id=125)), (self.job, dict(completed_at="2027-01-02T01:10:05Z")),
                (self.job["steps"][0], dict(number=6)),
                (self.job["steps"][1], dict(completed_at="2027-01-02T01:03:33Z")),
                (self.job["steps"][2], dict(started_at="2027-01-02T01:08:25Z")),
                (self.job["steps"][3], dict(number=23)),
            ):
                with self.subTest(changes=changes), patch.dict(row, changes), self.assertRaises(rc.ReleaseError):
                    ev.upload(rid, 1, False, recover_main=True)
            with patch.object(ev, "RECOVERY_ZIP", (len(raw), "sha256:" + "0" * 64)), self.assertRaises(rc.ReleaseError):
                ev.upload(rid, 1, False, recover_main=True)

    def test_trigger_cannot_redirect_or_replay_an_attempt(self):
        self.assertTrue(beta.triggered_upload(self.run_record, self.run_record))
        for changed in (dict(run_attempt=2), dict(id=23), dict(head_repository={"full_name": "fork/app"}),
                        dict(head_sha=SOURCE), dict(workflow_id=6), dict(conclusion="failure")):
            with self.assertRaises(rc.ReleaseError):
                beta.triggered_upload(dict(self.run_record, **changed), self.run_record)
        self.artifacts.clear()
        self.assertFalse(beta.triggered_upload(self.run_record, self.run_record))

    def test_rejects_forged_stale_or_incomplete_evidence(self):
        for obj, field, bad in [
                (self.run_record, "event", "pull_request"), (self.run_record, "head_branch", "release/2.0.0"),
                (self.run_record, "path", ".github/workflows/untrusted.yml"), (self.run_record, "run_attempt", 2),
                (self.run_record, "head_repository", dict(full_name="fork/app")), (self.job, "conclusion", "failure"),
                (self.job, "name", "unrelated"), (self.job["steps"][2], "conclusion", "skipped"),
                (self.artifacts[0], "created_at", END), (self.artifacts[0], "digest", "sha256:" + SHA),
                (self.artifacts[1], "name", "ios-release-record-2"), (self.artifacts[1], "expired", True)]:
            with self.subTest(field=field), patch.dict(obj, {field: bad}), self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False)
        with patch.object(rc, "branch_state", return_value={"release/2.0.0": SHA}), self.assertRaises(rc.ReleaseError):
            ev.upload(21, 1, False)
        self.ci.side_effect = rc.ReleaseError("stale CI")
        with self.assertRaises(rc.ReleaseError):
            ev.upload(21, 1, False)

    def test_approval_and_reviewed_merge_for_preview(self):
        self.run_record.update(path=".github/workflows/mobile-preview.yml", display_title=f"Phone preview PR 3 at {SHA}")
        self.job["name"] = "ios / deploy"
        self.pr = dict(number=3, state="open", base={"ref": "main"}, head={"sha": SHA}, merge_commit_sha=SOURCE)
        self.artifacts.clear()
        record = {**RECORD, **rc.preview_source(self.pr, SHA)}
        self.add("ios-intent-1", START, record)
        self.add("ios-release-record-1", END, record)
        self.approvals = []
        with self.assertRaises(rc.ReleaseError):
            ev.upload(21, 1, True)
        self.approvals.append(dict(state="approved", user={"login": "windoze95"}, environments=[{"name": "mobile-preview"}]))
        self.assertEqual(ev.upload(21, 1, True)["sha"], SOURCE)
        with (
            patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch",
                       GITHUB_WORKFLOW_REF=f"{ev.REPO}/.github/workflows/testflight-complete.yml@{ev.MAIN}"),
            patch.dict(self.artifacts[1], created_at="2026-05-10T10:01:01Z"),
            self.assertRaises(rc.ReleaseError),
        ):
            ev.upload(21, 1, True)
        self.pr["merge_commit_sha"] = SHA
        with self.assertRaises(rc.ReleaseError):
            ev.upload(21, 1, True)

    def test_manifest_and_promotion_require_matching_trusted_completion(self):
        record = dict(RECORD, upload_start=START, upload_end=END)
        result = dict(record, beta_run=21, beta_attempt=1, apple_build="apple")
        with patch.object(ev, "upload", return_value=record), patch.object(ev, "named", return_value=self.artifacts[:1]), \
                patch.object(ev, "run_job", return_value=(self.run_record, self.job)), \
                patch.object(ev, "artifact", return_value=result) as artifact:
            self.assertEqual(rc.select_record("ios", 21), result)
            artifact.return_value = dict(result, build_number="599")
            with self.assertRaises(rc.ReleaseError):
                rc.select_record("ios", 21)

    def test_manual_recovery_keeps_the_original_main_receipt_and_ci(self):
        main = dict(RECORD, channel="beta", ref=ev.MAIN, sha=SHA, ci_head=SHA)
        self.artifacts.clear()
        self.add("ios-intent-1", START, main)
        self.add("ios-release-record-1", END, main)
        with (
            patch.dict(os.environ, GITHUB_SHA=SOURCE),
            patch.object(rc, "branch_state", return_value={"main": SOURCE}),
            patch.object(rc, "command", wraps=self.command) as command,
        ):
            command.side_effect = lambda *args: (
                b"AGENTS.md\0docs/store-release.md\0" if args[:2] == ("git", "log") else self.command(*args)
            )
            with self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False)
            result = ev.upload(21, 1, False, recover_main=True)
            self.assertEqual(result, dict(main, upload_start=ev.date(START).isoformat(),
                                          upload_end=ev.date(END).isoformat()))
            self.ci.assert_called_once_with(main)
            self.ci.side_effect = rc.ReleaseError("not green")
            with self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False, recover_main=True)
            self.ci.side_effect = None
            command.side_effect = lambda *args: (
                b"app/ios/fastlane/what_to_test.txt\0" if args[:2] == ("git", "log") else self.command(*args)
            )
            with self.assertRaises(rc.ReleaseError):
                ev.upload(21, 1, False, recover_main=True)

    def test_manual_recovery_does_not_bypass_candidate_checks_or_freeze(self):
        with patch.dict(os.environ, GITHUB_SHA=SOURCE):
            with patch.object(rc, "branch_state", return_value={"main": SOURCE}):
                with self.assertRaises(rc.ReleaseError):
                    ev.upload(21, 1, False, recover_main=True)
            with patch.object(rc, "branch_state", return_value={"main": SOURCE, "release/2.0.0": SOURCE}):
                with self.assertRaises(rc.ReleaseError):
                    ev.check_main_beta_source(dict(RECORD, sha=SHA))

    def test_main_and_environment_gate_and_secret_scope(self):
        with patch.dict(os.environ, GITHUB_REF=ev.MAIN, GITHUB_REF_PROTECTED="true", GITHUB_SHA=SHA, IOS_READY="true"):
            ev.trusted()
            for key in ("IOS_READY", "GITHUB_REF_PROTECTED", "GITHUB_REF", "GITHUB_REPOSITORY"):
                with patch.dict(os.environ, {key: "false"}), self.assertRaises(rc.ReleaseError):
                    ev.trusted()
        workflows = ROOT / ".github/workflows"
        for name in ("testflight", "mobile-preview", "prepare-mobile"):
            text = (workflows / f"{name}.yml").read_text()
            for key in ("appstore-publishing", "IOS_PUBLISH_", "APP_STORE_CONNECT_", "BUILD_TEST_NOTES"):
                self.assertNotIn(key, text)
        for name in ("appstore-release", "appstore-coordinate", "appstore-status", "testflight-complete", "storelisting"):
            text = (workflows / f"{name}.yml").read_text().split("  appstore-listing:")[-1]
            for key in ("environment: appstore-publishing", "github.ref_protected", "refs/heads/main", "IOS_PUBLISH_KEY_ID"):
                self.assertIn(key, text)
            for key in ("actions/cache", "secrets: inherit", "IOS_DEVELOPER_", "ref: ${{"):
                self.assertNotIn(key, text)


class RecoveryHistory(unittest.TestCase):
    def test_original_ci_rejects_replacement_checkout_receipt(self):
        run = dict(id=53224736099, run_attempt=1, head_sha=SHA, head_branch="main", event="push",
                   path=".github/workflows/ci.yml", repository=dict(full_name=ev.REPO),
                   status="completed", conclusion="success")
        job = dict(name="Test catalog", run_id=run["id"], head_sha=SHA, conclusion="success",
                   steps=[job_step("Record CI evidence")])
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as z:
            z.writestr("ci-source.json", json.dumps({"sha": SHA}))
        raw = buf.getvalue()
        item = dict(name="ci-source-1", id=18435612974, expired=False, workflow_run=run, created_at=START,
                    size_in_bytes=len(raw), digest="sha256:" + hashlib.sha256(raw).hexdigest())
        source = dict(channel="beta", ref=ev.MAIN, sha=SHA, ci_head=SHA)
        with (
            patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO),
            patch.object(rc, "api", return_value={"workflow_runs": [run]}),
            patch.object(rc, "pages", return_value=[{"jobs": [job], "artifacts": [item]}]),
            patch.object(rc, "command", return_value=raw),
        ):
            ev.verify_ci(source, original=True)
            item["id"] += 1
            with self.assertRaises(rc.ReleaseError):
                ev.verify_ci(source, original=True)

    def test_single_reviewed_squash_and_per_commit_documentation_rule(self):
        with tempfile.TemporaryDirectory() as directory:
            env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                       GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@invalid",
                       GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@invalid")

            def git(*args):
                return subprocess.check_output(["git", *args], cwd=directory, env=env).decode().strip()

            def write(path, text):
                dest = Path(directory, path)
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_text(text)

            def commit(label):
                git("add", ".")
                git("commit", "-qm", label)
                return git("rev-parse", "HEAD")

            git("init", "-q", "--template=")
            for path in ev.RECOVERY_PATHS:
                write(path, "original\n")
            base = commit("producer")
            record = dict(sha=base)
            tip = base
            protected = f"{ev.REPO}/.github/workflows/testflight-complete.yml@{ev.MAIN}"
            def local_git(*args):
                self.assertEqual(args[0], "git")
                return subprocess.check_output(args, cwd=directory, env=env)

            with (
                patch.object(ev, "RECOVERY_BASE", base),
                patch.object(ev, "RECOVERY_EXPIRY", "2099-01-09T00:00:00Z"),
                patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO, GITHUB_REF=ev.MAIN,
                           GITHUB_REF_PROTECTED="true", GITHUB_RUN_ATTEMPT="1", IOS_READY="true",
                           GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_WORKFLOW_REF=protected),
                patch.object(rc, "command", side_effect=local_git),
                patch.object(rc, "api", side_effect=lambda path: {"commit": {"sha": tip}}),
                patch.object(rc, "pages", side_effect=lambda path: [[{"name": "main", "commit": {"sha": tip}}]]),
            ):
                write("docs/store-release.md", "docs only\n")
                docs = commit("docs")
                tip = docs
                with patch.dict(os.environ, GITHUB_SHA=tip):
                    ev.check_main_beta_source(record)
                    with self.assertRaises(rc.ReleaseError):
                        ev.require_recovery_squash()
                git("checkout", "-q", "--detach", base)
                for path in ev.RECOVERY_PATHS:
                    write(path, f"reviewed {path}\n")
                write("scripts/ios_evidence.py", f'RECOVERY_DELTA = "{"0" * 64}"\nreviewed\n')
                template = commit("template squash")
                digest = ev.recovery_delta(base, template)
                write("scripts/ios_evidence.py", f'RECOVERY_DELTA = "{digest}"\nreviewed\n')
                git("add", ".")
                git("commit", "-q", "--amend", "--no-edit")
                tip = git("rev-parse", "HEAD")
                with patch.object(ev, "RECOVERY_DELTA", digest), patch.dict(os.environ, GITHUB_SHA=tip):
                    ev.require_recovery_squash()
                    ev.check_main_beta_source(record, exact_recovery=True)
                    with self.assertRaises(rc.ReleaseError):
                        ev.check_main_beta_source(record)
                    with patch.object(ev, "RECOVERY_EXPIRY", "2000-01-09T00:00:00Z"), self.assertRaises(rc.ReleaseError):
                        ev.require_recovery_squash()
                    with patch.dict(os.environ, GITHUB_RUN_ATTEMPT="2"), self.assertRaises(rc.ReleaseError):
                        ev.require_recovery_squash()
                Path(directory, "scripts/ios_beta.py").chmod(0o755)
                git("update-index", "--chmod=+x", "scripts/ios_beta.py")
                git("commit", "-q", "--amend", "--no-edit")
                tip = git("rev-parse", "HEAD")
                with patch.object(ev, "RECOVERY_DELTA", digest), patch.dict(os.environ, GITHUB_SHA=tip):
                    with self.assertRaises(rc.ReleaseError):
                        ev.require_recovery_squash()
                git("checkout", "-q", "--detach", docs)
                write("scripts/ios_beta.py", "changed\n")
                commit("change")
                write("scripts/ios_beta.py", "original\n")
                tip = commit("revert")
                self.assertFalse(git("diff", "--name-only", docs, tip))
                with patch.dict(os.environ, GITHUB_SHA=tip):
                    with self.assertRaises(rc.ReleaseError):
                        ev.check_main_beta_source(record)
                    with self.assertRaises(rc.ReleaseError):
                        ev.require_recovery_squash()


class WorkflowScope(unittest.TestCase):
    def test_new_readiness_does_not_enable_production_or_preview(self):
        workflows = ROOT / ".github/workflows"
        listing = (workflows / "storelisting.yml").read_text()
        completion = (workflows / "testflight-complete.yml").read_text()
        self.assertIn("IOS_READY: ${{ vars.IOS_NONPRODUCTION_READY }}", listing)
        self.assertIn("IOS_READY: ${{ vars.IOS_NONPRODUCTION_READY }}", completion)
        self.assertIn("IOS_PREVIEW_READY: ${{ vars.IOS_PUBLISHING_READY }}", completion)
        for name in ("appstore-release", "appstore-coordinate", "appstore-status"):
            text = (workflows / f"{name}.yml").read_text()
            self.assertIn("IOS_READY: ${{ vars.IOS_PUBLISHING_READY }}", text)
            self.assertNotIn("IOS_NONPRODUCTION_READY", text)
        with patch.dict(os.environ, IOS_READY="true", IOS_PREVIEW_READY=""):
            self.assertEqual(beta.completion_readiness(False), "true")
            self.assertNotEqual(beta.completion_readiness(True), "true")

    def test_candidate_paths_do_not_trigger_store_writes(self):
        changelogs = tuple(
            f"app/android/fastlane/metadata/android/{locale}/changelogs/{filename}"
            for locale in ("en-US", "fr-FR")
            for filename in ("default.txt", "2147483647.txt")
        )
        beta_paths = (changelogs[0], "app/ios/fastlane/what_to_test.txt", "app/pubspec.yaml")
        changed = (
            ".github/workflows/storelisting.yml", ".github/workflows/testflight-complete.yml",
            ".github/workflows/appstore-status.yml", ".github/workflows/testflight.yml",
            "scripts/ios_evidence.py", "scripts/ios_beta.py", "app/ios/fastlane/store_release.rb",
            "scripts/tests/test_release_ios.py", "scripts/tests/test_ios_store.rb", "docs/store-release.md",
            "docs/testing/catalog/baseline-operations-release.md",
        ) + changelogs
        positive = {
            "playstore": ("app/lib/main.dart", "app/pubspec.yaml", "app/android/app/build.gradle.kts"),
            "testflight": ("app/lib/main.dart", "app/pubspec.yaml", "app/ios/Runner/Info.plist",
                           "app/ios/fastlane/Fastfile", "app/ios/fastlane/gallery.rb",
                           "app/ios/fastlane/what_to_test.txt"),
            "storelisting": ("app/android/fastlane/metadata/android/en-US/title.txt",
                             "app/android/fastlane/metadata/android/en-US/images/featureGraphic.png",
                             "app/android/fastlane/metadata/android/fr-FR/images/phoneScreenshots/01.png",
                             "app/ios/fastlane/metadata/en-US/name.txt",
                             "app/ios/fastlane/screenshots/en-US/iphone69_01_discover.png"),
        }
        for name in ("playstore", "testflight", "storelisting"):
            workflow = (ROOT / f".github/workflows/{name}.yml").read_text()
            # Match only the ordered paths (including negations) under the push event.
            push = workflow.split("\n  push:\n", 1)[1].split("\n  workflow_dispatch:", 1)[0]
            paths = []
            for line in push.splitlines():
                if line.startswith("  ") and not line.startswith("    "):
                    break
                if line.startswith("      - "):
                    paths.append(line[8:].strip("'\""))
            self.assertTrue(paths, name)
            def includes(path):
                included = False
                for pattern in paths:
                    if fnmatchcase(path, pattern.removeprefix("!")):
                        included = not pattern.startswith("!")
                return included

            for path in changed + positive[name]:
                with self.subTest(workflow=name, path=path):
                    self.assertEqual(includes(path), path in positive[name])
            with self.subTest(workflow=name, paths=beta_paths):
                self.assertEqual(any(map(includes, beta_paths)), name != "storelisting")
            if name == "storelisting":
                for pattern in ("app/android/fastlane/metadata/**", "app/ios/fastlane/metadata/**",
                                "app/ios/fastlane/screenshots/**"):
                    self.assertIn(pattern, paths)
                self.assertIn("    branches: [main, 'release/**']", push)
                self.assertIn("\n  workflow_dispatch:", workflow)
                for listing in positive[name]:
                    for changelog in changelogs:
                        for files in ((listing, changelog), (changelog, listing)):
                            with self.subTest(workflow=name, paths=files):
                                self.assertTrue(any(map(includes, files)))


class Status(unittest.TestCase):
    def test_only_idle_schedule_skips_readiness(self):
        with (
            patch.dict(os.environ, GITHUB_EVENT_NAME="schedule", SUBMISSION_RUN=""),
            patch.object(ev, "protected_main", create=True) as protected,
            patch.object(ev, "trusted", side_effect=rc.ReleaseError("not ready")) as trusted,
            patch.object(ev, "latest_submission", create=True, return_value=None) as latest,
            patch.object(ev, "observe") as observe,
        ):
            ev.main("status")
            protected.assert_called_once()
            trusted.assert_not_called()
            observe.assert_not_called()
            latest.side_effect = rc.ReleaseError("lookup failed")
            with self.assertRaisesRegex(rc.ReleaseError, "lookup failed"):
                ev.main("status")
            latest.side_effect = None
            latest.return_value = 21
            with self.assertRaisesRegex(rc.ReleaseError, "not ready"):
                ev.main("status")
            with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch"):
                with self.assertRaisesRegex(rc.ReleaseError, "not ready"):
                    ev.main("status")
            observe.assert_not_called()

    def test_partial_inventory_is_not_idle(self):
        page = {"total_count": 2, "workflow_runs": [{"id": 21}]}
        with (
            patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO),
            patch.object(rc, "pages", return_value=[page]),
            self.assertRaises(rc.ReleaseError),
        ):
            ev.latest_submission()


class Beta(unittest.TestCase):
    def setUp(self):
        self.record = dict(RECORD, upload_start=START, upload_end=END)
        self.calls, self.notes, self.group = [], [], []
        self.state = "READY_FOR_BETA_SUBMISSION"
        self.attrs = dict(version="600", processingState="VALID", uploadedDate=START, expirationDate="2099-01-01T00:00:00Z",
                          expired=False, usesNonExemptEncryption=False, buildAudienceType="APP_STORE_ELIGIBLE")

    def get_all(self, path):
        return self.notes if path.endswith("betaBuildLocalizations") else self.group

    def get(self, path, **kwargs):
        if path.startswith("/v1/builds?"):
            return 200, {"data": [{"id": "b"}], "meta": {"paging": {"total": 1}}}
        if "buildBetaDetail" in path:
            return 200, {"data": {"attributes": dict(externalBuildState=self.state, internalBuildState="IN_BETA_TESTING")}}
        app = dict(id=beta.APP, type="apps", attributes=dict(bundleId=beta.BUNDLE))
        if "betaGroups" in path:
            return 200, dict(data=dict(attributes=dict(isInternalGroup=False, name="Public Beta")), included=[app])
        train = dict(type="preReleaseVersions", id="train", attributes=dict(version="2.0.0", platform="IOS"))
        return 200, dict(data=dict(type="builds", id="b", attributes=self.attrs,
                                   relationships=dict(app=dict(data=app), preReleaseVersion=dict(data=train))), included=[app, train])

    def request(self, method, path, body, **kwargs):
        self.calls.append((method, path))
        if "betaBuildLocalizations" in path:
            self.notes[:] = [dict(body["data"], id="copy")]
        elif "betaAppReviewSubmissions" in path:
            self.state = "BETA_APPROVED"
        else:
            self.group[:] = body["data"]
        return 201, {}

    def finish(self):
        return beta.finish(self, self.record, "Verified notes", 0, lambda: None)

    def test_completion_and_retry_are_independent_of_upload(self):
        self.assertEqual(self.finish(), "b")
        self.assertEqual(self.finish(), "b")
        self.assertEqual([c[1] for c in self.calls], ["/v1/betaBuildLocalizations", "/v1/betaAppReviewSubmissions",
                                                    f"/v1/betaGroups/{beta.GROUP}/relationships/builds"])
        self.state = "WAITING_FOR_BETA_REVIEW"
        with self.assertRaises(rc.ReleaseError):
            self.finish()
        self.assertEqual(len(self.calls), 3)

    def test_internal_preview_notes_only(self):
        self.record["channel"] = "preview"
        with self.assertRaises(rc.ReleaseError):
            self.finish()
        self.attrs["buildAudienceType"] = "INTERNAL_ONLY"
        self.finish()
        self.assertEqual(self.calls, [("POST", "/v1/betaBuildLocalizations")])

    def test_wrong_build_or_timing_prevents_even_notes(self):
        for key, value in dict(processingState="INVALID", expired=True, buildAudienceType="INTERNAL_ONLY",
                               version="599", uploadedDate="2025-02-01T00:00:00Z").items():
            with patch.dict(self.attrs, {key: value}), self.assertRaises(rc.ReleaseError):
                self.finish()
        self.assertFalse(self.calls)

    def test_recovery_blocks_other_uploads_even_at_the_same_source(self):
        producer = dict(id=21, status="completed", updated_at=END, head_sha=SHA)
        newer = dict(id=22, status="completed", updated_at=END, head_sha=SHA)
        with patch.object(ev, "complete_rows", create=True, side_effect=[[producer], []]):
            beta.check_upload_history(self.record)
        for another in (newer, dict(newer, status="in_progress", updated_at="2026-05-01T00:00:00Z")):
            with (
                patch.object(ev, "complete_rows", create=True, return_value=[producer, another]),
                self.assertRaises(rc.ReleaseError),
            ):
                beta.check_upload_history(self.record)

    def test_recovery_blocks_a_newer_apple_build_before_any_write(self):
        selected = dict(id="b", attributes=self.attrs)
        newer = dict(id="new", attributes=dict(self.attrs, version="601"))
        with patch.object(self, "get_all", return_value=[selected]):
            beta.check_apple_upload_history(self, self.record, "b")
        with patch.object(self, "get_all", return_value=[selected, newer]):
            with self.assertRaises(rc.ReleaseError):
                beta.finish(
                    self, self.record, "Verified notes", 0, lambda: None,
                    recover_main=True,
                )
        self.assertFalse(self.calls)

    def test_exact_apple_time_needs_agreement_from_direct_and_inventory(self):
        self.record.update(channel="beta", ref=ev.MAIN, upload_start="2027-01-02T01:08:26Z",
                           upload_end="2027-01-02T01:09:52Z")
        exact = "2027-01-02T01:10:43Z"
        self.attrs["uploadedDate"] = exact
        original = self.get_all
        for direct, inventory, other in (
            (exact, "2027-01-02T01:10:42Z", []),
            ("2027-01-02T01:10:44Z", exact, []),
            ("2027-01-01T17:10:43.0000001-08:00", exact, []),
            (exact, "2027-01-02T06:40:43.001+05:30", []),
            (exact, "2027-01-02T01:10:43-08:00", []),
            (exact, exact, [{"id": "other", "attributes": dict(version="601", uploadedDate=exact)}]),
            (exact, exact, [{"id": "other", "attributes": dict(version="599", uploadedDate=exact)}]),
        ):
            self.attrs["uploadedDate"] = direct
            rows = [dict(id="b", attributes=dict(self.attrs, uploadedDate=inventory)), *other]
            with (
                self.subTest(direct=direct, inventory=inventory, other=bool(other)),
                patch.object(self, "get_all", side_effect=lambda path: rows if path.startswith("/v1/builds?") else original(path)),
                self.assertRaises(rc.ReleaseError),
            ):
                beta.finish(self, self.record, "Verified notes", 0, lambda: None,
                            recover_main=True, exact_recovery=True)
            self.assertFalse(self.calls)
        self.attrs["uploadedDate"] = exact
        with self.assertRaises(rc.ReleaseError):
            self.finish()
        self.assertFalse(self.calls)
        self.attrs["uploadedDate"] = "2027-01-01T17:10:43-08:00"
        inventory = dict(self.attrs, uploadedDate="2027-01-02T06:40:43.000+0530")
        with patch.object(self, "get_all", side_effect=lambda path: [dict(id="b", attributes=inventory)]
                          if path.startswith("/v1/builds?") else original(path)):
            self.assertEqual(beta.finish(self, self.record, "Verified notes", 0, lambda: None,
                                         recover_main=True, exact_recovery=True), "b")
        self.assertEqual(len(self.calls), 3)

    def test_manual_recovery_uses_only_the_original_producer_and_does_not_repeat_completion(self):
        record = dict(self.record, channel="beta", ref=ev.MAIN)
        receipts = []
        with (
            patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO, GITHUB_EVENT_NAME="workflow_dispatch",
                       PRODUCER="21", ATTEMPT="1", GITHUB_RUN_ID="22", GITHUB_RUN_ATTEMPT="1",
                       IOS_READY="true", ASC_KEY_ID="fixture", ASC_ISSUER_ID="fixture", ASC_KEY_B64="ZmFrZQ=="),
            patch.object(rc, "api", return_value={"path": ".github/workflows/testflight.yml"}) as api,
            patch.object(ev, "trusted"),
            patch.object(ev, "upload", return_value=record) as upload,
            patch.object(ev, "complete_rows", return_value=receipts) as inventory,
            patch.object(beta, "check_upload_history"),
            patch.object(ev, "materialize", return_value={"version": record["version"]}) as materialize,
            patch.object(beta.mobile_release_notes, "render", return_value="Verified notes"),
            patch.object(beta.tf, "Client") as client,
            patch.object(beta, "finish", return_value="b") as finish,
            patch.object(ev, "save") as save,
            patch.object(rc, "emit") as emit,
        ):
            for alias in ("021", "+21", "-21", " 21", "21 ", "21\n", "2_1", "２１", "2١", "0", ""):
                with self.subTest(producer=alias), patch.dict(os.environ, PRODUCER=alias):
                    with self.assertRaises(rc.ReleaseError):
                        beta.main()
            for action in (api, upload, inventory, materialize, client, finish, save, emit):
                action.assert_not_called()

            beta.main()
            upload.assert_called_once_with(21, 1, False, recover_main=True)
            materialize.assert_called_once_with(record, retained_main=True)
            self.assertTrue(finish.call_args.kwargs["recover_main"])
            save.assert_called_once_with(dict(record, apple_build="b", beta_run=22, beta_attempt=1))
            emit.assert_called_once_with({"completed": "true"})
            # The workflow names the receipt using the raw input string.
            name = f"ios-beta-{os.environ['PRODUCER']}-{os.environ['ATTEMPT']}"
            receipts.append({"id": 1, "name": name, "expired": True})
            with self.assertRaisesRegex(rc.ReleaseError, "Completion already recorded"):
                beta.main()
            inventory.assert_called_with(f"actions/artifacts?name={name}&per_page=100", "artifacts")
            for action in (client, finish, save, emit):
                action.assert_called_once()

    def test_unreadable_completion_inventory_is_not_an_absent_receipt(self):
        with (
            patch.dict(os.environ, GITHUB_REPOSITORY=ev.REPO),
            patch.object(ev.rc, "pages", return_value=[{"total_count": 1, "artifacts": []}]),
            self.assertRaises(rc.ReleaseError),
        ):
            beta.check_no_completion(21, 1)
