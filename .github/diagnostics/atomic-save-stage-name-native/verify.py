"""Verify each atomic publication layer independently on native release runners."""
from collections import Counter
from gzip import decompress
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import os
import platform
import re
import shutil
import subprocess


INPUTS = Path(__file__).resolve().parent
BRANCH = "refs/heads/diagnostics/go-release-product-gates"
IMPORT = "github.com/light-speak/luxo/cmd/luxo"


def require(condition, description):
    if not condition:
        raise RuntimeError(description)


def digest(data):
    return sha256(data).hexdigest()


def capture(command, directory, env, timeout=30):
    return subprocess.check_output(command, cwd=directory, env=env, timeout=timeout).decode().strip()


def record(command, directory, env, evidence, name, timeout):
    with (evidence / f"{name}.stdout").open("wb") as out, (evidence / f"{name}.stderr").open("wb") as err:
        subprocess.run(command, cwd=directory, env=env, stdout=out, stderr=err, timeout=timeout, check=True)


def tests_report(evidence, label, required):
    raw = (evidence / f"{label}.stdout").read_bytes()
    events = [json.loads(line) for line in raw.splitlines()]
    passed = {row["Test"] for row in events if row["Action"] == "pass" and row.get("Test")}
    skips = sorted(row["Test"] for row in events if row["Action"] == "skip" and row.get("Test"))
    missing = sorted(set(required) - passed)
    require(not missing and not skips and all(row["Action"] != "fail" for row in events),
            f"{label}: missing required tests {missing}; skipped {skips}")
    return {"passEvents": sum(row["Action"] == "pass" and bool(row.get("Test")) for row in events),
            "passedRequired": sorted(required), "skipped": skips, "eventsSHA256": digest(raw)}


def coverage_report(raw, required):
    lines = raw.decode().splitlines()
    require(lines and lines[0] in ("mode: atomic", "mode: set"), "wrong coverage mode")
    covered, missed, totals = set(), [], {}
    for line in lines[1:]:
        position, statements, hits = line.split()
        path = position.split(":", 1)[0]
        totals[path] = totals.get(path, 0) + int(statements)
        if int(hits):
            covered.add(position)
        else:
            missed.append({"position": position, "statements": int(statements)})
    missing = sorted(set(required) - covered)
    require(not missing, f"physical coverage lost: {missing}")
    return {"mode": lines[0], "coverageSHA256": digest(raw), "observedStatementsByFile": totals,
            "physicalUncovered": missed, "verifiedFloorSites": len(required)}


def save(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def root_command(source, env):
    git = ["git", "--no-replace-objects", "-C", str(source)]
    return lambda *args: capture(git + list(args), source, env)


def verify_tree(root, tree):
    require(root("write-tree") == tree and not root("diff", "--name-only"),
            "tracked source or index changed")


def apply(root, runtime, label, spec, before, after):
    verify_tree(root, before)
    packed = (INPUTS.parents[2] / spec["bundle"]).read_bytes()
    patch = decompress(packed)
    require(digest(packed) == spec["bundleSHA256"] and digest(patch) == spec["patchSHA256"],
            f"{label}: changed exact source payload")
    path = runtime / (label + ".patch")
    path.write_bytes(patch)
    args = ["apply", "--index", "--whitespace=error-all"]
    root(*args, "--check", str(path))
    root(*args, str(path))
    verify_tree(root, after)
    require(root("diff", "--no-renames", "--name-only", before, after).splitlines() == spec["paths"],
            f"{label}: patch crossed its product scope")
    require(all(root("rev-parse", f":{name}") == blob for name, blob in spec.get("blobs", {}).items()),
            f"{label}: changed bound product blob")


def selector(names):
    return "^(?:" + "|".join(re.escape(name) for name in sorted(names)) + ")$"


def cli_test(names, flags):
    return ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=6m", *flags,
            "-run", selector(names), "./cmd/luxo"]


