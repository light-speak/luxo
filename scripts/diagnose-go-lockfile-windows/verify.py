"""Bind the current LockFile.Save tree and verify it on native hosted runners."""
from base64 import b64decode
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import subprocess
import sys
from tempfile import TemporaryDirectory

BASE = "773c6f8be0727663fa0119d072b3a0aa38b2b250"
BASE_TREE = "be1af85fefce7df4d824fa41595b4c27fece72e3"
BASE_MERGED_UTC = "2026-11-28T21:20:58Z"
TREE = "8bd44f813ffdba2f3494941a0374950bd4f023e0"
PATCH_SHA = "24c0b71d7504220702c4aa73fe89fe697a34060b799080f0b1c4f11b7f65334c"
BRANCH = "refs/heads/diagnostics/atomic-lockfile-windows"
IMPORT = "github.com/light-speak/luxo/"
PACKAGES = ("internal/filepublish", "pkg/lockfile")
CHANGED_DESTINATION_TESTS = {
    "TestReplaceExistingRejectsChangedDestination",
    "TestReplaceExistingRejectsChangedDestination/removed",
    "TestReplaceExistingRejectsChangedDestination/replaced",
}
COMMON_LOCKFILE_TESTS = {
    "TestLoadNonExistent",
    "TestLoadUnreadable",
    "TestSavePublishesNewAndReplacementLocks",
    "TestSavePreservesDirectoryTarget",
    "TestSavePreservesReadOnlyLock",
}
REQUIRED_TESTS = {
    "linux": {
        PACKAGES[0]: CHANGED_DESTINATION_TESTS | {
            "TestReplacePreservesLinuxNamedACL",
            "TestReplacePreservesLinuxAbsentACLUnderInheritance",
            "TestLinuxReplaceRejectsUnwritableDirectory",
            "TestReplaceRejectsNonRegularUnixPath",
        },
        PACKAGES[1]: COMMON_LOCKFILE_TESTS | {
            "TestSaveShortWritePreservesPreviousLock",
            "TestSavePublishesReplacementWithoutTruncatingOpenLock",
            "TestSaveShortWriteCleansStaging",
        },
    },
    "windows": {
        PACKAGES[0]: CHANGED_DESTINATION_TESTS | {
            "TestReplacePreservesWindowsAccessDescriptor",
            "TestReplacePreservesWindowsAccessDescriptor/inherited",
            "TestReplacePreservesWindowsAccessDescriptor/protected",
            "TestReplacePreservesWindowsAccessDescriptor/managed-inheritance",
            "TestRegularFileWindowsAccessRetainsOwnerAndEnforcement",
            "TestWindowsLinkTargetInheritsVolumeForRootRelativePath",
            "TestWindowsOpenExistingRejectsNonRegularMetadata",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/first",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/existing",
            "TestWindowsStageRejectsFileHandleWithoutReadControl",
            "TestWindowsStagePreservesSourceWhenParentIsMissing",
            "TestWindowsStageRejectsUnpreservedAccessMetadata",
            "TestWindowsStageRejectsUnpreservedAccessMetadata/restore-denied",
            "TestWindowsStageRejectsUnpreservedAccessMetadata/descriptor-mismatch",
            "TestWindowsReplacePreservesNativeSymlinkTargets",
            "TestWindowsReplacePreservesNativeSymlinkTargets/relative",
            "TestWindowsReplacePreservesNativeSymlinkTargets/absolute",
            "TestWindowsReplacePreservesNativeSymlinkCycleError",
        },
        PACKAGES[1]: COMMON_LOCKFILE_TESTS,
    },
}
COMMON_PUBLICATION_BLOCKS = ("116.4,117.1", "124.3,125.1", "127.3,128.1", "150.3,151.1")
REQUIRED_PUBLICATION_BLOCKS = {
    "linux": COMMON_PUBLICATION_BLOCKS + ("181.4,182.1",),
    "windows": COMMON_PUBLICATION_BLOCKS + (
        "204.3,205.1", "38.4,39.1", "66.3,67.1", "120.3,121.1", "186.3,187.17",
        "190.3,190.32", "193.2,193.45", "194.3,195.1", "201.3,202.1", "207.2,208.19",
    ),
}
REQUIRED_WINDOWS_ACCESS_BLOCKS = (
    "29.3,30.1", "49.3,50.1", "89.3,89.47", "90.4,91.1", "92.3,92.80", "100.3,101.1",
    "64.3,65.1", "109.4,110.1", "128.2,128.149",
)
MULTI_STATEMENT_BLOCKS = {("filepublish.go", "186.3,187.17"): 2, ("filepublish.go", "207.2,208.19"): 2}
PREVIOUS_WINDOWS_FOLLOWUP = {
    "run": 46194519121, "attempt": 1, "job": 141132587920, "artifact": 15282873008,
    "artifactSHA256": "16467c77b31007a2292bc64620d2557377f959ee1d6bdaffac2a0bb4f8267bce",
    "diagnostic": "ad387d26745e768c3fe30aaad1662c4e1fd39e1c",
    "tree": "d494b3a099dfc50f1d91b0cb033166e5a34e39d5",
}
PREVIOUS_DUAL_NATIVE = {
    "run": 46192923958, "attempt": 1, "diagnostic": "2e9937465d971accc045cdc41bd5a3f4101c8575",
    "tree": "8bd65fe2f1add03ac3d39f1041df7c48266bcfe8",
    "linux": {"artifact": 15282149188, "artifactSHA256": "830f6a90c5917eb01efc41e95ce72d20c5defeb1fa12735294013b0618420633"},
    "windows": {"artifact": 15282047853, "artifactSHA256": "b2ffc5c7514974578acb72371224f87decf3cdccd170db18e44bcbdda02b3975"},
}
PREVIOUS_WINDOWS = {
    "run": 46168105712, "attempt": 1, "artifact": 15272511277,
    "artifactSHA256": "60d21b0751fb265b1b8b59265012f3805a7fc6c5a72bcb2cee36a7908ad9a618",
    "base": "73ad84d4ae117a62e9bbe81203e784727753878f", "tree": "4c409abb9046b13fe162e198ce03f9054425eb23",
}
DARWIN = {"tree": "53189f131b03430e1608a0bb2455c17cba78d1ab",
          "go": "go1.27.4", "os": "darwin", "arch": "arm64", "race": True,
          "statementCoveragePercent": {"pkg/lockfile": 99.9, "internal/filepublish": 93.1}}


