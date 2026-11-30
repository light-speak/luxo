"""Run the original atomic Save native tests and physical coverage on exact S2."""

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
BRANCH = "refs/heads/diagnostics/atomic-save-anchored"
PACKAGES = ["./internal/filepublish", "./pkg/lockfile"]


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


def save(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def root_command(source, env):
    git = ["git", "--no-replace-objects", "-C", str(source)]
    return lambda *args: capture(git + list(args), source, env)


def verify_tree(root, tree):
    require(root("write-tree") == tree and not root("diff", "--name-only"), "tracked source or index changed")


def apply_layers(root, runtime, manifest):
    before = manifest["source"]["mainTree"]
    verify_tree(root, before)
    for layer in manifest["sourceLayers"]:
        bundle = layer["bundle"]
        packed = (INPUTS / bundle).read_bytes()
        patch = decompress(packed)
        require(digest(packed) == manifest["inputsSHA256"][bundle] and digest(patch) == layer["patchSHA256"],
                f"{bundle}: changed exact source payload")
        path = runtime / bundle.removesuffix(".gz")
        with path.open("xb") as output:
            output.write(patch)
        args = ["apply", "--index", "--whitespace=error-all"]
        root(*args, "--check", str(path))
        root(*args, str(path))
        after = layer["tree"]
        verify_tree(root, after)
        require(root("diff", "--no-renames", "--name-only", before, after).splitlines() == layer["paths"],
                f"{bundle}: patch crossed its product scope")
        before = after
    require(before == manifest["source"]["candidateTree"], "wrong candidate tree")
    require(root("rev-parse", ":go.mod", ":go.sum").splitlines() == manifest["source"]["candidateModuleBlobs"],
            "unexpected Save module graph")


def tests_report(evidence, required):
    raw = (evidence / "save-publication.stdout").read_bytes()
    events = [json.loads(line) for line in raw.splitlines()]
    passed = {row["Test"] for row in events if row["Action"] == "pass" and row.get("Test")}
    skips = sorted(row["Test"] for row in events if row["Action"] == "skip" and row.get("Test"))
    missing = sorted(set(required) - passed)
    require(not missing and not skips and all(row["Action"] != "fail" for row in events),
            f"missing required tests {missing}, skipped {skips}")
    package_passes = {row["Package"] for row in events if row["Action"] == "pass" and not row.get("Test")}
    require(package_passes == {"github.com/light-speak/luxo/" + name.removeprefix("./") for name in PACKAGES},
            "incomplete passed package set")
    return {"passEvents": sum(row["Action"] == "pass" and bool(row.get("Test")) for row in events),
            "passedRequired": sorted(required), "skipped": skips, "eventsSHA256": digest(raw)}


def coverage_report(raw, required, mode):
    lines = raw.decode().splitlines()
    require(lines and lines[0] == "mode: " + mode, "wrong coverage mode")
    covered, missed, totals = set(), [], Counter()
    for line in lines[1:]:
        position, statements, hits = line.split()
        path = position.split(":", 1)[0]
        totals[path] += int(statements)
        if int(hits):
            covered.add(position)
        else:
            missed.append({"position": position, "statements": int(statements)})
    missing = sorted(set(required) - covered)
    require(not missing, f"physical coverage lost: {missing}")
    return {"mode": mode, "coverageSHA256": digest(raw), "observedStatementsByFile": totals,
            "physicalUncovered": missed, "verifiedFloorSites": len(required)}


def verify_publication(source, env, evidence, scope, target, flags, mode):
    coverage = evidence / "save-publication.cover"
    record(["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=6m", *flags, f"-covermode={mode}",
            f"-coverprofile={coverage}", *PACKAGES], source, env, evidence, "save-publication", 540)
    cases = tests_report(evidence, scope["tests"])
    measured = coverage_report(coverage.read_bytes(), scope["coverageSites"], mode)
    absent = scope.get("platformFilesAbsent", ())
    require(not any(path in measured["observedStatementsByFile"] for path in absent),
            "unexpected physical coverage for a different platform source file")
    functions = capture(["go", "tool", "cover", "-func=" + str(coverage)], source, env, timeout=60)
    (evidence / "save-publication-functions.txt").write_text(functions + "\n", encoding="utf-8")
    for name in scope["fullyCoveredFunctions"]:
        pattern = r"(?m)^[^\n]+?\s+" + re.escape(name) + r"\s+100\.0%$"
        require(re.search(pattern, functions) is not None, f"{name}: incomplete statement coverage")
    if target == "windows-amd64":
        reported = [entry for entry in measured["physicalUncovered"]
                    if entry["position"].startswith("github.com/light-speak/luxo/internal/filepublish/")]
        require(not reported, f"native Windows filepublish coverage lost: {reported}")
    record(["go", "vet", *PACKAGES], source, env, evidence, "save-vet", 360)
    return {"publication": cases, "coverage": measured, "fullFunctions": scope["fullyCoveredFunctions"]}


def verify(source, workspace, evidence, env, manifest, target, scope, runtime, binding_sha):
    caller = root_command(workspace, env)
    root = root_command(source, env)
    require(caller("rev-parse", "HEAD") == os.environ["GITHUB_SHA"]
            and caller("show", "-s", "--format=%P", "HEAD") == manifest["diagnosticParent"],
            "wrong diagnostic head or parent")
    require(root("rev-parse", "HEAD") == manifest["source"]["main"] and not root("status", "--porcelain"),
            "wrong base revision or dirty source")
    apply_layers(root, runtime, manifest)
    names = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "CGO_ENABLED")
    go_env = capture(["go", "env", *names], source, env).splitlines()
    wanted_os, wanted_arch = target.split("-")
    wanted = [manifest["go"]["GOVERSION"], wanted_os, wanted_arch, wanted_os, wanted_arch, env["CGO_ENABLED"]]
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
    identity = {"base": manifest["source"]["main"], "candidateTree": manifest["source"]["candidateTree"],
                "diagnostic": os.environ["GITHUB_SHA"], "run": os.environ["GITHUB_RUN_ID"],
                "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "go": dict(zip(names, go_env)), "target": target,
                "machine": platform.platform(), "filesystem": disk, "race": bool(flags),
                "manifestSHA256": binding_sha,
                "nativeFloorSHA256": manifest["nativeCoverageFloorSHA256"]}
    save(evidence / "native-identity.json", identity)
    result = verify_publication(source, env, evidence, scope, target, flags, mode)
    verify_tree(root, manifest["source"]["candidateTree"])
    return identity | result


