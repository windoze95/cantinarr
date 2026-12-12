"""Temporary PR #797 A/B observation; never retain raw Go test output."""

import argparse
from collections import Counter
import json
import os
from pathlib import Path
import platform
import re
import resource
import subprocess
import tempfile
from threading import Event, Lock, Thread
import time


PINS = {
    "base": "9f48d3dfe6290658338d54efcb4740cc716e07ea",
    "original-head": "63ac2de74c0ebf09151cecaa213814ba537ddd85",
}
MODULE = "github.com/windoze95/cantinarr-server/"
FIXTURES = {
    "internal/remediation": "setupTestService(t)",
    "internal/request": 'newHistoryTestService(t, "", "", "")',
}
FIXTURE_TEST = "TestPR797FixtureTimings"
FIXTURE_SOURCE = """package PACKAGE

import (
    "path/filepath"
    "testing"
    "time"

    "github.com/windoze95/cantinarr-server/internal/db"
)

func TestPR797FixtureTimings(t *testing.T) {
    for range 5 {
        for _, name := range []string{"memory", "file", "shared"} {
            t.Run(name, func(t *testing.T) {
                path := ":memory:"
                if name == "file" {
                    path = filepath.Join(t.TempDir(), "fresh.db")
                }
                start := time.Now()
                if name == "shared" {
                    FIXTURE
                    t.Logf("PR797_TIMING shared %d", time.Since(start).Nanoseconds())
                    return
                }
                database, err := db.Open(path)
                elapsed := time.Since(start)
                if err != nil {
                    t.Fatal("fresh database setup failed")
                }
                t.Cleanup(func() { database.Close() })
                t.Logf("PR797_TIMING %s %d", name, elapsed.Nanoseconds())
            })
        }
    }
}
"""


def capture(args, cwd, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True,
                                   stderr=subprocess.DEVNULL, timeout=20).strip()


def resource_sample(directory):
    cpu = Path("/proc/stat").read_text().splitlines()[0].split()[1:9]
    memory = dict(line.split(":", 1) for line in Path("/proc/meminfo").read_text().splitlines())
    disk = {}
    for line in Path("/proc/diskstats").read_text().splitlines():
        major, minor, device, *stats = line.split()
        sys_device = Path(f"/sys/dev/block/{major}:{minor}")
        if (not sys_device.exists() or (sys_device / "partition").exists()
                or device.startswith(("loop", "ram", "dm-"))):
            continue
        # Linux diskstats sectors are 512 bytes. Named devices allow
        # before/after comparisons without summing partitions or device mapper.
        disk[device] = dict(reads=int(stats[0]), read_bytes=int(stats[2]) * 512,
                            writes=int(stats[4]), write_bytes=int(stats[6]) * 512,
                            busy_ms=int(stats[9]))
    fs = os.statvfs(directory)
    return {
        "cpu_ticks": dict(zip(("user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"),
                              map(int, cpu))),
        "load_average": os.getloadavg(),
        "memory_total_kib": int(memory["MemTotal"].split()[0]),
        "memory_available_kib": int(memory["MemAvailable"].split()[0]),
        "swap_free_kib": int(memory["SwapFree"].split()[0]),
        "tmp_free_bytes": fs.f_bavail * fs.f_frsize,
        "disk_since_boot": disk,
    }


class Evidence:
    def __init__(self, path):
        self.path = path
        self.lock = Lock()
        self.start = time.monotonic()

    def emit(self, event, **fields):
        row = dict(event=event, since_leg_start_s=round(time.monotonic() - self.start, 3), **fields)
        with self.lock, self.path.open("a", encoding="utf-8") as output:
            output.write(json.dumps(row, sort_keys=True) + "\n")