def require(condition, problem):
    if not condition:
        raise RuntimeError(problem)


def git(source, *args):
    return subprocess.check_output(
        ["git", "--no-replace-objects", "-C", source, *args]
    ).decode().strip()


def report_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def bind(source, scratch):
    require(git(source, "rev-parse", "HEAD", "HEAD^{tree}").splitlines() == [BASE, BASE_TREE], "wrong base SHA or tree")
    require(not git(source, "status", "--porcelain"), "source must start clean")
    data = b64decode(Path(__file__).with_name("product.patch.b64").read_text().strip(), validate=True)
    require(sha256(data).hexdigest() == PATCH_SHA, "patch digest differs")
    patch = scratch / "product.patch"
    patch.write_bytes(data)
    git(source, "config", "--local", "core.autocrlf", "false")
    git(source, "apply", "--cached", "--binary", patch)
    require(git(source, "write-tree") == TREE, "staged source differs")
    paths = git(source, "diff", "--cached", "--name-only").splitlines()
    git(source, "checkout-index", "--all", "--force")
    require(not git(source, "diff", "--name-only"), "working source differs")
    return {"base": BASE, "baseTree": BASE_TREE, "baseMergedUTC": BASE_MERGED_UTC,
            "tree": TREE, "patchSHA256": PATCH_SHA, "changedPaths": paths,
            "previousWindows": PREVIOUS_WINDOWS, "previousDualNative": PREVIOUS_DUAL_NATIVE,
            "previousWindowsFollowup": PREVIOUS_WINDOWS_FOLLOWUP,
            "localDarwinVerification": DARWIN}


def verify_results(raw, target):
    events = [json.loads(row) for row in raw.splitlines() if row.strip()]
    require(not any(event["Action"] == "fail" for event in events), "native results contain a failed test or package")
    summaries = {}
    for package, required in REQUIRED_TESTS[target].items():
        selected = [event for event in events if event.get("Package") == IMPORT + package]
        passed = {event["Test"] for event in selected if event["Action"] == "pass" and "Test" in event}
        skipped = {event["Test"] for event in selected if event["Action"] == "skip" and "Test" in event}
        require(required <= passed, f"{package} missing required tests: {sorted(required - passed)}")
        require(not required & skipped, f"{package} skipped required tests: {sorted(required & skipped)}")
        require(sum(event["Action"] == "pass" and "Test" not in event for event in selected) == 1,
                f"{package} missing unique package pass")
        summaries[package] = {"passed": len(passed), "required": sorted(required), "skipped": sorted(skipped)}
    return summaries


def verify_coverage(coverage, mode, target):
    lines = coverage.read_text(encoding="utf-8").splitlines()
    require(lines and lines[0] == "mode: " + mode, "coverage mode differs")
    for package in PACKAGES:
        prefix = IMPORT + package + "/"
        require(any(row.startswith(prefix) for row in lines[1:]), f"missing profile for {package}")
    required = REQUIRED_PUBLICATION_BLOCKS[target]
    verify_blocks(lines[1:], "filepublish.go", required)
    if target == "windows":
        verify_blocks(lines[1:], "access_windows.go", REQUIRED_WINDOWS_ACCESS_BLOCKS)
    return required


