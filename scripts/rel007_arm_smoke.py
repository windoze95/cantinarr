"""Manual native ARM64 smoke of one reviewed public REL-007 image."""

import functools
import json
import os
from pathlib import Path
import platform
import secrets
import subprocess
import tempfile


REPO = "ghcr.io/windoze95/cantinarr"
SOURCE = "https://github.com/windoze95/cantinarr"
INDEX = "sha256:ec4ff1b67a0519d9ae2f63c399da5592320f72652871ab6ae8a8b6d5e460b9e3"
CHILD = "sha256:f28bd4ae5e492f4353eea38e496b24c0f665a159a4942068922fbd60f5534a60"
REVISION = "6ea33b6b3ffe3ae37720a14aa4098972be3e8f01"
PLATFORM = "linux/arm64"
PUID, PGID = 1234, 4321

# Run probes inside the isolated container. Secrets enter via stdin and
# responses stay in this process; even on failure only the exit status matters.
PROBE = """
import http.client
import json
from pathlib import Path
import stat
import sys
import time

def require(condition):
    if not condition:
        sys.exit(1)

def request(path, status, payload=None, token=None, read=None):
    conn = http.client.HTTPConnection("127.0.0.1", 8585, timeout=3)
    headers = {"Accept-Encoding": "identity"}
    if payload is not None:
        headers["Content-Type"] = "application/json"
    if token is not None:
        headers["Authorization"] = "Bearer " + token
    try:
        conn.request("GET" if payload is None else "POST", path, payload, headers)
        with conn.getresponse() as response:
            if response.status != status:
                return False
            return True if read is None else read(response)
    finally:
        conn.close()

mode = sys.argv[1]
if mode == "ready":
    deadline = time.monotonic() + 60
    while True:
        try:
            if request("/api/health", 200):
                break
        except (OSError, http.client.HTTPException):
            pass
        require(time.monotonic() < deadline)
        time.sleep(1)
    require(request("/canvaskit/canvaskit.wasm", 200, read=lambda response: (
        response.headers.get_content_type() == "application/wasm"
        and response.read(4) == b"\\x00asm"
    )))
    ids = dict(line.split(":", 1) for line in Path("/proc/1/status").read_text().splitlines())
    require(ids["Uid"].split() == [sys.argv[2]] * 4)
    require(ids["Gid"].split() == [sys.argv[3]] * 4)
else:
    payload = sys.stdin.read()
    status = request("/api/auth/status", 200, read=json.load)
    needs_setup = status["needs_setup"]
    if mode == "setup":
        require(needs_setup is True)
        # Older pinned releases predate setup tokens. On newer builds read the
        # proof in the container, never in the workflow or via a command arg.
        if status.get("setup_token_required", False):
            path = Path("/config/setup-token")
            info = path.lstat()
            config = path.parent.stat()
            require(stat.S_ISREG(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o600)
            require((info.st_uid, info.st_gid) == (config.st_uid, config.st_gid))
            require(request("/api/auth/setup", 403, payload))
            credentials = json.loads(payload)
            credentials["setup_token"] = path.read_text().strip()
            payload = json.dumps(credentials)
        require(request("/api/auth/setup", 201, payload))
    elif mode == "login":
        require(needs_setup is False)
        login = request("/api/auth/login", 200, payload, read=json.load)
        me = request("/api/auth/me", 200, token=login["access_token"], read=json.load)
        require(me["username"] == json.loads(payload)["username"] and me["role"] == "admin")
    else:
        sys.exit(1)
"""


class SmokeFailure(Exception):
    """A fixed diagnostic safe to put in the run summary."""


def require(condition, message):
    if not condition:
        raise SmokeFailure(message)


def command(*args, failure, stdin=None, timeout=30):
    try:
        return subprocess.run(
            args, input=stdin, text=True, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, check=True, timeout=timeout,
        ).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        raise SmokeFailure(failure) from None


def validate_dispatch():
    require(
        os.environ.get("GITHUB_EVENT_NAME") == "workflow_dispatch"
        and os.environ.get("GITHUB_REF") == "refs/heads/main",
        "Expected a manual dispatch on main.",
    )
    require(
        tuple(os.environ.get(key) for key in ("INDEX_DIGEST", "CHILD_DIGEST", "IMAGE_REVISION"))
        == (INDEX, CHILD, REVISION),
        "Dispatch inputs do not match the reviewed REL-007 tuple.",
    )


def verify_arm_host(docker):
    arm = {"aarch64", "arm64"}
    require(
        platform.system() == "Linux" and platform.machine() in arm,
        "The runner OS and CPU are not native Linux ARM64.",
    )
    daemon = docker("info", "--format", "{{.OSType}}/{{.Architecture}}",
                    failure="Could not query the local Docker daemon.")
    require(daemon in {f"linux/{arch}" for arch in arm}, "The Docker daemon is not Linux ARM64.")


