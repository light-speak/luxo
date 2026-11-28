"""Replay exact Gen/Compose publication tests on hosted Linux and Windows."""
from base64 import b64decode
from collections import Counter
from gzip import decompress
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
BUNDLE = HERE / "bundle.json"
BUNDLE_SHA = "d280bbf50e7698d061f626e4d878dfe451255e5574961167ce11b2723e85f046"
SPEC = json.loads(BUNDLE.read_bytes())
REF = "refs/heads/diagnostics/atomic-generation-main194"
DIAGNOSTIC_PARENT = "bc3ab8a6e71a3a3ab9e32f0c2085bf60ed9bd965"
WINDOWS_FIXTURE_TREE = "2c01ab6bf669f221f40ce817d17261574c21ccde"
WINDOWS_FIXTURE_SHA = "c5edc23c7a85a3011bcd361afb019424628fd866661888bbc13edc27a5f3f9f0"
IMPORT = "github.com/light-speak/luxo/cmd/luxo"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def git(source, *args):
    return subprocess.check_output(["git", "--no-replace-objects", "-C", source, *args]).decode().strip()


def verify_bundle(checked_out, canonical, windows):
    require(sha256(canonical).hexdigest() == BUNDLE_SHA, "changed diagnostic bundle blob")
    require(checked_out == canonical or (windows and checked_out == canonical.replace(b"\n", b"\r\n")),
            "checked out diagnostic bundle differs from its blob")


def save(file, value):
    file.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def payload(scratch, name):
    info = SPEC[name]
    data = decompress(b64decode(info["gzipBase64"], validate=True))
    require(sha256(data).hexdigest() == info["sha256"], f"wrong {name} patch SHA256")
    path = scratch / (name + ".patch")
    path.write_bytes(data)
    return path


def verify_source(source, tree):
    require(git(source, "write-tree") == tree and not git(source, "diff", "--name-only") and
            not git(source, "ls-files", "--others", "--exclude-standard"), "unexpected source or index changes")


def apply(source, patch, tree, reverse=False):
    args = ["apply", "--cached", "--binary"] + (["--reverse"] if reverse else [])
    git(source, *args, "--check", patch)
    git(source, *args, patch)
    require(git(source, "write-tree") == tree, "patched source differs")
    git(source, "checkout-index", "--all", "--force")
    verify_source(source, tree)


def bind(source, scratch):
    require(git(source, "rev-parse", "HEAD", "HEAD^{tree}").splitlines() == [SPEC["base"], SPEC["baseTree"]]
            and not git(source, "status", "--porcelain"), "expected exact clean base checkout")
    git(source, "config", "--local", "core.autocrlf", "false")
    apply(source, payload(scratch, "product"), SPEC["final"])
    paths = git(source, "diff", "--cached", "--name-only").splitlines()
    require(paths == SPEC["paths"], "unexpected source paths")
    return {key: SPEC[key] for key in ("base", "baseTree", "final", "testFirst", "paths")}


def bind_windows_fixture(source, scratch, receipt):
    data = b64decode((HERE / "windows-guard-fixture.patch.b64").read_text(encoding="ascii").strip(), validate=True)
    require(sha256(data).hexdigest() == WINDOWS_FIXTURE_SHA, "changed Windows fixture patch")
    patch = scratch / "windows-guard-fixture.patch"
    patch.write_bytes(data)
    apply(source, patch, WINDOWS_FIXTURE_TREE)
    changes = git(source, "diff", "--no-renames", "--name-status", SPEC["final"], WINDOWS_FIXTURE_TREE).splitlines()
    require(changes == ["M\tcmd/luxo/cli_test.go", "M\tcmd/luxo/gen_publish_test.go"], "non-test fixture changes")
    receipt.update(previousFixtureTree=SPEC["final"], final=WINDOWS_FIXTURE_TREE,
                   windowsFixturePatchSHA256=WINDOWS_FIXTURE_SHA)


def events(raw):
    rows = [json.loads(line) for line in raw.splitlines() if line.strip()]
    require(rows and all(row.get("Package") == IMPORT for row in rows), "missing or wrong test package events")
    return rows