def verify_publication(source, env, evidence, spec, target, flags, mode, label):
    packages = ["./internal/filepublish", "./pkg/lockfile"]
    coverage = evidence / f"{label}-publication.cover"
    record(["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=6m", *flags, f"-covermode={mode}",
            f"-coverprofile={coverage}", *packages], source, env, evidence, f"{label}-publication", 540)
    scope = spec["native"][target]
    cases = tests_report(evidence, f"{label}-publication", scope["tests"])
    measured = coverage_report(coverage.read_bytes(), scope["coverageSites"])
    functions = capture(["go", "tool", "cover", "-func=" + str(coverage)], source, env, timeout=60)
    (evidence / f"{label}-publication-functions.txt").write_text(functions + "\n", encoding="utf-8")
    staging = spec.get("stagingNameFunction", "stagingName")
    names = (staging, "Encode") if label == "generation" else (staging,)
    for name in names:
        pattern = r"(?m)^[^\n]+?\s+" + re.escape(name) + r"\s+100\.0%$"
        require(re.search(pattern, functions) is not None, f"{label}: {name} statement coverage is incomplete")
    if target == "windows-amd64" and label == "save":
        reported = [entry for entry in measured["physicalUncovered"]
                    if entry["position"].startswith("github.com/light-speak/luxo/internal/filepublish/")]
        require(not reported, f"native Windows filepublish coverage lost: {reported}")
    record(["go", "vet", *packages, "./cmd/luxo"], source, env, evidence, f"{label}-vet", 360)
    return {"tree": spec["tree"], "publication": cases, "coverage": measured, "fullFunctions": names}


def events(raw):
    rows = [json.loads(line) for line in raw.splitlines() if line.strip()]
    require(rows and all(row.get("Package") == IMPORT for row in rows), "wrong CLI event package")
    return rows


def verify_green(raw, names, spec):
    rows = events(raw)
    failures = [row.get("Test") for row in rows if row["Action"] in ("fail", "skip")]
    require(not failures, f"native tests failed or skipped: {failures}")
    passed = Counter(row.get("Test") for row in rows if row["Action"] == "pass")
    tops = Counter({test: count for test, count in passed.items() if test and "/" not in test})
    require(tops == Counter(names) and passed[None] == 1, "wrong test inventory or missing unique package pass")
    recovery = {spec["redTest"] + "/" + name for name in spec["recoveryLeaves"]}
    process = {"TestGenerationPublicationRecoversAfterProcessExit/" + name
               for name in ("prepared", "partially_applied", "committed")}
    interruption = {"TestGenerationPublicationRecoversInterruptedStages/" + name for name in
                    ("staging", "local_stage_before_prepared", "prepared", "partially_published",
                     "all_outputs_published", "committed", "rolled_back")}
    changed = {spec["changedTest"] + "/" + kind for kind in ("gen", "compose")}
    leaves = recovery | process | interruption | changed
    require(all(passed[name] == 1 for name in leaves), "missing recovery leaf evidence")
    return {"topLevel": len(names), "recoveryLeaves": sorted(leaves), "skipped": [], "eventsSHA256": digest(raw)}


def verify_generation_coverage(raw, mode, expected, stat):
    lines = raw.decode("utf-8").splitlines()
    require(lines and lines[0] == "mode: " + mode, "wrong generation coverage mode")
    found, stat_blocks = set(), []
    point = stat["line"], stat["column"]
    for line in lines[1:]:
        block = re.fullmatch(re.escape(IMPORT) + r"/(\w+\.go):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)", line)
        if not block or not int(block[7]):
            continue
        found.add(block[1])
        if block[1] == stat["file"] and tuple(map(int, block.group(2, 3))) <= point < tuple(map(int, block.group(4, 5))):
            stat_blocks.append(line)
    require(set(expected) <= found, f"missing positive generation coverage: {sorted(set(expected) - found)}")
    require(len(stat_blocks) == 1, f"record stat did not execute exactly one coverage block: {stat}")
    return {"positiveRequiredFiles": sorted(expected), "coverageSHA256": digest(raw),
            "recordStat": stat | {"block": stat_blocks[0]}}


