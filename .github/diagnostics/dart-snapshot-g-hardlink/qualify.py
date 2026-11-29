"""Run one production SelectionBuild path on local Windows NTFS."""
from base64 import b64decode
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess

inputs = Path(__file__).resolve().parent
test_file = "test/selection_build_test.dart"
production_file = "package:luxo_client/src/builder/snapshot_topology.dart"


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def execute(command, cwd, env, timeout=30):
    result = subprocess.run(command, cwd=cwd, env=env, capture_output=True,
                            text=True, encoding="utf-8", errors="replace", timeout=timeout)
    if result.returncode:
        raise RuntimeError(f"{command} failed\n{result.stdout}\n{result.stderr}")
    return result.stdout


def verify_source(package, manifest):
    for path, expected in manifest["fileSHA256"].items():
        assert digest(package.parents[1] / path) == expected, path
    workflow = package.parents[1] / ".github/workflows/dart-release-windows.yml"
    selector, = re.findall(r"^\s+--name '(.+)'$", workflow.read_text(encoding="utf-8"), re.MULTILINE)
    assert re.fullmatch(selector, manifest["test"])
    topology = package / "lib/src/builder/snapshot_topology.dart"
    line = topology.read_text(encoding="utf-8").splitlines()[manifest["sourceLine"] - 1]
    assert "if (spelling != null) _unmanagedShape(" in line


def verify_evidence(events_file, coverage_file, manifest):
    events = [json.loads(line) for line in events_file.read_text(encoding="utf-8").splitlines()]
    assert events[-1]["type"] == "done" and events[-1]["success"]
    events_by_id = {event["test"]["id"]: event["test"] for event in events
                    if event["type"] == "testStart"}
    visible = [event for event in events if event["type"] == "testDone" and not event["hidden"]]
    done, = visible
    assert done["result"] == "success" and not done["skipped"]
    assert events_by_id[done["testID"]]["name"] == manifest["test"]

    document = json.loads(coverage_file.read_bytes())
    source, = [record for record in document["coverage"] if record["source"] == production_file]
    line = manifest["sourceLine"]
    def count(field):
        values = source[field]
        assert len(values) % 2 == 0
        return sum(value for location, value in zip(values[::2], values[1::2]) if location == line)
    statements, branches = count("hits"), count("branchHits")
    assert statements > 0 and branches > 0
    return {"test": manifest["test"], "line": line,
            "hits": statements, "branchHits": branches}


def main():
    assert platform.system() == "Windows" and platform.machine().lower() in ("amd64", "x86_64")
    assert os.environ["RUNNER_ENVIRONMENT"] == "github-hosted"
    workspace = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = workspace / ".tmp"
    checkout = scratch / "dart-hardlink-base"
    evidence = scratch / "dart-hardlink-evidence"
    temp = scratch / "dart-hardlink-temp"
    assert all(candidate.resolve() == candidate for candidate in (scratch, checkout, evidence, temp))
    package = checkout / "packages/dart"
    evidence.mkdir()
    temp.mkdir()
    env = dict(os.environ, TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp),
               PUB_CACHE=str(temp / "pub-cache"), LUXO_TEST_VOLUME=checkout.anchor)
    git = ["git", "--no-replace-objects", "-C", str(checkout)]
    manifest = json.loads((inputs / "manifest.json").read_bytes())
    patch = temp / "source.patch"
    encoded_patch = (inputs / "source.patch.b64").read_bytes()
    patch_bytes = b64decode(b"".join(encoded_patch.splitlines()), validate=True)
    patch.write_bytes(patch_bytes)
    lock = inputs / "pubspec.lock"
    assert digest(patch) == manifest["nativePatchSHA256"]
    assert digest(lock) == manifest["pubspecLockSHA256"]
    dart = shutil.which("dart")
    assert dart is not None
    try:
        assert execute(git + ["rev-parse", "HEAD"], checkout, env).strip() == manifest["checkout"]
        assert execute(git + ["status", "--porcelain"], checkout, env) == ""
        assert execute(git + ["rev-parse", "HEAD:packages/dart"], checkout, env).strip() == manifest["baseDartTree"]
        execute(git + ["apply", "--index", "--check", str(patch)], checkout, env)
        execute(git + ["apply", "--index", str(patch)], checkout, env)
        assert execute(git + ["diff", "--cached", "--name-only"], checkout, env).splitlines() == manifest["nativePatchPaths"]
        index = execute(git + ["write-tree"], checkout, env).strip()
        assert execute(git + ["rev-parse", f"{index}:packages/dart"], checkout, env).strip() == manifest["dartTree"]
        verify_source(package, manifest)
        sdk = execute([dart, "--version"], package, env).strip()
        assert re.match(r"Dart SDK version: 3\.13\.4 \(stable\).*\bwindows_x64\b", sdk)
        volume = execute(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                          "[System.IO.DriveInfo]::new($env:LUXO_TEST_VOLUME).DriveFormat"],
                         checkout, env).strip()
        assert volume == "NTFS"
        shutil.copyfile(lock, package / "pubspec.lock")
        execute([dart, "pub", "get", "--enforce-lockfile"], package, env, 180)
        assert digest(package / "pubspec.lock") == manifest["pubspecLockSHA256"]

        events = evidence / "events.jsonl"
        coverage = evidence / "coverage"
        test = manifest["test"]
        assert re.fullmatch(r"[a-z -]+", test)
        command = [dart, "test", "--concurrency=1", "--reporter", "json",
                   "--name", f"^{test}$", "--coverage", str(coverage),
                   "--branch-coverage", test_file]
        with events.open("wb") as writer, (evidence / "stderr.log").open("wb") as errors:
            subprocess.run(command, cwd=package, env=env, stdout=writer, stderr=errors,
                           check=True, timeout=180)
        raw = coverage / "test/selection_build_test.dart.vm.json"
        result = verify_evidence(events, raw, manifest)
        assert not any((checkout / ".tmp").iterdir())
        verify_source(package, manifest)
    finally:
        shutil.rmtree(temp)
        tool = package / ".dart_tool"
        if tool.exists():
            shutil.rmtree(tool)

    receipt = {"platform": platform.platform(), "sdk": sdk, "volume": volume,
               "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
               "diagnostic": os.environ["GITHUB_SHA"], "index": index,
               "candidate": manifest["productTree"], "dartTree": manifest["dartTree"],
               "manifestSHA256": digest(inputs / "manifest.json"), "eventsSHA256": digest(events),
               "coverageSHA256": digest(raw), "verified": result, "temporaryCacheRemoved": True}
    (evidence / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(receipt["verified"]), flush=True)


if __name__ == "__main__":
    main()