def verify_red(raw, status):
    rows = events(raw)
    name = SPEC["redTest"]
    leaves = {name + "/" + leaf for leaf in SPEC["recoveryLeaves"]}
    require(status == 1 and Counter(row.get("Test") for row in rows if row["Action"] == "fail") ==
            Counter(leaves | {name, None}), "intermediate did not fail both exact recovery cases")
    for leaf in leaves:
        text = "".join(row.get("Output", "") for row in rows if row.get("Test") == leaf)
        require('Dockerfile = "FROM partial\\n", <nil>; want "FROM scratch\\n"' in text,
                "intermediate failed outside the stale Compose publication assertion")
    return sorted(leaves)


def verify_green(raw, names):
    rows = events(raw)
    failures = [row.get("Test") for row in rows if row["Action"] in ("fail", "skip")]
    require(not failures, f"native tests failed or skipped: {failures}")
    passed = Counter(row.get("Test") for row in rows if row["Action"] == "pass")
    tops = Counter({test: count for test, count in passed.items() if test and "/" not in test})
    require(tops == Counter(names) and passed[None] == 1, "wrong test inventory or missing unique package pass")
    recovery = {SPEC["redTest"] + "/" + name for name in SPEC["recoveryLeaves"]}
    process = {"TestGenerationPublicationRecoversAfterProcessExit/" + name
               for name in ("prepared", "partially_applied", "committed")}
    interruption = {"TestGenerationPublicationRecoversInterruptedStages/" + name for name in
                    ("staging", "local_stage_before_prepared", "prepared", "partially_published",
                     "all_outputs_published", "committed", "rolled_back")}
    leaves = recovery | process | interruption
    require(all(passed[name] == 1 for name in leaves), "missing recovery leaf evidence")
    return {"topLevel": len(names), "recoveryLeaves": sorted(leaves), "skipped": []}


def verify_coverage(path, mode):
    lines = path.read_text(encoding="utf-8").splitlines()
    require(lines and lines[0] == "mode: " + mode, "wrong coverage mode")
    found = set()
    for line in lines[1:]:
        block = re.fullmatch(re.escape(IMPORT) + r"/(\w+\.go):\d+\.\d+,\d+\.\d+ \d+ (\d+)", line)
        if block and int(block[2]):
            found.add(block[1])
    require(set(SPEC["coverageFiles"]) <= found, "missing positive publication coverage positions")


def selector(names):
    return "^(?:" + "|".join(re.escape(name) for name in sorted(names)) + ")$"


def run_tests(source, report, env, names, race, label):
    run = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=6m", "-run", selector(names)]
    if race:
        run.append("-race")
    if label == "final":
        run.extend(["-covermode=" + ("atomic" if race else "set"), "-coverprofile=" + str(report / "coverage.out")])
    run.append("./cmd/luxo")
    save(report / f"{label}-argv.json", run)
    raw = report / f"{label}-tests.jsonl"
    with raw.open("wb") as output, (report / f"{label}-stderr.log").open("wb") as errors:
        result = subprocess.run(run, cwd=source, env=env, stdout=output, stderr=errors, timeout=540)
    return raw.read_text(encoding="utf-8"), result.returncode


