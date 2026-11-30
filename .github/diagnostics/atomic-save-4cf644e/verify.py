"""Prequalify only the standalone Save layer on the pinned native runners."""
from gzip import decompress
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import os
import platform
import shutil
import subprocess


INPUTS = Path(__file__).resolve().parent
BRANCH = "refs/heads/diagnostics/atomic-save-4cf644e"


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


def verify(source, workspace, evidence, env, manifest, target, runtime):
    git = ["git", "--no-replace-objects", "-C", str(source)]
    caller = ["git", "--no-replace-objects", "-C", str(workspace)]
    root = lambda *args: capture(git + list(args), workspace, env)
    require(capture(caller + ["rev-parse", "HEAD"], workspace, env) == os.environ["GITHUB_SHA"]
            and capture(caller + ["show", "-s", "--format=%P", "HEAD"], workspace, env) == manifest["base"],
            "unexpected workflow source or parent")
    require(root("rev-parse", "HEAD") == manifest["base"]
            and root("write-tree") == manifest["baseTree"] and not root("status", "--porcelain"),
            "unexpected baseline checkout")
    packed = (INPUTS / "save.patch.gz").read_bytes()
    patch_bytes = decompress(packed)
    require(digest(packed) == manifest["bundleSHA256"] and digest(patch_bytes) == manifest["patchSHA256"],
            "source patch drift")
    patch = runtime / "save.patch"
    patch.write_bytes(patch_bytes)
    root("apply", "--index", "--check", "--whitespace=error-all", str(patch))
    root("apply", "--index", "--whitespace=error-all", str(patch))
    require(root("write-tree") == manifest["saveTree"]
            and root("diff", "--cached", "--name-only").splitlines() == manifest["paths"],
            "unexpected Save tree or changed paths")
    require(all(root("rev-parse", f":{path}") == blob for path, blob in manifest["blobs"].items()),
            "bad source blob")
    go_env = capture(["go", "env", "GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED"], source, env).splitlines()
    expected_go = ["go1.27.1", *target.split("-"), env["CGO_ENABLED"]]
    require(go_env == expected_go, f"wrong native Go toolchain: {go_env}")
    windows = target == "windows-amd64"
    if windows:
        shell = Path(os.environ["ProgramFiles"]) / "Git/bin/bash.exe"
        require(shell.is_file(), "the existing Git for Windows Bash is required")
        env["ATOMIC_SAVE_VOLUME"] = source.anchor
        disk = capture(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                        "[System.IO.DriveInfo]::new($env:ATOMIC_SAVE_VOLUME).DriveFormat"], source, env)
        require(disk == "NTFS", "expected the hosted NTFS fixture")
    else:
        require(os.geteuid() != 0, "test as the normal non-root hosted user")
        shell = shutil.which("bash")
        require(shell is not None, "Bash unavailable")
        disk = "native POSIX filesystem"
    record([str(shell), "--noprofile", "--norc", "scripts/setup-modules.sh", "."],
           source, env, evidence, "workspace", 45)
    env["GOWORK"] = str(source / "go.work")
    packages = ["./internal/filepublish", "./pkg/lockfile"]
    race = [] if windows else ["-race"]
    mode = "set" if windows else "atomic"
    covered = evidence / "publication.cover"
    scope = manifest["native"][target]
    record(["go", "test", "-json", "-count=1", "-timeout=6m", *race, f"-covermode={mode}",
            f"-coverprofile={covered}", *packages], source, env, evidence, "publication", 540)
    cases = tests_report(evidence, "publication", scope["tests"])
    coverage = coverage_report(covered.read_bytes(), scope["coverageSites"])
    if windows:
        reported = [entry for entry in coverage["physicalUncovered"]
                    if entry["position"].startswith("github.com/light-speak/luxo/internal/filepublish/")]
        require(not reported, f"native Windows filepublish coverage lost: {reported}")
    selector = "^(" + "|".join(manifest["cliTests"]) + ")$"
    record(["go", "test", "-json", "-count=1", "-timeout=6m", *race, "-run", selector, "./cmd/luxo"],
           source, env, evidence, "cli", 540)
    cli = tests_report(evidence, "cli", manifest["cliTests"])
    record(["go", "vet", *packages, "./cmd/luxo"], source, env, evidence, "vet", 360)
    require(root("write-tree") == manifest["saveTree"] and not root("diff", "--name-only"),
            "tracked product changed while testing")
    unexpected = []
    fixture_root = source / ".tmp"
    if fixture_root.exists():
        require(fixture_root.resolve() == fixture_root, "fixture root was redirected")
        unexpected = [path.name for path in fixture_root.iterdir()]
    require(not unexpected, f"fixtures remain: {unexpected}")
    return {"base": manifest["base"], "tree": manifest["saveTree"], "go": go_env, "machine": platform.platform(),
            "platform": target, "filesystem": disk, "race": bool(race), "publication": cases,
            "coverage": coverage, "cli": cli, "manifestSHA256": digest((INPUTS / "manifest.json").read_bytes())}


def main():
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_REF") == BRANCH,
            "wrong hosted workflow")
    workspace = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = workspace / ".tmp"
    source = scratch / "atomic-save-product"
    evidence = scratch / "atomic-save-evidence"
    require(all(path.resolve() == path for path in (scratch, source, evidence)), "unexpected redirected scratch")
    target = os.environ["ATOMIC_SAVE_PLATFORM"]
    manifest = json.loads((INPUTS / "manifest.json").read_bytes())
    require(target in manifest["native"], "unsupported native matrix entry")
    workspace_files = (source / "go.work", source / "go.work.sum")
    require(all(not path.exists() and not path.is_symlink() for path in workspace_files),
            "existing Go workspace files in the source checkout")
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
            result = verify(source, workspace, evidence, env, manifest, target, runtime)
    finally:
        for path in workspace_files:
            if path.exists() or path.is_symlink():
                require(path.resolve() == path and path.is_file(), "unexpected workspace file")
                path.unlink()
    require(not runtime.exists(), "owned native build cache remains")
    result.update({"diagnostic": os.environ["GITHUB_SHA"], "run": os.environ["GITHUB_RUN_ID"],
                   "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "temporaryResourcesRemoved": True,
                   "scope": "native correctness prequalification; no performance or coverage exemption"})
    (evidence / "receipt.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({key: result[key] for key in ("tree", "platform", "race")}), flush=True)


if __name__ == "__main__":
    main()
