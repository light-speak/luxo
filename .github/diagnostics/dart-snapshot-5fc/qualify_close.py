"""Verify the exact POSIX close-only change and real Linux split-device retry."""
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
from zipfile import ZipFile

here = Path(__file__).resolve().parent
base = runpy.run_path(str(here / "qualify.py"))
linux = runpy.run_path(str(here / "qualify_linux.py"))
require, git, digest = (base[key] for key in ("require", "git", "digest"))
PARENT = "99991273dd214b9b4b59a7a377409214533e9ea9"
BASE = "1c5d134313eb028b16e212b09fb36e5e13bf22fc"
BASE_TREE = "e2128b06102eb308112706b45345e7a3600e5426"
BEFORE = "96b5c5a7e3c2bba4b1db2859099d43badbf0c72f"
TREE = "4ed199f4579a48918105a223999c525b5e24589e"
DART_TREE = "a0ba9ecab63ee9e3228dbad487a060d8d5d18bec"
PATCH_SHA = "157c8c3d21bc48d6b2324b1cb5cb2ea14401f51d516e467b928c85cb251570c5"
CHANGES = {
    "packages/dart/lib/src/builder/snapshot_posix.dart": "1b2a1fd8e2762e573be50e1775b04149d49cc0d80cebb6255ec1cb74fa854256",
    "packages/dart/test/selection_build_test.dart": "6a2f9535472c53756818884c6db5c74ec810998ba20b83eef11f8021c1974c0d",
}
SOURCES = base["PRODUCT_FILES"] | CHANGES
CLOSE = "POSIX close retires nested files and preserves a staged link target"
GUARDS = base["COMMON"] + (
    base["COMPONENT"],
    "trusted project retains a shared scratch workspace",
    "shared scratch restores retirement after an ordinary permission error",
    "snapshot rejects a project and scratch without a trusted anchor",
)
CLOSE_LINES = {"snapshot_posix.dart": (289, 431, 440, 443)}
SPLIT = base["SPLIT_DEVICE"]
OWNED_PATHS = ("qualify_close.py", "posix-close.patch.b64")


def assets(repo, offline):
    head = git(repo, "rev-parse", "HEAD").decode().strip()
    if offline:
        require(head == PARENT, "offline staging requires the published diagnostic parent")
    else:
        parents = git(repo, "rev-list", "--parents", "-n", "1", "HEAD").decode().split()
        require(os.environ.get("GITHUB_EVENT_NAME") == "push" and
                os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
                os.environ.get("GITHUB_REF") == base["BRANCH"] and os.environ.get("GITHUB_SHA") == head
                and parents == [head, PARENT], "expected one diagnostic append")
        changed = set(git(repo, "diff", "--no-renames", "--name-status", PARENT, head, "--").decode().splitlines())
        expected = {f"M\t{base['WORKFLOW']}"} | {f"A\t{base['FIXTURE']}/{name}" for name in OWNED_PATHS}
        require(changed == expected, "unexpected POSIX diagnostic scope")
    folder = repo / base["FIXTURE"]
    if not offline:
        paths = [base["WORKFLOW"]] + [f"{base['FIXTURE']}/{name}" for name in
                 (*OWNED_PATHS, "qualify.py", "qualify_linux.py", "product.patch.b64", "pubspec.lock")]
        for relative in paths:
            require((repo / relative).read_bytes() == git(repo, "show", f"{head}:{relative}"),
                    f"checkout differs: {relative}")
    patch = b64decode(b"".join((folder / "product.patch.b64").read_bytes().split()), validate=True)
    change = b64decode(b"".join((folder / "posix-close.patch.b64").read_bytes().split()), validate=True)
    return head, patch, change, (folder / "pubspec.lock").read_bytes()