def verify_blocks(lines, filename, required):
    prefix = IMPORT + PACKAGES[0] + "/" + filename + ":"
    for block in required:
        rows = [row.split() for row in lines if row.startswith(prefix + block + " ")]
        statements = MULTI_STATEMENT_BLOCKS.get((filename, block), 1)
        require(len(rows) == 1 and len(rows[0]) == 3 and rows[0][1] == str(statements) and int(rows[0][2]) > 0,
                f"required publication block not covered: {filename}:{block}")


def verify_native(source, report, scratch, receipt, target):
    linux = target == "linux"
    require(sys.platform == ("linux" if linux else "win32"), "wrong native platform")
    require(not linux or os.geteuid() != 0, "Linux permission tests need a non-root runner")
    require(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_REF") == BRANCH and os.environ.get("RUNNER_KIND") == "github-hosted",
            "unexpected hosted workflow")
    diagnostic = git(Path.cwd(), "rev-parse", "HEAD")
    require(diagnostic == os.environ.get("GITHUB_SHA"), "wrong diagnostic checkout")
    env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOENV="off",
               CGO_ENABLED="1" if linux else "0", TMPDIR=str(scratch), TMP=str(scratch),
               TEMP=str(scratch), GOTMPDIR=str(scratch))
    go = json.loads(subprocess.check_output(
        ["go", "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "CGO_ENABLED"],
        cwd=source, env=env
    ))
    require(go == {"GOVERSION": "go1.27.1", "GOHOSTOS": target, "GOHOSTARCH": "amd64",
                   "GOOS": target, "GOARCH": "amd64", "CGO_ENABLED": "1" if linux else "0"},
            "unexpected Go environment")
    coverage = report / "coverage.out"
    mode = "atomic" if linux else "set"
    arguments = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=4m"]
    if linux:
        arguments.append("-race")
    arguments += ["-covermode=" + mode, "-coverprofile=" + str(coverage), *["./" + package for package in PACKAGES]]
    receipt.update(go=go, kernel=platform.release(), osVersion=platform.version(), workflowRun=os.environ["GITHUB_RUN_ID"],
                   workflowAttempt=os.environ["GITHUB_RUN_ATTEMPT"], diagnostic=diagnostic,
                   runner=os.environ["RUNNER_KIND"], race=linux, arguments=arguments)
    report_json(report / "binding.json", receipt)
    results = report / "tests.jsonl"
    with results.open("wb") as log, (report / "stderr.log").open("wb") as errors:
        executed = subprocess.run(arguments, cwd=source, env=env, stdout=log, stderr=errors, timeout=300)
    raw = results.read_text(encoding="utf-8")
    require(executed.returncode == 0, raw[-15_000:])
    summaries = verify_results(raw, target)
    required_blocks = verify_coverage(coverage, mode, target)
    require(git(source, "write-tree") == TREE and not git(source, "diff", "--name-only"),
            "native tests changed bound source")
    require(not git(source, "ls-files", "--others", "--exclude-standard"), "native tests left untracked source")
    with (report / "functions.txt").open("wb") as output:
        subprocess.run(["go", "tool", "cover", "-func=" + str(coverage)], cwd=source,
                       env=env, stdout=output, check=True, timeout=30)
    passed = {"packages": summaries, "coverageMode": mode, "requiredFilepublishBlocks": required_blocks}
    if target == "windows":
        passed["requiredWindowsAccessBlocks"] = REQUIRED_WINDOWS_ACCESS_BLOCKS
    report_json(report / "passed.json", passed)
    print(f"{target} amd64 verified both packages at {TREE}.")


def main():
    args = sys.argv[1:]
    require(args == ["binding"] or len(args) == 2 and args[0] == "native" and args[1] in REQUIRED_TESTS,
            "select binding, native linux, or native windows")
    scratch_root = Path(".tmp").resolve()
    source = scratch_root / "lockfile-source"
    report = scratch_root / "lockfile-report"
    require(source.is_dir() and not source.is_symlink(), "wrong source path")
    report.mkdir()
    scratch = None
    try:
        with TemporaryDirectory(prefix="lockfile-test.", dir=scratch_root) as directory:
            scratch = Path(directory)
            receipt = bind(source, scratch)
            if args[0] == "native":
                verify_native(source, report, scratch, receipt, args[1])
            else:
                report_json(report / "binding.json", receipt)
                print(TREE)
    finally:
        if scratch is not None:
            require(not scratch.exists(), "native scratch was not removed")
            report_json(report / "cleanup.json", {"scratchRemoved": True})


if __name__ == "__main__":
    main()
