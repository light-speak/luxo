"""Compare exact Windows CLI consumers before and after normalizing origin paths."""
from gzip import decompress
from pathlib import Path
from tempfile import TemporaryDirectory
import collections
import json
import os
import runpy
import subprocess


HERE = Path(__file__).resolve().parent
PREVIOUS = HERE.parent / "atomic-save-4cf644e"
HARNESS = runpy.run_path(str(PREVIOUS / "verify.py"))
capture, record = HARNESS["capture"], HARNESS["record"]
digest, require = HARNESS["digest"], HARNESS["require"]
REGRESSION = "TestOriginModuleNamesUseSlashPaths"
BASE_PACKAGE = "github.com/light-speak/luxo/cmd/luxo"


def failure_signature(raw):
    events = [json.loads(line) for line in raw.splitlines()]
    require(events and all(row.get("Package") == BASE_PACKAGE for row in events), "unexpected CLI output")
    output = collections.defaultdict(str)
    for event in events:
        if "Test" in event and event["Action"] == "output":
            output[event["Test"]] += event["Output"]
    failed = sorted(row["Test"] for row in events if row["Action"] == "fail" and row.get("Test"))
    require(len(failed) == len(set(failed)) and not any(row["Action"] == "skip" for row in events),
            "unreliable baseline test event inventory")
    signs = {}
    for name in failed:
        details = output[name]
        if "illegal character U+005C" in details:
            signs[name] = ["generated-go-backslash"]
        elif name.startswith("TestDeployGeneratesProjectArtifacts/compose/"):
            patterns = ('Dockerfile missing "./lucis/user/"', 'Dockerfile missing "./lucis/post/"',
                        'docker-compose.yml missing "target: user-run"', 'docker-compose.yml missing "target: post-run"')
            require(all(item in details for item in patterns), f"wrong Compose failure: {name}")
            signs[name] = ["compose-module-output-missing"]
        elif name.startswith("TestDeployGeneratesProjectArtifacts/helm/"):
            require("module-origin\\" in details and "linkat " in details, f"wrong Helm failure: {name}")
            signs[name] = ["helm-separator-in-template-name"]
    require(len(signs) > 0, "CLI failure did not reach the expected product paths")
    return {"failedTests": failed, "leafSignatures": signs}


def run_cli(source, evidence, env, spec, initial, label):
    fixed = label in ("origin", "both")
    tests = initial["cliTests"] + ([REGRESSION] if fixed else [])
    selector = "^(" + "|".join(tests) + ")$"
    command = ["go", "test", "-json", "-count=1", "-timeout=6m", "-run", selector, "./cmd/luxo"]
    exit_code = 0
    try:
        record(command, source, env, evidence, label, 540)
    except subprocess.CalledProcessError as error:
        exit_code = error.returncode
    raw = (evidence / f"{label}.stdout").read_bytes()
    if fixed:
        require(exit_code == 0, f"{label}: corrected CLI consumers failed")
        report = HARNESS["tests_report"](evidence, label, [*tests, *spec["originalFailure"]["failedTests"]])
    else:
        require(exit_code == 1 and failure_signature(raw) == spec["originalFailure"],
                f"{label}: original Windows failures did not reproduce the published signature")
        report = {"expectedFailure": True, **spec["originalFailure"], "eventsSHA256": digest(raw)}
    return report


def regression_red(source, evidence, env):
    command = ["go", "test", "-json", "-count=1", "-timeout=6m", "-run", f"^{REGRESSION}$", "./cmd/luxo"]
    exit_code = 0
    try:
        record(command, source, env, evidence, "regression-red", 540)
    except subprocess.CalledProcessError as error:
        exit_code = error.returncode
    raw = (evidence / "regression-red.stdout").read_bytes()
    events = [json.loads(line) for line in raw.splitlines()]
    require(events and all(row.get("Package") == BASE_PACKAGE for row in events), "unexpected regression output")
    failures = [row["Test"] for row in events if row["Action"] == "fail" and row.get("Test")]
    output = "".join(row["Output"] for row in events if row["Action"] == "output" and row.get("Test") == REGRESSION)
    exact_path = json.dumps(os.path.join("origin", "post.luxo"))
    require(exit_code == 1 and failures == [REGRESSION]
            and not any(row["Action"] == "skip" for row in events)
            and f'origin name = {exact_path}, want "origin/post.luxo"' in output,
            "new Windows regression did not fail on the original path")
    return {"test": REGRESSION, "expectedFailure": True, "eventsSHA256": digest(raw)}


def run_save(source, evidence, env, initial):
    covered = evidence / "save.cover"
    record(["go", "test", "-json", "-count=1", "-timeout=6m", "-covermode=set", f"-coverprofile={covered}",
            "./internal/filepublish", "./pkg/lockfile"], source, env, evidence, "save-native", 540)
    native = initial["native"]["windows-amd64"]
    report = HARNESS["tests_report"](evidence, "save-native", native["tests"])
    coverage = HARNESS["coverage_report"](covered.read_bytes(), native["coverageSites"])
    require(not any("internal/filepublish/" in row["position"] for row in coverage["physicalUncovered"]),
            "the native Save-only package lost coverage")
    record(["go", "vet", "./internal/filepublish", "./pkg/lockfile"],
           source, env, evidence, "save-vet", 360)
    return {"tests": report, "coverage": coverage}