def stage(repo, scratch, patch, change, lock):
    require(git(repo, "rev-parse", "HEAD", "HEAD^{tree}").decode().splitlines() == [BASE, BASE_TREE],
            "wrong pinned product base or tree")
    require(digest(patch) == base["PATCH_SHA"] and digest(change) == PATCH_SHA and
            digest(lock) == base["LOCK_SHA"], "wrong patch or locked Dart dependency digest")
    index = scratch / "candidate.index"
    git(repo, "read-tree", BASE, index=index)
    for data, name, expected, dart in (
        (patch, "product.patch", BEFORE, base["DART_TREE"]),
        (change, "close.patch", TREE, DART_TREE),
    ):
        path = scratch / name
        path.write_bytes(data)
        git(repo, "apply", "--cached", "--check", "--binary", str(path), index=index)
        git(repo, "apply", "--cached", "--binary", str(path), index=index)
        require(git(repo, "write-tree", index=index).decode().strip() == expected, f"{name} tree differs")
        require(git(repo, "rev-parse", f"{expected}:packages/dart").decode().strip() == dart,
                f"{name} Dart tree differs")
    require(set(git(repo, "diff", "--name-only", BEFORE, TREE, "--").decode().splitlines()) == CHANGES.keys(),
            "unexpected POSIX product change")
    require(set(git(repo, "diff", "--name-only", BASE_TREE, TREE, "--").decode().splitlines()) == SOURCES.keys(),
            "unexpected cumulative product paths")
    archive = scratch / "source.zip"
    git(repo, "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=zip",
        f"--output={archive}", TREE, "VERSION", "packages/dart", ".github/workflows/dart-release-windows.yml")
    source = scratch / "source"
    with ZipFile(archive) as bundle:
        require(set(bundle.namelist()).issuperset(SOURCES), "product archive missing source")
        bundle.extractall(source)
    package = source / "packages/dart"
    require(digest((package / "pubspec.yaml").read_bytes()) == base["PUBSPEC_SHA"], "Dart manifest differs")
    (package / "pubspec.lock").write_bytes(lock)
    verify_inputs(package)
    return package


def verify_inputs(package):
    for name, expected in SOURCES.items():
        require(digest((package.parents[1] / name).read_bytes()) == expected, f"product source differs: {name}")
    require(digest((package / "pubspec.yaml").read_bytes()) == base["PUBSPEC_SHA"], "Dart manifest differs")
    require(digest((package / "pubspec.lock").read_bytes()) == base["LOCK_SHA"], "Dart lock differs")


def verify_close_coverage(raw):
    reports = list(raw.rglob("*.vm.json"))
    require(len(reports) == 1 and reports[0].name == "selection_build_test.dart.vm.json",
            "expected one POSIX close VM report")
    entries = [row for row in json.loads(reports[0].read_bytes())["coverage"]
               if row["source"] == "package:luxo_client/src/builder/snapshot_posix.dart"]
    require(len(entries) == 1, "expected exact POSIX source URI")
    values = entries[0]["hits"]
    counts = dict(zip(values[::2], values[1::2]))
    require(len(values) == 2 * len(counts), "invalid POSIX source positions")
    hits = {line: counts.get(line, 0) for line in CLOSE_LINES["snapshot_posix.dart"]}
    require(all(hits.values()), "untested POSIX close path")
    return hits


