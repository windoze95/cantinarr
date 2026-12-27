import http.client
import io
import json
from pathlib import Path
import secrets
import stat
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from rel007_arm_smoke import PROBE


class Rel007AuthProbeTests(unittest.TestCase):
    def run_probe(self, mode, responses):
        payload = {"username": secrets.token_hex(16), "password": secrets.token_urlsafe(32)}
        token = secrets.token_hex(32)
        calls = []

        class Connection:
            def __init__(self, host, port, timeout):
                if (host, port) != ("127.0.0.1", 8585):
                    raise AssertionError("probe must stay on the container loopback")

            def request(self, method, path, body, headers):
                data = json.loads(body) if body else {}
                calls.append((method, path, "setup_token" in data, data.get("setup_token") == token))

            def getresponse(self):
                status, body = responses.pop(0)
                if callable(body):
                    body = body(payload["username"])
                response = io.BytesIO(json.dumps(body).encode())
                response.status = status
                return response

            def close(self):
                pass

        file_info = SimpleNamespace(st_mode=stat.S_IFREG | 0o600, st_uid=1234, st_gid=4321)
        with (patch.object(http.client, "HTTPConnection", Connection),
              patch.object(Path, "lstat", return_value=file_info),
              patch.object(Path, "stat", return_value=file_info),
              patch.object(Path, "read_text", return_value=token + "\n") as read_token,
              patch.object(sys, "argv", ["probe", mode]),
              patch.object(sys, "stdin", io.StringIO(json.dumps(payload)))):
            exec(compile(PROBE, "<rel007-probe>", "exec"), {})
            self.assertFalse(responses)
            return calls, read_token.call_count

    def test_older_pinned_image_setup_does_not_read_token_file(self):
        calls, reads = self.run_probe("setup", [
            (200, {"needs_setup": True}), (201, None),
        ])
        self.assertEqual(reads, 0)
        self.assertEqual(calls, [
            ("GET", "/api/auth/status", False, False),
            ("POST", "/api/auth/setup", False, False),
        ])

    def test_new_image_requires_proof_only_during_setup(self):
        calls, reads = self.run_probe("setup", [
            (200, {"needs_setup": True, "setup_token_required": True}), (403, None), (201, None),
        ])
        self.assertEqual(reads, 1)
        self.assertEqual(calls, [
            ("GET", "/api/auth/status", False, False),
            ("POST", "/api/auth/setup", False, False),
            ("POST", "/api/auth/setup", True, True),
        ])

    def test_recreated_server_uses_ordinary_login(self):
        calls, reads = self.run_probe("login", [
            (200, {"needs_setup": False}),
            (200, {"access_token": secrets.token_urlsafe(32)}),
            (200, lambda username: {"username": username, "role": "admin"}),
        ])
        self.assertEqual(reads, 0)
        self.assertEqual(calls, [
            ("GET", "/api/auth/status", False, False),
            ("POST", "/api/auth/login", False, False),
            ("GET", "/api/auth/me", False, False),
        ])
