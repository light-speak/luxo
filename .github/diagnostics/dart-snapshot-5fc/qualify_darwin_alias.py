"""Run the exact E hard-linked case-alias test on native hosted macOS ARM64."""

import argparse
import json
import os
from pathlib import Path
import platform
import runpy
import signal
import stat
import tempfile

here = Path(__file__).resolve().parent
e = runpy.run_path(str(here / "qualify_e.py"))
base = e["base"]
require, git, digest = (e[key] for key in ("require", "git", "digest"))
PARENT = "9fd758604a2e61bda08829d19e71ba6dd5673504"
BRANCH = "refs/heads/diagnostics/dart-snapshot-e-darwin-alias"
WORKFLOW = ".github/workflows/dart-snapshot-e-darwin-alias.yml"
SCRIPT = f"{base['FIXTURE']}/qualify_darwin_alias.py"
TEST_FILE = "test/selection_build_test.dart"
TEST_NAME = "snapshot refresh preserves an ambiguous hard-linked alias"
TOPOLOGY = "package:luxo_client/src/builder/snapshot_topology.dart"


def assets(repo, offline):
    head = git(repo, "rev-parse", "HEAD").decode().strip()
    if offline:
        require(head == PARENT, "offline staging requires the exact diagnostic parent")
    else:
        require(git(repo, "rev-list", "--parents", "-n", "1", head).decode().split() == [head, PARENT]
                and os.environ.get("GITHUB_EVENT_NAME") == "push"
                and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
                and os.environ.get("GITHUB_REF") == BRANCH and os.environ.get("GITHUB_SHA") == head,
                "expected the exact next hosted Darwin diagnostic commit")
        changes = set(git(repo, "diff", "--no-renames", "--name-status", PARENT, head).decode().splitlines())
        require(changes == {f"A\t{WORKFLOW}", f"A\t{SCRIPT}"}, "unexpected Darwin diagnostic scope")
        for name in (WORKFLOW, SCRIPT, *(f"{base['FIXTURE']}/{item}" for item in
                      ("qualify.py", "qualify_e.py", "qualify_linux.py", "e-product.patch.b64", "pubspec.lock"))):
            require((repo / name).read_bytes() == git(repo, "show", f"{head}:{name}"), f"checkout differs: {name}")
    folder = repo / base["FIXTURE"]
    lock = (folder / "pubspec.lock").read_bytes()
    patch = e["b64decode"](b"".join((folder / "e-product.patch.b64").read_bytes().split()), validate=True)
    require(digest(lock) == base["LOCK_SHA"] and digest(patch) == e["patch_sha"], "pinned Dart inputs changed")
    return head, lock, patch


def fixture_volume(root):
    root.mkdir()
    require(root == root.resolve(strict=True) and root.stat().st_uid == os.geteuid(),
            "expected the case-alias fixture parent to be locally owned")
    with tempfile.TemporaryDirectory(prefix="alias-probe-", dir=root) as owned:
        probe = Path(owned)
        original, alias, link = (probe / name for name in ("Shape", "shape", "other"))
        original.write_bytes(b"owned case-alias fixture")
        identity = original.lstat()
        require(stat.S_ISREG(identity.st_mode) and identity.st_dev == root.stat().st_dev
                and identity.st_uid == os.geteuid() and identity.st_nlink == 1
                and os.path.samestat(alias.lstat(), identity) and {file.name for file in probe.iterdir()} == {"Shape"},
                "fixture directory does not resolve the alternate spelling to the same single owned file")
        os.link(original, link)
        first, other = original.lstat(), link.lstat()
        require(os.path.samestat(first, other) and first.st_nlink == other.st_nlink == 2
                and {file.name for file in probe.iterdir()} == {"Shape", "other"},
                "fixture volume did not create a second native hard link")
    require(not probe.exists(), "case-alias probe directory remains")
    return {"device": identity.st_dev, "uid": identity.st_uid, "caseAliasSameInode": True,
            "hardLinkSameInode": True, "hardLinkCount": first.st_nlink, "probeRemoved": True}


def verify_case(report):
    suites, events = e["report_tests"](report)
    require(list(suites.values()) == [(TEST_FILE, "vm")]
            and events == [(TEST_FILE, TEST_NAME, "success", False)],
            "expected exactly the hard-linked alias test to execute successfully without skips")