class TestProgress:
    def __init__(self, evidence, phase, server):
        self.evidence = evidence
        self.phase = phase
        self.results = Counter()
        self.tests = {package: Counter() for package in FIXTURES}
        self.package_ends = set()
        self.fixture_counts = Counter()
        self.test_names = {}
        for package in FIXTURES:
            self.test_names[package] = {FIXTURE_TEST} if phase == "fixtures" else {
                name for path in (server / package).glob("*_test.go")
                for name in re.findall(r"^func (Test\w+)\(t \*testing\.T\)", path.read_text(), re.M)
            }

    def observe(self, line):
        try:
            row = json.loads(line)
        except ValueError:
            return
        if not isinstance(row, dict):
            return
        action = row.get("Action")
        package = row.get("Package", "")
        test = row.get("Test", "")
        if not isinstance(package, str) or not isinstance(test, str):
            return
        package = package.removeprefix(MODULE)
        elapsed = row.get("Elapsed")
        elapsed = elapsed if isinstance(elapsed, (int, float)) else None
        if not test and action in ("start", "pass", "fail", "skip", "build-fail"):
            self.results[action] += 1
        if package not in FIXTURES:
            return
        if not test and action in ("start", "pass", "fail", "skip"):
            if action != "start":
                self.package_ends.add(package)
            self.evidence.emit("package", phase=self.phase, package=package, action=action, elapsed_s=elapsed)
        if test and action in ("run", "pass", "fail", "skip"):
            self.tests[package][action] += 1
            if test in self.test_names[package]:
                self.evidence.emit("test", phase=self.phase, package=package, test=test,
                                   action=action, elapsed_s=elapsed)
        if action != "output":
            return
        output = row.get("Output", "")
        if not isinstance(output, str):
            return
        if output.startswith("panic: test timed out after "):
            self.evidence.emit("go_test_timeout", phase=self.phase, package=package)
        if output.strip() == "WARNING: DATA RACE":
            self.evidence.emit("race_detected", phase=self.phase, package=package)
        if self.phase == "fixtures" and test.startswith(FIXTURE_TEST + "/"):
            timing = re.fullmatch(r"\s*zz_pr797_diagnostic_test\.go:\d+: PR797_TIMING (memory|file|shared) (\d{1,15})\s*", output)
            if timing:
                fixture, elapsed_ns = timing.groups()
                self.fixture_counts[package, fixture] += 1
                self.evidence.emit("fixture_timing", package=package, fixture=fixture, elapsed_ns=int(elapsed_ns))

    def finish(self):
        self.evidence.emit("counts", phase=self.phase, all_packages=dict(self.results), focus_tests=self.tests)
        if self.phase == "fixtures":
            self.evidence.emit("fixture_counts", counts={
                package: {kind: self.fixture_counts[package, kind] for kind in ("memory", "file", "shared")}
                for package in FIXTURES
            })
            if any(self.fixture_counts[package, kind] != 5
                   for package in FIXTURES for kind in ("memory", "file", "shared")):
                return False
        return self.package_ends == set(FIXTURES)


def run_phase(evidence, leg, phase, server, env, args, limit):
    progress = TestProgress(evidence, phase, server) if phase != "modules" else None
    done = Event()

    def record_resources(point):
        try:
            evidence.emit("resources", phase=phase, point=point, **resource_sample(env["TMPDIR"]))
        except (OSError, ValueError, KeyError):
            evidence.emit("resource_sample_unavailable", phase=phase, point=point)

    def sample():
        while not done.wait(20):
            record_resources("interval")

    evidence.emit("phase_start", phase=phase, wall_limit=limit)
    print(f"{leg}: {phase} started (wall limit {limit})", flush=True)
    record_resources("start")
    monitor = Thread(target=sample)
    monitor.start()
    started = time.monotonic()
    before = resource.getrusage(resource.RUSAGE_CHILDREN)
    try:
        # timeout manages the process group, including test binaries and compilers.
        with subprocess.Popen(["timeout", "--kill-after=15s", limit, *args], cwd=server, env=env,
                              stdout=subprocess.PIPE if progress else subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL, text=True, errors="replace") as process:
            if progress:
                for line in process.stdout:
                    progress.observe(line)
            status = process.wait()
    except OSError:
        status = 127
    finally:
        done.set()
        monitor.join()
    after = resource.getrusage(resource.RUSAGE_CHILDREN)
    record_resources("end")
    complete = progress.finish() if progress else True
    evidence.emit("phase_exit", phase=phase, status=status, elapsed_s=round(time.monotonic() - started, 3),
                  child_user_cpu_s=round(after.ru_utime - before.ru_utime, 3),
                  child_system_cpu_s=round(after.ru_stime - before.ru_stime, 3),
                  complete=complete)
    print(f"{leg}: {phase} exit {status}, evidence complete={complete}", flush=True)
    return status == 0 and complete


