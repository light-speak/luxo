"""Replay the original cross-device snapshot regression on hosted Linux."""

import argparse
from base64 import b64decode
import json
import os
from pathlib import Path
import platform
import runpy
import shutil
import signal
import tempfile


base = runpy.run_path(str(Path(__file__).with_name("qualify.py")))
require = base["require"]
git = base["git"]
digest = base["digest"]
PARENT = "fdb12699f56ec69494534e9b51a3afcb0e9f42b5"
SCRIPT = base["FIXTURE"] + "/qualify_linux.py"
CASE = base["SPLIT_DEVICE"]
TEST = "test/selection_build_test.dart"
SOURCE = "package:luxo_client/src/builder/snapshot_directory.dart"


def assets(repo, offline):
    head = git(repo, "rev-parse", "HEAD").decode().strip()
    if offline:
        require(head == PARENT, "offline staging requires the pinned diagnostic parent")
    else:
        parents = git(repo, "rev-list", "--parents", "-n", "1", "HEAD").decode().split()
        require(os.environ.get("GITHUB_EVENT_NAME") == "push" and
                os.environ.get("GITHUB_REF") == base["BRANCH"] and
                os.environ.get("GITHUB_SHA") == head and parents == [head, PARENT],
                "expected one Linux diagnostic append to the pinned parent")
        paths = git(repo, "diff", "--no-renames", "--name-status", PARENT, head, "--").decode().splitlines()
        require(set(paths) == {f"M\t{base['WORKFLOW']}", f"A\t{SCRIPT}"}, "unexpected Linux diagnostic scope")
        for path in (base["WORKFLOW"], SCRIPT, base["FIXTURE"] + "/qualify.py"):
            require((repo / path).read_bytes() == git(repo, "show", f"{head}:{path}"), f"checkout differs: {path}")
    product = base["FIXTURE"] + "/"
    encoded = git(repo, "show", f"{head}:{product}product.patch.b64")
    lock = git(repo, "show", f"{head}:{product}pubspec.lock")
    return head, b64decode(b"".join(encoded.split()), validate=True), lock


def validate_identity(identity, uid):
    project, scratch = identity
    require(project[0] != scratch[0] and project[2] == scratch[2] == uid and
            project[3] & 0o7777 == 0o700 and scratch[3] & 0o7777 == 0o770,
            "expected a private project and a distinct non-sticky shared scratch owned by the runner")


def verify_test_source(report, package):
    base["verify_report"](report, (CASE,))
    rows = [json.loads(line) for line in report.read_text(encoding="utf-8").splitlines()]
    suites = [row["suite"] for row in rows if row["type"] == "suite"]
    tests = [row["test"] for row in rows if row["type"] == "testStart" and row["test"]["name"] == CASE]
    require(len(suites) == 1 and suites[0]["path"] == TEST and suites[0]["platform"] == "vm" and
            len(tests) == 1 and tests[0]["suiteID"] == suites[0]["id"] and
            tests[0]["metadata"]["skip"] is False and tests[0]["url"] == (package / TEST).as_uri(),
            "unexpected source or platform for the split-device regression")


def verify_raw(raw):
    reports = list(raw.rglob("*.vm.json"))
    require(len(reports) == 1 and reports[0].name == "selection_build_test.dart.vm.json",
            "expected exactly one raw coverage report for the split-device regression")
    rows = json.loads(reports[0].read_bytes())["coverage"]
    entries = [row for row in rows if row["source"] == SOURCE]
    require(len(entries) == 1, "expected one exact product source in raw coverage")
    counts = {}
    for kind in ("hits", "branchHits"):
        values = entries[0][kind]
        positions = values[::2]
        require(len(values) % 2 == 0 and len(set(positions)) == len(positions), f"malformed {kind} positions")
        counts[kind] = dict(zip(positions, values[1::2]))
    condition = counts["hits"].get(50, 0)
    branch = counts["branchHits"].get(50, 0)
    rejection = counts["hits"].get(51, 0)
    require(condition > 0 and branch == 1 and rejection == 1, "expected one physical different-device rejection")
    return dict(conditionLine=50, conditionHits=condition, differentDeviceBranchHits=branch,
                rejectionLine=51, rejectionHits=rejection)


