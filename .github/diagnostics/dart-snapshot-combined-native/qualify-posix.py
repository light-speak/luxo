"""Run the selected native POSIX regressions against the exact combined Dart tree."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
import platform
import re
import runpy
import shutil
import signal
import stat
import subprocess
import tempfile
from urllib.parse import unquote, urljoin, urlsplit

INPUTS = Path(__file__).resolve().parent
HARNESS = runpy.run_path(str(INPUTS / "qualify.py"))
bind_checkout = HARNESS["bind_checkout"]
digest = HARNESS["digest"]
execute = HARNESS["execute"]
hosted_paths = HARNESS["hosted_paths"]
record = HARNESS["record"]
require = HARNESS["require"]
scan_coverage = HARNESS["scan_coverage"]
source_bytes = HARNESS["source_bytes"]
verify_tests = HARNESS["verify_tests"]
SPLIT_ENV = "LUXO_TEST_POSIX_SPLIT_DEVICE_PROJECT"
TEST_FILE = "test/selection_build_test.dart"


def mount_identity(workspace, fixture):
    scratch = fixture / ".tmp"
    require(fixture.resolve(strict=True) == fixture and fixture.parent == workspace
            and scratch.resolve(strict=True) == scratch, "wrong split-device fixture")
    require(list(fixture.iterdir()) == [scratch] and not list(scratch.iterdir()), "split-device fixture is not empty")
    project, mounted = fixture.stat(), scratch.stat()
    require(project.st_dev != mounted.st_dev and project.st_uid == mounted.st_uid == os.geteuid(),
            "split fixture ownership or device differs")
    require(stat.S_IMODE(project.st_mode) == 0o700 and stat.S_IMODE(mounted.st_mode) == 0o770,
            "wrong split fixture permissions")
    return [(info.st_dev, info.st_ino, info.st_uid, stat.S_IMODE(info.st_mode)) for info in (project, mounted)]


@contextmanager
def split_device_fixture(workspace):
    require(SPLIT_ENV not in os.environ, "expected a mount owned by this diagnostic")
    project = Path(tempfile.mkdtemp(prefix="dart-split-device-", dir=workspace))
    scratch = project / ".tmp"
    try:
        scratch.mkdir(mode=0o700)
        options = f"size=16m,uid={os.geteuid()},gid={os.getegid()},mode=0770,nosuid,nodev,noexec"
        subprocess.run(["sudo", "-n", "mount", "-t", "tmpfs", "-o", options, project.name, str(scratch)],
                       check=True, timeout=30)
        yield project
    finally:
        if scratch.exists():
            mount = subprocess.run(
                ["findmnt", "--noheadings", "--raw", "--output", "SOURCE,FSTYPE", "--mountpoint", str(scratch)],
                capture_output=True, text=True, check=False, timeout=15,
            )
            if mount.returncode == 0:
                require(mount.stdout.split() == [project.name, "tmpfs"], "unexpected mount identity")
                subprocess.run(["sudo", "-n", "umount", str(scratch)], check=True, timeout=30)
            else:
                require(mount.returncode == 1 and not mount.stderr.strip(), "cannot inspect fixture mount")
            scratch.rmdir()
        project.rmdir()


def native_tests(dart, package, env, evidence, label, names):
    coverage = evidence / f"raw-{label}-coverage"
    selector = "^(?:" + "|".join(re.escape(name).replace(r"\ ", " ") for name in names) + ")$"
    expected = [[TEST_FILE, name] for name in sorted(names)]
    events = record([dart, "test", "--concurrency=1", "--reporter=json", "--branch-coverage",
                     f"--coverage={coverage}", TEST_FILE, "--name", selector],
                    package, env, evidence, label, 600)
    names_sha = verify_tests(events.read_bytes(), expected, [TEST_FILE])
    test_starts = [row["test"] for row in map(json.loads, events.read_text().splitlines()) if row["type"] == "testStart"]
    selected = [test for test in test_starts if test["name"] in names]
    require(len(selected) == len(expected) and all(test["url"] == (package / TEST_FILE).as_uri() for test in selected),
            "selected test source is outside the pinned checkout")
    reports = sorted(coverage.rglob("*.vm.json"))
    require([report.relative_to(coverage).as_posix() for report in reports] == [f"{TEST_FILE}.vm.json"],
            "wrong native coverage report inventory")
    return {"tests": len(expected), "namesSHA256": names_sha, "eventsSHA256": digest(events.read_bytes()),
            "coverageSHA256": digest(reports[0].read_bytes())}, reports[0].read_bytes()


def split_device(dart, package, env, evidence, scope):
    workspace = package.parents[1] / ".tmp"
    workspace.mkdir(exist_ok=True)
    require(workspace.resolve(strict=True) == workspace and not list(workspace.iterdir()), "unexpected test scratch")
    with split_device_fixture(workspace) as fixture:
        before = mount_identity(workspace, fixture)
        case = scope["splitDeviceTest"]
        result, raw = native_tests(dart, package, env | {SPLIT_ENV: str(fixture)}, evidence, "split-device", [case])
        after = mount_identity(workspace, fixture)
        require(before == after, "fixture identity changed")
        counts = scan_coverage([raw], {"snapshot_directory.dart"})["snapshot_directory.dart"]
        guard, rejection = scope["splitDevicePositions"]
        require(counts["hits"].get(guard, 0) > 0 and counts["branchHits"].get(guard) == 1
                and counts["hits"].get(rejection) == 1, "expected one real cross-device rejection")
        result.update(deviceIdentities=before, physicalHits={guard: counts["hits"][guard], rejection: 1},
                      physicalBranchHits={guard: 1})
    require(not fixture.exists() and not list(workspace.iterdir()), "split-device fixture remains")
    return result | {"ownedMountRemoved": True}


def require_checkout_package(package):
    config = package / ".dart_tool/package_config.json"
    packages = json.loads(config.read_bytes())["packages"]
    local = [item for item in packages if item["name"] == "luxo_client"]
    require(len(local) == 1 and local[0]["packageUri"] == "lib/", "wrong Dart package resolution")
    root = urlsplit(urljoin(config.as_uri(), local[0]["rootUri"]))
    require(root.scheme == "file" and not (root.netloc or root.query or root.fragment)
            and Path(unquote(root.path)).resolve(strict=True) == package, "Dart VM used another package")


def physical_hits(package, report, path, source_sha, points):
    relative = Path(path).relative_to("packages/dart")
    source = package / relative
    require(source.resolve(strict=True) == source and digest(source.read_bytes()) == source_sha,
            f"wrong physical POSIX source: {path}")
    lines = source.read_text(encoding="utf-8").splitlines()
    coverage = scan_coverage([report], {source.name})[source.name]["hits"]
    hits = {}
    for operation, point in points.items():
        line = point["line"]
        require(lines[line - 1].strip() == point["source"] and coverage.get(line, 0) > 0,
                f"native cleanup did not reach {operation}: {line}")
        hits[operation] = {"line": line, "count": coverage[line]}
    return {"sourcePath": path, "sourceSHA256": source_sha,
            "packageBoundToCheckout": True, "physicalHits": hits}


def descriptor_adoption(package, report, descriptor):
    require_checkout_package(package)
    return physical_hits(package, report, descriptor["sourcePath"], descriptor["candidateSourceSHA256"],
                         descriptor["adoptionPositions"])


def held_fd_adoption(package, report, held_fd):
    require_checkout_package(package)
    return {path: physical_hits(package, report, path, held_fd["sourceBytes"][path]["candidate"], points)
            for path, points in held_fd["physicalPositions"].items()}


def main():
    system = platform.system()
    architecture = platform.machine()
    require((system, architecture) in {("Darwin", "arm64"), ("Linux", "x86_64")}
            and os.geteuid() != 0, "expected a native unprivileged POSIX runner")
    if system == "Linux":
        require(platform.freedesktop_os_release().get("VERSION_ID") == "24.04", "expected Ubuntu 24.04")
    checkout, evidence, runtime = hosted_paths()
    evidence.mkdir()
    runtime.mkdir()
    env = dict(os.environ, TMPDIR=str(runtime), TEMP=str(runtime), TMP=str(runtime), PUB_CACHE=str(runtime / "pub-cache"))
    git = ["git", "--no-replace-objects", "-C", str(checkout)]
    package = checkout / "packages/dart"
    dart_tool = package / ".dart_tool"
    manifest = json.loads((INPUTS / "manifest.json").read_bytes())
    scope = manifest["posix"][system]
    try:
        index, lock = bind_checkout(checkout, runtime, git, env, manifest)
        source_bytes(checkout, manifest)
        dart = Path(shutil.which("dart") or "").resolve()
        require(dart.is_file(), "Dart SDK executable not found")
        sdk = execute([str(dart), "--version"], package, env)
        revision = (dart.parent.parent / "revision").read_text().strip()
        require(sdk.startswith(f"Dart SDK version: {manifest['sdkVersion']} (stable) ")
                and sdk.endswith(f'on "{scope["dartABI"]}"') and revision == manifest["sdkRevision"],
                "unexpected Dart ABI, version or revision")
        shutil.copyfile(lock, package / "pubspec.lock")
        record([dart, "pub", "get", "--enforce-lockfile"], package, env, evidence, "locked-pub-get", 180)
        require(digest((package / "pubspec.lock").read_bytes()) == manifest["lockSHA256"], "Dart lock changed")
        record([dart, "analyze", "--fatal-infos"], package, env, evidence, "analyze", 180)
        tests, release_raw = native_tests(dart, package, env, evidence, "posix-release", scope["names"])
        require(tests["namesSHA256"] == scope["namesSHA256"], "test names differ from the source manifest")
        descriptor = manifest["posixDescriptor"]
        adoption = {"release": descriptor_adoption(package, release_raw, descriptor)}
        held_fd = manifest["posixHeldFd"]
        held_fd_hits = {"release": held_fd_adoption(package, release_raw, held_fd)}
        if system == "Darwin":
            repeat = descriptor["darwinRepeatedClose"]
            require(repeat["name"] in scope["names"] and digest((package / TEST_FILE).read_bytes()) == repeat["sourceSHA256"],
                    "wrong Darwin repeated-close fixture")
            repeated, repeated_raw = native_tests(dart, package, env, evidence, "posix-repeated-close", [repeat["name"]])
            adoption["darwinRepeatedClose"] = repeated | descriptor_adoption(package, repeated_raw, descriptor)
            held_fd_hits["darwinRepeatedClose"] = held_fd_adoption(package, repeated_raw, held_fd)
        split = split_device(dart, package, env, evidence, scope) if system == "Linux" else None
        source_bytes(checkout, manifest)
        require(execute(git + ["write-tree"], checkout, env) == index
                and not execute(git + ["diff", "--name-only"], checkout, env), "checkout changed while verifying")
        fixture = checkout / ".tmp"
        require(not fixture.exists() or (fixture.resolve() == fixture and not list(fixture.iterdir())),
                "test scratch contains leftovers")
    finally:
        try:
            if dart_tool.exists() or dart_tool.is_symlink():
                require(dart_tool.resolve() == dart_tool, "unexpected Dart cache path")
                shutil.rmtree(dart_tool)
        finally:
            shutil.rmtree(runtime)

    result = {"checkout": manifest["checkout"], "index": index, "dartTree": manifest["dartTree"],
              "canonicalCandidate": manifest["canonicalCandidate"], "sdkRevision": revision, "sdk": sdk,
              "platform": platform.platform(), "run": os.environ["GITHUB_RUN_ID"],
              "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "diagnostic": os.environ["GITHUB_SHA"],
              "manifestSHA256": digest((INPUTS / "manifest.json").read_bytes()), "posix": tests,
              "splitDevice": split, "posixDescriptorAdoption": adoption,
              "posixHeldFdAdoption": held_fd_hits, "priorC2Native": manifest["priorC2Native"],
              "priorWindowsFixedNative": manifest["priorWindowsFixedNative"], "priorC3Native": manifest["priorC3Native"],
              "skipped": 0, "temporaryCacheRemoved": not runtime.exists() and not dart_tool.exists()}
    require(result["temporaryCacheRemoved"], "native cache cleanup failed")
    (evidence / "receipt.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(result), flush=True)


def interrupted(_signum, _frame):
    raise KeyboardInterrupt("native POSIX qualification interrupted")


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupted)
    main()
