import hashlib
import io
import json
import os
from pathlib import Path
import sys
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