def verify_generation(source, env, evidence, spec, target, flags, mode):
    names = spec["tests"][target]
    coverage = evidence / "generation.cover"
    command = cli_test(names, flags)
    command[2:2] = [f"-covermode={mode}", f"-coverprofile={coverage}"]
    fixture = (INPUTS / "changed-outputs.go.txt").read_bytes()
    require(digest(fixture) == spec["changedFixtureSHA256"], "wrong changed-output test")
    target_path = source / "cmd/luxo/diagnostic_changed_outputs_test.go"
    with target_path.open("xb") as handle:
        handle.write(fixture)
    try:
        record(command, source, env, evidence, "generation", 540)
    finally:
        target_path.unlink()
    passed = verify_green((evidence / "generation.stdout").read_bytes(), names, spec)
    measured = verify_generation_coverage(coverage.read_bytes(), mode, spec["coverageFiles"], spec["recordStatCoverage"][target])
    record(["go", "tool", "cover", "-func=" + str(coverage)], source, env, evidence, "generation-cover-functions", 45)
    functions = (evidence / "generation-cover-functions.stdout").read_text(encoding="utf-8")
    for name in spec["syncFunctions"]:
        require(re.search(r"(?m)^.*\s+" + re.escape(name) + r"\s+100\.0%$", functions) is not None,
                f"file sync statement coverage is incomplete: {name}")
    return {"tree": spec["tree"], "selected": passed, "coverage": measured,
            "changedFixtureSHA256": spec["changedFixtureSHA256"], "coveredSyncFunctions": spec["syncFunctions"]}


def verify(source, workspace, evidence, env, manifest, target, runtime):
    caller = root_command(workspace, env)
    root = root_command(source, env)
    require(caller("rev-parse", "HEAD") == os.environ["GITHUB_SHA"]
            and caller("show", "-s", "--format=%P", "HEAD") == manifest["diagnosticParent"], "wrong diagnostic head or parent")
    require(root("rev-parse", "HEAD") == manifest["base"] and not root("status", "--porcelain"),
            "wrong base revision or dirty source")
    verify_tree(root, manifest["baseTree"])
    save_spec, gen_spec = manifest["save"], manifest["generation"]
    apply(root, runtime, "save", save_spec, manifest["baseTree"], save_spec["tree"])
    require(root("rev-parse", ":go.sum") == manifest["goSumBlob"], "unexpected Save dependency checksum change")
    names = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "CGO_ENABLED")
    go_env = capture(["go", "env", *names], source, env).splitlines()
    wanted_os, wanted_arch = target.split("-")
    wanted = [manifest["go"], wanted_os, wanted_arch, wanted_os, wanted_arch, env["CGO_ENABLED"]]
    require(go_env == wanted, f"wrong native Go toolchain: {go_env}")
    windows = target == "windows-amd64"
    if windows:
        shell = Path(os.environ["ProgramFiles"]) / "Git/bin/bash.exe"
        require(shell.is_file(), "expected native Git for Windows Bash")
        env["ATOMIC_SAVE_VOLUME"] = source.anchor
        disk = capture(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                        "[System.IO.DriveInfo]::new($env:ATOMIC_SAVE_VOLUME).DriveFormat"], source, env)
        require(disk == "NTFS", "expected native NTFS")
    else:
        require(os.geteuid() != 0, "expected non-root POSIX runner")
        shell = shutil.which("bash")
        require(shell is not None, "Bash unavailable")
        disk = "native POSIX filesystem"
    record([str(shell), "--noprofile", "--norc", "scripts/setup-modules.sh", "."],
           source, env, evidence, "workspace", 45)
    env["GOWORK"] = str(source / "go.work")
    flags, mode = ([], "set") if windows else (["-race"], "atomic")
    identity = {"base": manifest["base"], "diagnostic": os.environ["GITHUB_SHA"], "run": os.environ["GITHUB_RUN_ID"],
                "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "go": dict(zip(names, go_env)), "target": target,
                "machine": platform.platform(), "filesystem": disk, "race": bool(flags)}
    save(evidence / "native-identity.json", identity)
    save_result = verify_publication(source, env, evidence, save_spec, target, flags, mode, "save")
    record(cli_test(save_spec["cliTests"], flags), source, env, evidence, "save-cli", 540)
    save_result["cli"] = tests_report(evidence, "save-cli", save_spec["cliTests"])
    verify_tree(root, save_spec["tree"])
    save(evidence / "save-receipt.json", identity | save_result)
    apply(root, runtime, "generation", gen_spec, save_spec["tree"], gen_spec["tree"])
    require(root("rev-parse", ":go.mod") == save_spec["blobs"]["go.mod"]
            and root("rev-parse", ":go.sum") == manifest["goSumBlob"], "unexpected Generation dependency change")
    gen_result = verify_publication(source, env, evidence, gen_spec, target, flags, mode, "generation")
    gen_result["cli"] = verify_generation(source, env, evidence, gen_spec, target, flags, mode)
    verify_tree(root, gen_spec["tree"])
    save(evidence / "generation-receipt.json", identity | gen_result)
    return identity | {"saveTree": save_spec["tree"], "generationTree": gen_spec["tree"],
                       "manifestSHA256": digest((INPUTS / "manifest.json").read_bytes()),
                       "scope": "native correctness and physical coverage before ordinary release gates"}