def replay(workspace, source, scratch, evidence, spec, initial):
    paths = {name: str(scratch / name.lower()) for name in ("GOCACHE", "GOMODCACHE", "GOPATH", "GOTMPDIR", "TMPDIR")}
    for directory in paths.values():
        Path(directory).mkdir()
    env = {key: value for key, value in os.environ.items() if key not in ("GOOS", "GOARCH", "GOROOT", "GOWORK")}
    env.update(paths, CGO_ENABLED="0", GOFLAGS="", GOENV="off", GOTOOLCHAIN="local", GOWORK="off",
               TEMP=paths["TMPDIR"], TMP=paths["TMPDIR"], ATOMIC_SAVE_VOLUME=source.anchor)
    g = ["git", "--no-replace-objects", "-C", str(source)]
    outer = ["git", "--no-replace-objects", "-C", str(workspace)]
    def git(*args):
        return capture(g + list(args), workspace, env)
    def bound(label):
        require(git("write-tree") == spec["trees"][label] and not git("diff", "--name-only"), f"{label}: source drift")
        fixture = source / ".tmp"
        require(not fixture.exists() or (fixture.resolve() == fixture and not list(fixture.iterdir())),
                f"{label}: an owned fixture remains")
    def change(patch, reverse=False, include=None):
        args = ["--index", "--whitespace=error-all"] + ([] if not reverse else ["--reverse"])
        if include:
            args += [f"--include={include}"]
        git("apply", *args, "--check", str(patch))
        git("apply", *args, str(patch))
    require(capture(outer + ["rev-parse", "HEAD"], workspace, env) == os.environ["GITHUB_SHA"]
            and capture(outer + ["show", "-s", "--format=%P", "HEAD"], workspace, env) == spec["workflowParent"],
            "unexpected workflow ancestry")
    require(git("rev-parse", "HEAD") == spec["main"] and not git("status", "--porcelain"), "wrong baseline checkout")
    require(capture(["go", "env", "GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED"], source, env).splitlines()
            == ["go1.27.1", "windows", "amd64", "0"], "wrong native Go toolchain")
    volume = capture(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                      "[System.IO.DriveInfo]::new($env:ATOMIC_SAVE_VOLUME).DriveFormat"], source, env)
    require(volume == "NTFS", "expected native NTFS")
    saved = (PREVIOUS / "save.patch.gz").read_bytes()
    raw_save = decompress(saved)
    require(digest(saved) == initial["bundleSHA256"] and digest(raw_save) == initial["patchSHA256"]
            and initial["saveTree"] == spec["trees"]["save"], "wrong Save bundle")
    save = scratch / "save.patch"
    save.write_bytes(raw_save)
    packed_fix = (HERE / "windows-origin-paths.patch.gz").read_bytes()
    raw_fix = decompress(packed_fix)
    require(digest(packed_fix) == spec["windowsProductBundleSHA256"]
            and digest(raw_fix) == spec["windowsProductPatchSHA256"], "wrong origin fix")
    fix = scratch / "windows-origin-paths.patch"
    fix.write_bytes(raw_fix)
    git_bash = Path(os.environ["ProgramFiles"]) / "Git/bin/bash.exe"
    require(git_bash.is_file(), "expected the pinned hosted Git Bash")
    record([str(git_bash), "--noprofile", "--norc", "scripts/setup-modules.sh", "."],
           source, env, evidence, "workspace", 45)
    env["GOWORK"] = str(source / "go.work")
    reports = {}
    bound("main")
    reports["main"] = run_cli(source, evidence, env, spec, initial, "main")
    change(fix, include="cmd/luxo/cli_test.go")
    bound("originTestOnly")
    regression = regression_red(source, evidence, env)
    change(fix, reverse=True, include="cmd/luxo/cli_test.go")
    bound("main")
    change(save)
    bound("save")
    reports["save"] = run_cli(source, evidence, env, spec, initial, "save")
    native = run_save(source, evidence, env, initial)
    change(fix)
    bound("both")
    require(not capture(["gofmt", "-l", "-s", *spec["fixPaths"]], source, env), "product fix is not gofmt-clean")
    reports["both"] = run_cli(source, evidence, env, spec, initial, "both")
    record(["go", "vet", "./cmd/luxo"], source, env, evidence, "cli-vet", 360)
    change(save, reverse=True)
    bound("origin")
    reports["origin"] = run_cli(source, evidence, env, spec, initial, "origin")
    change(fix, reverse=True)
    bound("main")
    return {"cliComparisons": reports, "regressionRed": regression, "save": native, "trees": spec["trees"], "filesystem": volume,
            "sourceReturnedToBaseline": True, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "diagnosticHead": os.environ["GITHUB_SHA"]}


def main():
    require(os.name == "nt" and os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted"
            and os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_REF") == "refs/heads/diagnostics/atomic-save-4cf644e",
            "not the scoped hosted Windows diagnostic")
    workspace = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = workspace / ".tmp"
    source = scratch / "atomic-save-origin-product"
    evidence = scratch / "atomic-save-origin-evidence"
    require(all(path.resolve() == path for path in (scratch, source, evidence)), "unexpected workspace alias")
    spec = json.loads((HERE / "manifest.json").read_bytes())
    initial = json.loads((PREVIOUS / "manifest.json").read_bytes())
    workfiles = [source / name for name in ("go.work", "go.work.sum")]
    require(all(not path.exists() and not path.is_symlink() for path in workfiles), "unexpected workspace files")
    evidence.mkdir()
    try:
        with TemporaryDirectory(prefix="origin-runtime-", dir=scratch) as runtime:
            result = replay(workspace, source, Path(runtime), evidence, spec, initial)
    finally:
        for path in workfiles:
            if path.exists() or path.is_symlink():
                require(path.resolve() == path and path.is_file(), "unexpected workspace file")
                path.unlink()
    require(not Path(runtime).exists(), "owned caches remain")
    result["ownedResourcesRemoved"] = True
    (evidence / "receipt.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
