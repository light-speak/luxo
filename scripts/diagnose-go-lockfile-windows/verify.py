"""Bind the candidate tree and execute Windows lockfile/publication tests."""
import json
import os
from base64 import b64decode
from hashlib import sha256
from pathlib import Path
import platform
import subprocess
import sys
from tempfile import TemporaryDirectory

BASE = "73ad84d4ae117a62e9bbe81203e784727753878f"
TREE = "0adf32d711a268ad460b34426efa00db2c6ed670"
PATCH_SHA = "5cf95fbbbdd03d1dd7d176d13c684bbf2b55bad9e6d3bb8a52059cfb6199cd1b"
REQUIRED_TESTS = {
    "TestReplacePreservesWindowsAccessDescriptor",
    "TestReplacePreservesWindowsAccessDescriptor/inherited",
    "TestReplacePreservesWindowsAccessDescriptor/protected",
    "TestSavePublishesNewAndReplacementLocks",
    "TestSavePreservesDirectoryTarget",
    "TestSavePreservesReadOnlyLock",
}


def require(condition, problem):
    if not condition:
        raise RuntimeError(problem)


def git(source, *args):
    return subprocess.check_output(
        ["git", "--no-replace-objects", "-C", source, *args]
    ).decode().strip()


def bind(source, scratch):
    require(git(source, "rev-parse", "HEAD") == BASE, "wrong base SHA")
    require(not git(source, "status", "--porcelain"), "source must start clean")
    data = b64decode(Path(__file__).with_name("product.patch.b64").read_text().strip(), validate=True)
    require(sha256(data).hexdigest() == PATCH_SHA, "patch digest differs")
    patch = scratch / "product.patch"
    patch.write_bytes(data)
    git(source, "config", "--local", "core.autocrlf", "false")
    git(source, "apply", "--cached", "--binary", patch)
    require(git(source, "write-tree") == TREE, "staged source differs")
    git(source, "checkout-index", "--all", "--force")
    require(not git(source, "diff", "--name-only"), "working source differs")
    return {"base": BASE, "tree": TREE, "patchSHA256": PATCH_SHA}


def verify_native(source, report, scratch, receipt):
    require(sys.platform == "win32", "native run requires Windows")
    env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", CGO_ENABLED="0",
               TMP=str(scratch), TEMP=str(scratch), GOTMPDIR=str(scratch))
    go = json.loads(subprocess.check_output(
        ["go", "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH"],
        cwd=source, env=env
    ))
    require(go == {"GOVERSION": "go1.27.1", "GOHOSTOS": "windows", "GOHOSTARCH": "amd64",
                   "GOOS": "windows", "GOARCH": "amd64"}, "unexpected Go environment")
    receipt.update(go=go, windows=platform.version(), workflowRun=os.environ.get("GITHUB_RUN_ID"))
    (report / "binding.json").write_text(json.dumps(receipt, indent=2) + "\n")
    results = report / "tests.jsonl"
    coverage = report / "coverage.out"
    with results.open("wb") as log:
        executed = subprocess.run(
            ["go", "test", "-json", "-count=1", "-timeout=4m", "-coverprofile=" + str(coverage),
             "./internal/filepublish", "./pkg/lockfile"],
            cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT, timeout=300
        )
    raw = results.read_text(encoding="utf-8")
    require(executed.returncode == 0, raw[-15_000:])
    events = [json.loads(row) for row in raw.splitlines()]
    passed = {event.get("Test") for event in events if event["Action"] == "pass"}
    require(REQUIRED_TESTS <= passed, f"required native tests missing: {REQUIRED_TESTS-passed}")
    with (report / "functions.txt").open("wb") as output:
        subprocess.run(["go", "tool", "cover", "-func=" + str(coverage)], cwd=source,
                       env=env, stdout=output, check=True)
    print(f"Windows {receipt['windows']} verified {len(passed-{None})} tests at {TREE}.")


def main():
    require(len(sys.argv) == 2 and sys.argv[1] in {"native", "binding"}, "select native or binding")
    scratch_root = Path(".tmp").resolve()
    source = scratch_root / "lockfile-source"
    report = scratch_root / "lockfile-report"
    require(source.is_dir() and source.parent == scratch_root and not source.is_symlink(), "wrong source path")
    report.mkdir()
    with TemporaryDirectory(prefix="lockfile-test.", dir=scratch_root) as directory:
        scratch = Path(directory)
        receipt = bind(source, scratch)
        if sys.argv[1] == "native":
            verify_native(source, report, scratch, receipt)
        else:
            (report / "binding.json").write_text(json.dumps(receipt, indent=2) + "\n")
            print(TREE)


if __name__ == "__main__":
    main()
