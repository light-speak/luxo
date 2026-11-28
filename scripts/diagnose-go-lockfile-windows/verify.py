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
TREE = "4c409abb9046b13fe162e198ce03f9054425eb23"
PATCH_SHA = "8b38e7d3fe0d1f4a595b0394f12bb8f75baad8c4ff621fc3ff2b8b292b81e48f"
PROBE_SHA = "6d62985b282f9df57254618d5329dea22e927ee1e69cd70354f5ab9d0ea99b43"
PROBE_NAME = "TestProbeWindowsManagedInheritance"
REQUIRED_TESTS = {
    "TestReplacePreservesWindowsAccessDescriptor",
    "TestReplacePreservesWindowsAccessDescriptor/inherited",
    "TestReplacePreservesWindowsAccessDescriptor/protected",
    "TestReplacePreservesWindowsAccessDescriptor/managed-inheritance",
    "TestLoadNonExistent",
    "TestLoadUnreadable",
    "TestRegularFileWindowsAccessRetainsOwnerAndEnforcement",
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


def verify_native(source, report, scratch, receipt, probe=False):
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
    arguments = ["go", "test", "-json", "-count=1", "-timeout=4m"]
    coverage = report / "coverage.out"
    if probe:
        probe_data = b64decode(Path(__file__).with_name("metadata-probe.patch.b64").read_text().strip(), validate=True)
        require(sha256(probe_data).hexdigest() == PROBE_SHA, "probe digest differs")
        patch = scratch / "metadata-probe.patch"
        patch.write_bytes(probe_data)
        git(source, "apply", "--binary", patch)
        receipt["probePatchSHA256"] = PROBE_SHA
        arguments += ["-run=^" + PROBE_NAME + "$", "./internal/filepublish"]
        required = {PROBE_NAME, PROBE_NAME + "/apply-dacl", PROBE_NAME + "/apply-unprotected", PROBE_NAME + "/create-auto-inherit"}
    else:
        arguments += ["-coverprofile=" + str(coverage), "./internal/filepublish", "./pkg/lockfile"]
        required = REQUIRED_TESTS
    (report / "binding.json").write_text(json.dumps(receipt, indent=2) + "\n")
    results = report / "tests.jsonl"
    with results.open("wb") as log, (report / "stderr.log").open("wb") as errors:
        executed = subprocess.run(arguments, cwd=source, env=env, stdout=log, stderr=errors, timeout=300)
    raw = results.read_text(encoding="utf-8")
    require(executed.returncode == 0, raw[-15_000:])
    events = [json.loads(row) for row in raw.splitlines() if row.strip()]
    passed = {event.get("Test") for event in events if event["Action"] == "pass"}
    require(required <= passed, f"required native tests missing: {required-passed}")
    if probe:
        for name in sorted(required):
            entries = [event["Output"].strip() for event in events if event.get("Test") == name
                       and any(text in event.get("Output", "") for text in ("stage control=", "canonical descriptor match="))]
            require(len(entries) == (1 if name == PROBE_NAME else 3), f"missing descriptor observation for {name}")
            print(name, *entries, sep="\n")
        return
    with (report / "functions.txt").open("wb") as output:
        subprocess.run(["go", "tool", "cover", "-func=" + str(coverage)], cwd=source,
                       env=env, stdout=output, check=True)
    print(f"Windows {receipt['windows']} verified {len(passed-{None})} tests at {TREE}.")


def main():
    require(len(sys.argv) == 2 and sys.argv[1] in {"native", "binding", "metadata"}, "select native, binding, or metadata")
    scratch_root = Path(".tmp").resolve()
    source = scratch_root / "lockfile-source"
    report = scratch_root / "lockfile-report"
    require(source.is_dir() and source.parent == scratch_root and not source.is_symlink(), "wrong source path")
    report.mkdir()
    with TemporaryDirectory(prefix="lockfile-test.", dir=scratch_root) as directory:
        scratch = Path(directory)
        receipt = bind(source, scratch)
        if sys.argv[1] != "binding":
            verify_native(source, report, scratch, receipt, probe=sys.argv[1] == "metadata")
        else:
            (report / "binding.json").write_text(json.dumps(receipt, indent=2) + "\n")
            print(TREE)


if __name__ == "__main__":
    main()