def fixture_overlay(server, work):
    # Add the same two fixture-only tests outside the tracked trees. This overlay
    # is used only after the original, uninstrumented race run has ended.
    replacements = {}
    for package, fixture in FIXTURES.items():
        source = work / (Path(package).name + "_test.go")
        source.write_text(FIXTURE_SOURCE.replace("PACKAGE", Path(package).name).replace("FIXTURE", fixture))
        replacements[str(server / package / "zz_pr797_diagnostic_test.go")] = str(source)
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": replacements}))
    return str(overlay)


def compare(checkouts, output):
    output.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="pr797-", dir=output.parent) as directory:
        work = Path(directory)
        home = work / "home"
        home.mkdir()
        env = {
            "PATH": os.environ["PATH"], "LANG": "C.UTF-8", "HOME": str(home),
            "GOENV": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "1",
            "GOMODCACHE": str(work / "modules"),
        }
        # Both SHAs have the same module inputs. Supply the same downloaded
        # dependency cache, fresh separate build caches, and no result caching.
        base, head = (checkout / "server" for checkout in checkouts)
        same_modules = all((base / name).read_bytes() == (head / name).read_bytes()
                           for name in ("go.mod", "go.sum"))
        successes = []
        for (leg, pin), checkout in zip(PINS.items(), checkouts):
            evidence = Evidence(output / f"{leg}.jsonl")
            evidence.path.write_text("")
            evidence.emit("leg", leg=leg, expected_revision=pin, same_modules=same_modules,
                          machine=platform.machine(), kernel=platform.release(), cpus=os.cpu_count(),
                          affinity_cpus=len(os.sched_getaffinity(0)))
            try:
                actual = capture(["git", "rev-parse", "HEAD"], checkout)
                clean = not capture(["git", "status", "--porcelain", "--untracked-files=all"], checkout)
                if actual != pin or not clean or not same_modules:
                    evidence.emit("checkout_rejected", revision_matches=actual == pin, clean=clean)
                    successes.append(False)
                    continue
                server = checkout / "server"
                leg_dir = work / leg
                leg_dir.mkdir()
                leg_env = dict(env, GOCACHE=str(leg_dir / "build"), TMPDIR=str(leg_dir))
                toolchain = json.loads(capture(["go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED"],
                                               server, leg_env))
                evidence.emit("toolchain", go=toolchain, gcc=capture(["gcc", "-dumpfullversion"], server, leg_env),
                              go_build_cache="fresh-per-leg", go_result_cache="disabled",
                              go_module_cache="shared-prefetched", package_timeout="20m")
                if leg == "base":
                    # A download of the complete graph can extend go.sum.
                    # Let it do that in a scratch module, away from both pins.
                    module_inputs = work / "module-inputs"
                    module_inputs.mkdir()
                    for name in ("go.mod", "go.sum"):
                        (module_inputs / name).write_bytes((server / name).read_bytes())
                    successes.append(run_phase(evidence, leg, "modules", module_inputs, leg_env,
                                               ["go", "mod", "download", "all"], "5m"))
                offline = dict(leg_env, GOPROXY="off")
                test = ["go", "test", "-mod=readonly", "-race", "-count=1", "-json"]
                packages = [f"./{package}" for package in FIXTURES]
                successes.append(run_phase(evidence, leg, "suite", server, offline,
                                           [*test, "-timeout=20m", *packages], "25m"))
                overlay = fixture_overlay(server, leg_dir)
                successes.append(run_phase(evidence, leg, "fixtures", server, offline,
                                           [*test, "-timeout=4m", f"-overlay={overlay}",
                                            f"-run=^{FIXTURE_TEST}$", *packages], "6m"))
            except (OSError, subprocess.SubprocessError, ValueError):
                evidence.emit("diagnostic_error")
                print(f"{leg}: diagnostic setup or collection failed", flush=True)
                successes.append(False)
    return all(successes)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", type=Path)
    parser.add_argument("original_head", type=Path)
    parser.add_argument("output", type=Path)
    options = parser.parse_args()
    raise SystemExit(0 if compare((options.base.resolve(), options.original_head.resolve()),
                                  options.output.resolve()) else 1)