def verify_image(docker):
    index = json.loads(docker("manifest", "inspect", f"{REPO}@{INDEX}",
                              failure="Could not inspect the pinned public index anonymously."))
    arm_children = [
        descriptor["digest"] for descriptor in index["manifests"]
        if (descriptor.get("platform", {}).get("os"),
            descriptor.get("platform", {}).get("architecture")) == ("linux", "arm64")
    ]
    require(arm_children == [CHILD], "The index does not contain exactly the reviewed Linux ARM64 child.")

    image = f"{REPO}@{CHILD}"
    docker("pull", "--platform", PLATFORM, image, timeout=240,
           failure="Could not pull the pinned public ARM64 child anonymously.")
    inspected, = json.loads(docker("image", "inspect", image,
                                   failure="Could not inspect the pulled image."))
    require(
        f"{inspected['Os']}/{inspected['Architecture']}" == PLATFORM
        and image in inspected["RepoDigests"],
        "The pulled image platform or digest does not match the reviewed child.",
    )
    labels = inspected["Config"]["Labels"]
    require(labels.get("org.opencontainers.image.revision") == REVISION
            and labels.get("org.opencontainers.image.source") == SOURCE,
            "The pulled image labels do not match the reviewed revision and source.")
    return image


def smoke(docker, image, config, report):
    credentials = json.dumps({
        "username": "rel007-" + secrets.token_hex(8),
        "password": secrets.token_urlsafe(32),
        "device_name": "REL-007 smoke",
        "hardware_id": "rel007-smoke",
    })
    config.mkdir(mode=0o755)
    for attempt, mode in enumerate(("setup", "login"), start=1):
        container = docker("create", "--pull=never", "--network=none", "--log-driver=none",
                           "--env", f"PUID={PUID}", "--env", f"PGID={PGID}",
                           "--mount", f"type=bind,src={config},dst=/config", image,
                           failure=f"Could not create container {attempt}.")
        stopped = False
        try:
            docker("start", container, failure=f"Container {attempt} did not start.")
            docker("exec", container, "python3", "-I", "-c", PROBE, "ready", str(PUID), str(PGID),
                   timeout=75, failure=f"Container {attempt} failed health, embedded asset, or PID 1 identity.")
            for path in (config, config / "cantinarr.db", config / "encryption.key"):
                stat = path.stat()
                require((stat.st_uid, stat.st_gid) == (PUID, PGID),
                        f"Container {attempt} did not set expected ownership on {path.name}.")
            report(f"Container {attempt}: health, embedded WASM, PID 1 identity and config ownership passed.")

            if attempt == 1:
                docker("exec", container, "sh", "-ec", """
                    test -s /usr/share/licenses/cantinarr-appletv/INDEX.txt
                    test -s /usr/share/licenses/cantinarr-appletv/pyatv/LICENSE.md
                    test -s /usr/share/licenses/codex-app-server/LICENSE
                    test -s /usr/share/licenses/codex-app-server/NOTICE
                """, failure="Expected bundled notices are missing or empty.")
                report("Bundled Apple TV and Codex notices passed.")

            docker("exec", "-i", container, "python3", "-I", "-c", PROBE, mode, stdin=credentials,
                   failure=f"Container {attempt} failed the synthetic account {mode} probe.")
            report("Created a synthetic admin through first-run setup." if attempt == 1 else
                   "Application state persisted: fresh sign-in after recreation returned the same admin.")
            docker("stop", "--time", "10", container, failure=f"Could not stop container {attempt}.")
            status = int(docker("wait", container, failure=f"Could not read container {attempt} exit status."))
            stopped = True
            description = "graceful" if status == 0 else "not graceful"
            report(f"Container {attempt} stop: process exit status `{status}` ({description}).")
            require(status in (0, 2), f"Container {attempt} had an unexpected stop status.")
        finally:
            # Force removal only on an incomplete run. Never count its exit status as a stop result.
            docker("rm", *([] if stopped else ["--force"]), container,
                   failure=f"Could not remove container {attempt}.")


def report(message):
    print(message, flush=True)
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(summary, "a", encoding="utf-8") as output:
            output.write(f"{message}\n\n")


def main():
    try:
        validate_dispatch()
        with tempfile.TemporaryDirectory(prefix="rel007-", dir=os.environ.get("RUNNER_TEMP")) as directory:
            work = Path(directory)
            auth = work / "docker"
            auth.mkdir()
            # An explicit empty GHCR entry also prevents auto-selecting a credential store.
            (auth / "config.json").write_text('{"auths":{"ghcr.io":{}}}', encoding="utf-8")
            docker = functools.partial(command, "env", "-u", "DOCKER_CONTEXT", "-u", "DOCKER_HOST",
                                       "docker", "--config", str(auth), "--host", "unix:///var/run/docker.sock")
            verify_arm_host(docker)
            report("Native Linux ARM64 runner and local Docker daemon verified.")
            image = verify_image(docker)
            report(f"Reviewed public index `{INDEX}`, ARM64 child `{CHILD}` and source `{SOURCE}@{REVISION}` verified.")
            config = work / "config"
            try:
                smoke(docker, image, config, report)
            finally:
                # The image chowns this disposable bind mount to PUID:PGID.
                command("sudo", "-n", "rm", "-rf", "--", str(config),
                        failure="Could not remove the temporary synthetic config.")
        report("REL-007 ARM64 functional smoke passed. Stop results are reported separately above.")
        return 0
    except SmokeFailure as error:
        report(f"REL-007 ARM64 smoke failed: {error}")
    except (OSError, KeyError, TypeError, ValueError):
        report("REL-007 ARM64 smoke failed: unexpected filesystem or Docker response.")
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