def qualify(package, scratch, output, receipt):
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted"
            and os.environ.get("RUNNER_ARCH") == "ARM64" and platform.system() == "Darwin"
            and platform.machine() == "arm64" and platform.mac_ver()[0].split(".")[0] == "26",
            "expected hosted native macOS 26 ARM64")
    require(os.environ.get("EXPECTED_DART_ABI") == "macos_arm64", "expected the macOS ARM64 SDK")
    dart, version = base["verify_sdk"]()
    receipt.update(platform=platform.platform(), sdk=version, sdkRevision=base["DART_REVISION"],
                   runnerImage=os.environ.get("ImageOS"), runnerImageVersion=os.environ.get("ImageVersion"))
    fixtures = package.parents[1] / ".tmp"
    receipt["fixtureVolume"] = fixture_volume(fixtures)
    temp = scratch / "temp"
    temp.mkdir()
    env = dict(os.environ, PUB_CACHE=str(scratch / "pub-cache"), TMP=str(temp), TEMP=str(temp), TMPDIR=str(temp))
    record = base["record_command"]
    record([dart, "pub", "get", "--enforce-lockfile"], package, env, output, "locked-pub-get", 5 * 60)
    raw = output / "raw-coverage"
    try:
        report = record([dart, "test", "--concurrency=1", "--reporter=json", "--branch-coverage",
                         f"--coverage={raw}", TEST_FILE, "--name", f"^{TEST_NAME}$"],
                        package, env, output, "hard-linked-alias", 5 * 60)
        verify_case(report)
        raw_files = list(raw.rglob("*.vm.json"))
        require(len(raw_files) == 1 and raw_files[0].name == "selection_build_test.dart.vm.json",
                "expected one exact selection VM coverage report")
        coverage = e["exact_source"](raw_files[0], TOPOLOGY)
        require(coverage["hits"].get(341, 0) > 0 and coverage["branchHits"].get(341, 0) > 0
                and coverage["hits"].get(355, 0) > 0, "ambiguous alias rejection was not physically observed")
        receipt.update(test=TEST_NAME, executed=1, skipped=0,
                       ambiguousAliasBranchHits=coverage["branchHits"][341],
                       unmanagedShapeThrowHits=coverage["hits"][355])
    finally:
        receipt["fixtureEntriesAfterTest"] = sorted(path.name for path in fixtures.iterdir())
    require(not receipt["fixtureEntriesAfterTest"], "Dart selection fixture directory retained entries")
    (output / "pubspec.lock").write_bytes((package / "pubspec.lock").read_bytes())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-only", action="store_true")
    parser.add_argument("--repo", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    parser.add_argument("--base-repo", type=Path, default=os.environ.get("PINNED_DART_BASE_REPO"))
    args = parser.parse_args()
    require(args.repo and args.base_repo, "explicit diagnostic and pinned base checkouts required")
    repo = args.repo.resolve(strict=True)
    root = repo / ".tmp"
    root.mkdir(exist_ok=True)
    require(root == root.resolve(strict=True), "expected real project .tmp")
    output = root / "dart-snapshot-e-darwin-alias-evidence"
    if not args.verify_only:
        output.mkdir()
    receipt = dict(productBase=e["product_base"], productTree=e["product_tree"], dartTree=e["dart_tree"],
                   patchSHA256=e["patch_sha"], lockSHA256=base["LOCK_SHA"], diagnosticParent=PARENT,
                   run=os.environ.get("GITHUB_RUN_ID"), attempt=os.environ.get("GITHUB_RUN_ATTEMPT"))
    signal.signal(signal.SIGTERM, e["interrupted"])
    try:
        head, lock, patch = assets(repo, args.verify_only)
        receipt["diagnosticHead"] = head
        with tempfile.TemporaryDirectory(prefix="dart-e-darwin-alias-", dir=root) as owned:
            scratch = Path(owned)
            package, hashes = e["stage"](args.base_repo.resolve(strict=True), scratch, patch, lock)
            receipt["trackedFiles"] = len(hashes)
            receipt["trackedSourceSHA256"] = digest(json.dumps(hashes, sort_keys=True).encode())
            receipt["testSourceSHA256"] = digest((package / TEST_FILE).read_bytes())
            if not args.verify_only:
                try:
                    qualify(package, scratch, output, receipt)
                finally:
                    e["verify_inputs"](package.parents[1], hashes)
        receipt["scratchRemoved"] = not scratch.exists()
        require(receipt["scratchRemoved"], "owned Dart diagnostic scratch remains")
        receipt["status"] = "static-only" if args.verify_only else "passed"
    except BaseException as error:
        receipt.update(status="failed", failure=str(error))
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