def main(branch=BRANCH, binding_name="binding.json", floor_name="native-coverage.json.gz"):
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_REF") == branch,
            "wrong hosted workflow")
    workspace = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = workspace / ".tmp"
    source = scratch / "atomic-save-product"
    evidence = scratch / "atomic-save-evidence"
    require(all(path.resolve() == path for path in (scratch, source, evidence)), "unexpected redirected scratch")
    binding = (INPUTS / binding_name).read_bytes()
    manifest = json.loads(binding)
    floor = (INPUTS / floor_name).read_bytes()
    require(digest(floor) == manifest["nativeCoverageFloorSHA256"], "wrong physical coverage input")
    native = json.loads(decompress(floor))
    target = os.environ["ATOMIC_SAVE_PLATFORM"]
    require(target in native, "unsupported native matrix entry")
    workspace_files = (source / "go.work", source / "go.work.sum")
    require(all(not path.exists() and not path.is_symlink() for path in workspace_files), "existing Go workspace files")
    evidence.mkdir()
    try:
        with TemporaryDirectory(prefix="atomic-save-runtime-", dir=scratch) as temporary:
            runtime = Path(temporary)
            paths = {name: str(runtime / name.lower()) for name in ("GOCACHE", "GOMODCACHE", "GOPATH", "GOTMPDIR", "TMPDIR")}
            for path in paths.values():
                Path(path).mkdir()
            env = {key: value for key, value in os.environ.items() if key not in ("GOOS", "GOARCH", "GOWORK", "GOROOT")}
            env.update(paths, TEMP=paths["TMPDIR"], TMP=paths["TMPDIR"], GOTOOLCHAIN="local", GOENV="off", GOFLAGS="",
                       GOWORK="off", CGO_ENABLED="0" if target == "windows-amd64" else "1")
            result = verify(source, workspace, evidence, env, manifest, target, native[target], runtime, digest(binding))
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        (evidence / "failure.txt").write_text(str(error) + "\n", encoding="utf-8")
        raise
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