def qualify(package, scratch, output, receipt):
    require(platform.system() == "Linux" and platform.machine() == "x86_64" and
            platform.freedesktop_os_release().get("VERSION_ID") == "24.04" and
            os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted", "expected hosted Ubuntu 24.04 x64")
    dart, version = base["verify_sdk"]()
    receipt.update(sdk=version, sdkRevision=base["DART_REVISION"], platform=platform.platform(),
                   runnerImage=os.environ.get("ImageOS"), runnerImageVersion=os.environ.get("ImageVersion"))
    temp = scratch / "temp"
    temp.mkdir()
    env = dict(os.environ, PUB_CACHE=str(scratch / "pub-cache"), TMP=str(temp), TEMP=str(temp), TMPDIR=str(temp))
    base["record_command"]([dart, "pub", "get", "--enforce-lockfile"], package, env, output, "locked-pub-get", 300)
    lock = package / "pubspec.lock"
    require(digest(lock.read_bytes()) == base["LOCK_SHA"], "Dart dependency resolution altered the lock")
    workspace = package.parents[1] / ".tmp"
    workspace.mkdir()
    with base["split_device_fixture"](workspace) as fixture:
        before = base["split_device_identity"](workspace, fixture)
        validate_identity(before, os.geteuid())
        receipt["beforeIdentity"] = before
        gate = base["run_gate"](dart, package, output, env | {base["FIXTURE_ENV"]: str(fixture)},
                                "split-device", (CASE,), {"snapshot_directory.dart": (51,)},
                                {"snapshot_directory.dart": (50,)})
        verify_test_source(output / "split-device.stdout", package)
        receipt["physicalPositions"] = verify_raw(output / "raw-split-device-coverage")
        after = base["split_device_identity"](workspace, fixture)
        receipt["afterIdentity"] = after
        require(after == before, "split-device fixture identity changed")
    require(not fixture.exists() and not list(workspace.iterdir()), "owned fixture or test scratch was left behind")
    after_lock = digest(lock.read_bytes())
    require(after_lock == base["LOCK_SHA"], "Dart regression altered the lock")
    for name, expected in base["PRODUCT_FILES"].items():
        require(digest((package.parents[1] / name).read_bytes()) == expected, f"regression altered product input: {name}")
    (output / "pubspec.lock").write_bytes(lock.read_bytes())
    receipt.update(suite=gate, resolvedLockSHA256=after_lock, ownedMountRemoved=True)


def interrupted(_signum, _frame):
    raise KeyboardInterrupt("Linux snapshot qualification interrupted")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-only", action="store_true")
    parser.add_argument("--repo", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    parser.add_argument("--base-repo", type=Path, default=os.environ.get("PINNED_DART_BASE_REPO"))
    args = parser.parse_args()
    require(args.repo and args.base_repo, "explicit diagnostic and base checkout required")
    repo = args.repo.resolve(strict=True)
    root = repo / ".tmp"
    root.mkdir(exist_ok=True)
    require(root == root.resolve(strict=True), "expected a real project .tmp directory")
    output = root / "dart-snapshot-5fc-evidence"
    if not args.verify_only:
        output.mkdir()
    receipt = dict(productBase=base["BASE"], baseTree=base["BASE_TREE"], productTree=base["TREE"],
                   dartTree=base["DART_TREE"], sourceSHA256=base["PRODUCT_FILES"], patchSHA256=base["PATCH_SHA"],
                   lockSHA256=base["LOCK_SHA"], diagnosticParent=PARENT, test=CASE,
                   run=os.environ.get("GITHUB_RUN_ID"), attempt=os.environ.get("GITHUB_RUN_ATTEMPT"))
    scratch = None
    signal.signal(signal.SIGTERM, interrupted)
    try:
        head, patch, lock = assets(repo, args.verify_only)
        receipt["diagnosticHead"] = head
        scratch = Path(tempfile.mkdtemp(prefix="dart-linux-split-", dir=root))
        package = base["stage"](args.base_repo, scratch, patch, lock)
        if not args.verify_only:
            qualify(package, scratch, output, receipt)
        receipt["status"] = "static-only" if args.verify_only else "passed"
    except BaseException as error:
        receipt.update(status="failed", failure=str(error))
        raise
    finally:
        try:
            if scratch is not None:
                # Never descend into a retained fixture that may still be mounted.
                fixtures = list((scratch / "source/.tmp").glob("dart-split-device-*"))
                require(not fixtures, "owned fixture retained for hosted runner teardown")
                shutil.rmtree(scratch)
                receipt["scratchRemoved"] = not scratch.exists()
        except BaseException as error:
            receipt.update(status="failed", cleanupFailure=str(error))
            raise
        finally:
            if not args.verify_only:
                receipt["evidenceSHA256"] = {
                    path.relative_to(output).as_posix(): digest(path.read_bytes()) for path in sorted(output.rglob("*"))
                    if path.is_file()
                }
                data = (json.dumps(receipt, indent=2) + "\n").encode()
                (output / "receipt.json").write_bytes(data)
                (output / "receipt.sha256").write_text(digest(data) + "  receipt.json\n", encoding="ascii")
    print(json.dumps(receipt, indent=2))


if __name__ == "__main__":
    main()