def qualify(package, scratch, output, receipt):
    require(platform.system() == "Linux" and platform.machine() == "x86_64"
            and platform.freedesktop_os_release().get("VERSION_ID") == "24.04"
            and os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.geteuid() != 0,
            "expected unprivileged hosted Ubuntu 24.04 x64")
    dart, version = base["verify_sdk"]()
    receipt.update(sdk=version, sdkRevision=base["DART_REVISION"], platform=platform.platform(),
                   runnerImage=os.environ.get("ImageOS"), runnerImageVersion=os.environ.get("ImageVersion"))
    temp = scratch / "temp"
    temp.mkdir()
    env = dict(os.environ, PUB_CACHE=str(scratch / "pub-cache"), TMP=str(temp), TEMP=str(temp), TMPDIR=str(temp))
    base["record_command"]([dart, "pub", "get", "--enforce-lockfile"], package, env, output, "locked-pub-get", 300)
    verify_inputs(package)
    gate = base["run_gate"]
    receipt["close"] = gate(dart, package, output, env, "posix-close", (CLOSE,), CLOSE_LINES, {})
    receipt["closePositions"] = verify_close_coverage(output / "raw-posix-close-coverage")
    receipt["guards"] = gate(dart, package, output, env, "posix-guards", GUARDS, {}, {})
    workspace = package.parents[1] / ".tmp"
    workspace.mkdir(exist_ok=True)
    require(not list(workspace.iterdir()), "ordinary tests left test workspace entries")
    with base["split_device_fixture"](workspace) as fixture:
        before = base["split_device_identity"](workspace, fixture)
        linux["validate_identity"](before, os.geteuid())
        receipt["beforeIdentity"] = before
        receipt["split"] = gate(dart, package, output, env | {base["FIXTURE_ENV"]: str(fixture)},
                                "split-device", (SPLIT,), {"snapshot_directory.dart": (51,)},
                                {"snapshot_directory.dart": (50,)})
        linux["verify_test_source"](output / "split-device.stdout", package)
        receipt["splitPositions"] = linux["verify_raw"](output / "raw-split-device-coverage")
        after = base["split_device_identity"](workspace, fixture)
        require(before == after, "split-device fixture identity changed")
        receipt["afterIdentity"] = after
    require(not fixture.exists() and not list(workspace.iterdir()), "owned split-device fixture or scratch remains")
    verify_inputs(package)
    (output / "pubspec.lock").write_bytes((package / "pubspec.lock").read_bytes())
    receipt["ownedMountRemoved"] = True


def interrupted(_signum, _frame):
    raise KeyboardInterrupt("POSIX close qualification interrupted")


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
    require(root == root.resolve(strict=True), "expected real project .tmp")
    output = root / "dart-snapshot-5fc-evidence"
    if not args.verify_only:
        output.mkdir()
    receipt = dict(productBase=BASE, baseTree=BASE_TREE, beforeTree=BEFORE, beforeDartTree=base["DART_TREE"],
                   productTree=TREE, dartTree=DART_TREE, sourceSHA256=SOURCES, patchSHA256=PATCH_SHA,
                   basePatchSHA256=base["PATCH_SHA"], lockSHA256=base["LOCK_SHA"], diagnosticParent=PARENT,
                   run=os.environ.get("GITHUB_RUN_ID"), attempt=os.environ.get("GITHUB_RUN_ATTEMPT"),
                   scope="This tree narrowly qualifies Linux POSIX close and its adjacent guard/split cases.",
                   priorLinux={"run": 46189418742, "artifact": 15280647717,
                               "archiveSHA256": "edf97fe83f506bef5065d07ca2eee4f2acf7f065e4e18abe55c0f3714126b6ac"})
    scratch = None
    signal.signal(signal.SIGTERM, interrupted)
    try:
        head, patch, change, lock = assets(repo, args.verify_only)
        receipt["diagnosticHead"] = head
        scratch = Path(tempfile.mkdtemp(prefix="dart-posix-close-", dir=root))
        package = stage(args.base_repo, scratch, patch, change, lock)
        if not args.verify_only:
            qualify(package, scratch, output, receipt)
        receipt["status"] = "static-only" if args.verify_only else "passed"
    except BaseException as error:
        receipt.update(status="failed", failure=str(error))
        raise
    finally:
        try:
            if scratch is not None:
                # Never walk a retained mount after an unmount error.
                fixtures = list((scratch / "source/.tmp").glob("dart-split-device-*"))
                require(not fixtures, "owned fixture retained for hosted runner teardown")
                shutil.rmtree(scratch)
                receipt["scratchRemoved"] = not scratch.exists()
        except BaseException as error:
            receipt.update(status="failed", cleanupFailure=str(error))
            raise
        finally:
            if not args.verify_only:
                receipt["evidenceSHA256"] = {path.relative_to(output).as_posix(): digest(path.read_bytes())
                                             for path in sorted(output.rglob("*")) if path.is_file()}
                data = (json.dumps(receipt, indent=2) + "\n").encode()
                (output / "receipt.json").write_bytes(data)
                (output / "receipt.sha256").write_text(digest(data) + "  receipt.json\n", encoding="ascii")
    print(json.dumps(receipt, indent=2))


if __name__ == "__main__":
    main()