def native(source, report, scratch, receipt, target):
    linux = target == "linux"
    require(sys.platform == ("linux" if linux else "win32") and (not linux or os.geteuid() != 0),
            "unexpected host or Linux UID")
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_REF") == REF and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_SHA") == head and git(ROOT, "show", "-s", "--format=%P", head) == DIAGNOSTIC_PARENT,
            "unexpected qualification event or parent")
    paths = git(ROOT, "diff", "--no-renames", "--name-status", DIAGNOSTIC_PARENT, head).splitlines()
    require(paths == ["M\tscripts/diagnose-atomic-generation/verify.py",
                      "A\tscripts/diagnose-atomic-generation/windows-guard-fixture.patch.b64"],
            "unexpected diagnostic changes")
    if not linux:
        bind_windows_fixture(source, scratch, receipt)
    env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOENV="off", CGO_ENABLED="1" if linux else "0",
               TMPDIR=str(scratch), TMP=str(scratch), TEMP=str(scratch), GOTMPDIR=str(scratch))
    go = json.loads(subprocess.check_output(["go", "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH",
                                            "CGO_ENABLED"], cwd=source, env=env))
    require(go == {"GOVERSION": "go1.27.1", "GOHOSTOS": target, "GOHOSTARCH": "amd64", "GOOS": target, "GOARCH": "amd64",
                   "CGO_ENABLED": "1" if linux else "0"}, "wrong Go platform or toolchain")
    receipt.update(go=go, platform=platform.platform(), race=linux, diagnostic=head, run=os.environ["GITHUB_RUN_ID"],
                   attempt=os.environ["GITHUB_RUN_ATTEMPT"], database="none; selected CLI and journal tests use filesystem fixtures")
    save(report / "binding.json", receipt)
    shell = "bash"
    if not linux:
        windows_shell = Path(os.environ["NATIVE_WORKSPACE_BASH"])
        require(windows_shell.is_absolute() and windows_shell.is_file() and windows_shell.name.lower() == "bash.exe",
                "workflow did not select a native Git Bash executable")
        shell = str(windows_shell)
    with (report / "workspace.log").open("wb") as log:
        subprocess.run([shell, "--noprofile", "--norc", "scripts/setup-modules.sh", "."], cwd=source, env=env,
                       stdout=log, stderr=subprocess.STDOUT, check=True, timeout=60)
    env["GOWORK"] = str(source / "go.work")
    if linux:
        delta = payload(scratch, "recoveryImplementation")
        apply(source, delta, SPEC["testFirst"], reverse=True)
        try:
            raw, status = run_tests(source, report, env, (SPEC["redTest"],), linux, "intermediate")
            red = verify_red(raw, status)
            verify_source(source, SPEC["testFirst"])
            save(report / "expected-red.json", {"tree": SPEC["testFirst"], "failed": red})
        finally:
            apply(source, delta, SPEC["final"])
    names = SPEC["tests"]["common"] + (SPEC["tests"]["linux"] if linux else [])
    raw, status = run_tests(source, report, env, names, linux, "final")
    require(status == 0, raw[-8000:])
    passed = verify_green(raw, names)
    verify_coverage(report / "coverage.out", "atomic" if linux else "set")
    with (report / "coverage-functions.txt").open("wb") as out:
        subprocess.run(["go", "tool", "cover", "-func=" + str(report / "coverage.out")], cwd=source, env=env,
                       stdout=out, check=True, timeout=45)
    verify_source(source, receipt["final"])
    source_scratch = source / ".tmp"
    require(not source_scratch.exists() or not list(source_scratch.iterdir()), "project test fixture directory is not empty")
    save(report / "passed.json", {"target": target, "tree": receipt["final"], **passed})


def main():
    canonical = subprocess.check_output(["git", "--no-replace-objects", "-C", ROOT, "cat-file", "blob",
                                         "HEAD:" + BUNDLE.relative_to(ROOT).as_posix()])
    verify_bundle(BUNDLE.read_bytes(), canonical, sys.platform == "win32")
    args = sys.argv[1:]
    require(args in (["binding"], ["native", "linux"], ["native", "windows"]), "expected binding or a native target")
    root = ROOT / ".tmp"
    source = root / "atomic-generation-source"
    report = root / "atomic-generation-report"
    require(source.is_dir() and not source.is_symlink(), "missing exact temporary source checkout")
    report.mkdir()
    scratch = None
    try:
        with TemporaryDirectory(prefix="generation-native-", dir=root) as directory:
            scratch = Path(directory)
            receipt = bind(source, scratch)
            if args[0] == "native":
                native(source, report, scratch, receipt, args[1])
            else:
                delta = payload(scratch, "recoveryImplementation")
                apply(source, delta, SPEC["testFirst"], reverse=True)
                apply(source, delta, SPEC["final"])
                save(report / "binding.json", receipt)
    finally:
        for name in ("go.work", "go.work.sum"):
            (source / name).unlink(missing_ok=True)
        project_tmp = source / ".tmp"
        remains = sorted(path.name for path in project_tmp.iterdir()) if project_tmp.is_dir() else []
        if project_tmp.is_dir() and not remains:
            project_tmp.rmdir()
        removed = scratch is not None and not scratch.exists()
        save(report / "cleanup.json", {"scratchRemoved": removed, "projectFixtureNames": remains})
        require(removed and not remains, "publication diagnostic has remaining scratch")


if __name__ == "__main__":
    main()