def main():
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_REF") == BRANCH,
            "wrong hosted workflow")
    workspace = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = workspace / ".tmp"
    source = scratch / "atomic-save-product"
    evidence = scratch / "atomic-save-evidence"
    require(all(path.resolve() == path for path in (scratch, source, evidence)), "unexpected redirected scratch")
    manifest = json.loads((INPUTS / "manifest.json").read_bytes())
    target = os.environ["ATOMIC_SAVE_PLATFORM"]
    require(target in manifest["save"]["native"] and target in manifest["generation"]["tests"],
            "unsupported native matrix entry")
    workspace_files = (source / "go.work", source / "go.work.sum")
    require(all(not path.exists() and not path.is_symlink() for path in workspace_files), "existing Go workspace files")
    evidence.mkdir()
    try:
        with TemporaryDirectory(prefix="atomic-save-gen-runtime-", dir=scratch) as temporary:
            runtime = Path(temporary)
            paths = {name: str(runtime / name.lower()) for name in ("GOCACHE", "GOMODCACHE", "GOPATH", "GOTMPDIR", "TMPDIR")}
            for path in paths.values():
                Path(path).mkdir()
            env = {key: value for key, value in os.environ.items() if key not in ("GOOS", "GOARCH", "GOWORK", "GOROOT")}
            env.update(paths, TEMP=paths["TMPDIR"], TMP=paths["TMPDIR"], GOTOOLCHAIN="local", GOENV="off", GOFLAGS="",
                       GOWORK="off", CGO_ENABLED="0" if target == "windows-amd64" else "1")
            result = verify(source, workspace, evidence, env, manifest, target, runtime)
    finally:
        for path in workspace_files:
            if path.exists() or path.is_symlink():
                require(path.resolve() == path and path.is_file(), "unexpected workspace file")
                path.unlink()
    require(not runtime.exists(), "owned native build cache remains")
    fixture = source / ".tmp"
    if fixture.exists():
        require(fixture.resolve() == fixture and not list(fixture.iterdir()), "owned fixtures remain")
    save(evidence / "receipt.json", result | {"temporaryResourcesRemoved": True})


if __name__ == "__main__":
    main()
