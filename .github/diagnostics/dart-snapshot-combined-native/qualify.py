"""Bind the exact Dart Windows release selector to a real NTFS run."""

from base64 import b64decode
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess

INPUTS = Path(__file__).resolve().parent
SUITE = "dart-snapshot-combined-native"
BUILDER_URI = "package:luxo_client/src/builder/"


def digest(data):
    return sha256(data).hexdigest()


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def execute(command, directory, env, timeout=30):
    result = subprocess.run(command, cwd=directory, env=env, timeout=timeout,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=True)
    return result.stdout.decode("utf-8").strip()


def record(command, directory, env, output, name, timeout):
    stdout = output / f"{name}.stdout"
    with stdout.open("wb") as writer, (output / f"{name}.stderr").open("wb") as errors:
        subprocess.run(command, cwd=directory, env=env, stdout=writer, stderr=errors,
                       timeout=timeout, check=True)
    return stdout


def source_bytes(checkout, manifest):
    for path, expected in manifest["sourceSHA256"].items():
        require(digest((checkout / path).read_bytes()) == expected, f"unexpected source bytes: {path}")


def source_spec(checkout, manifest):
    source_bytes(checkout, manifest)
    files, selector = manifest["releaseFiles"], manifest["releaseSelector"]
    require(digest(selector.encode("utf-8")) == manifest["selectorSHA256"], "historical Windows selector changed")
    require(all(re.fullmatch(selector, name) for _, name in manifest["expectedTests"]),
            "Windows release selector dropped a pinned test")
    return files, selector


def hosted_paths():
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_REF") == f"refs/heads/diagnostics/{SUITE}", "wrong hosted diagnostic")
    root = Path(os.environ["GITHUB_WORKSPACE"]).resolve(strict=True)
    scratch = root / ".tmp"
    checkout = scratch / f"{SUITE}-base"
    evidence = scratch / f"{SUITE}-evidence"
    runtime = scratch / f"{SUITE}-tmp"
    require(all(path.resolve() == path for path in (scratch, checkout, evidence, runtime)),
            "unexpected reparse path in the temporary workspace")
    return checkout, evidence, runtime


def verify_tests(events, required, files):
    suites, starts, observed, done = {}, {}, [], []
    for event in map(json.loads, events.decode("utf-8").splitlines()):
        if event["type"] == "suite":
            suite = event["suite"]
            require(suite["platform"] == "vm", "unexpected non-VM suite")
            suites[suite["id"]] = suite["path"].replace("\\", "/")
        elif event["type"] == "testStart":
            test = event["test"]
            starts[test["id"]] = test
        elif event["type"] == "testDone" and not event["hidden"]:
            test = starts[event["testID"]]
            require(event["result"] == "success" and not event["skipped"],
                    f"failed or skipped release test: {test['name']}")
            observed.append([suites[test["suiteID"]], test["name"]])
        elif event["type"] == "done":
            done.append(event["success"])
    require(done == [True], "release test event stream did not finish successfully")
    require(set(suites.values()) == set(files), "release suite files differ from the pinned list")
    require(sorted(observed) == required, "release test inventory differs from the pinned list")
    return digest(("\n".join(sorted(name for _, name in observed)) + "\n").encode("utf-8"))


def scan_coverage(reports, wanted):
    merged = {name: {field: {} for field in ("hits", "branchHits")} for name in wanted}
    for raw in reports:
        document = json.loads(raw)
        require(document.get("type") == "CodeCoverage", "expected a Dart VM coverage report")
        for record in document["coverage"]:
            for name, groups in merged.items():
                if record["source"] != BUILDER_URI + name:
                    continue
                for field, combined in groups.items():
                    pairs = record.get(field, [])
                    require(len(pairs) % 2 == 0 and len(pairs[::2]) == len(set(pairs[::2])),
                            f"invalid VM positions: {name} {field}")
                    for line, count in zip(pairs[::2], pairs[1::2]):
                        require(isinstance(line, int) and line > 0 and isinstance(count, int) and count >= 0,
                                f"invalid VM position count: {name} {field}")
                        combined[line] = combined.get(line, 0) + count
    return merged


def verify_coverage(reports, minimum, added):
    merged = scan_coverage(reports, minimum.keys() | added.keys())
    for name, groups in minimum.items():
        for field, expected in groups.items():
            seen = merged[name][field]
            missing = sorted(set(expected["all"]) - seen.keys())
            require(not missing, f"{name} {field} lost reported physical positions: {missing}")
            missed = [line for line in expected["positive"] if seen.get(line, 0) <= 0]
            require(not missed, f"{name} {field} lost native coverage: {missed}")
    for name, groups in added.items():
        for field, positions in groups.items():
            missed = [line for line in positions if merged[name][field].get(line, 0) <= 0]
            require(not missed, f"{name} {field} did not reach required production positions: {missed}")
    return {name: {field: {"all": sorted(counts), "positive": sorted(p for p, n in counts.items() if n)}
                   for field, counts in groups.items()} for name, groups in merged.items()}


def bind_posix_descriptor(checkout, runtime, git, env, manifest, windows_tree):
    descriptor = manifest["posixDescriptor"]
    require(windows_tree == descriptor["windowsTree"], "wrong Windows-fixed intermediate tree")
    require(execute(git + ["rev-parse", windows_tree + ":packages/dart"], checkout, env)
            == descriptor["windowsDartTree"], "wrong Windows-fixed intermediate Dart tree")
    source = checkout / descriptor["sourcePath"]
    require(digest(source.read_bytes()) == descriptor["beforeSHA256"], "wrong POSIX descriptor input")
    encoded = (INPUTS / "posix-descriptor.patch.b64").read_bytes()
    require(digest(encoded) == descriptor["patchTransportSHA256"], "encoded POSIX descriptor overlay changed")
    overlay = b64decode(b"".join(encoded.split()), validate=True)
    require(digest(overlay) == descriptor["patchSHA256"], "POSIX descriptor overlay changed")
    patch = runtime / "posix-descriptor.patch"
    with patch.open("xb") as transport:
        transport.write(overlay)
    execute(git + ["apply", "--check", "--index", str(patch)], checkout, env)
    execute(git + ["apply", "--index", str(patch)], checkout, env)
    tree = execute(git + ["write-tree"], checkout, env)
    require(execute(git + ["diff", "--no-renames", "--name-only", windows_tree, tree], checkout, env).splitlines()
            == [descriptor["sourcePath"]], "POSIX descriptor overlay moved outside the reviewed file")
    require(digest(source.read_bytes()) == descriptor["afterSHA256"], "wrong applied POSIX descriptor source")
    return tree


def bind_posix_held_fd(checkout, runtime, git, env, manifest, c2_tree):
    held_fd = manifest["posixHeldFd"]
    require(c2_tree == held_fd["baseRoot"] and execute(
        git + ["rev-parse", c2_tree + ":packages/dart"], checkout, env,
    ) == held_fd["baseDartTree"], "wrong C2 held-descriptor input tree")
    for path, binding in held_fd["sourceBytes"].items():
        require(digest((checkout / path).read_bytes()) == binding["before"], f"changed C2 source: {path}")
    encoded = (INPUTS / "posix-held-fd.patch.b64").read_bytes()
    require(digest(encoded) == held_fd["patchTransportSHA256"], "encoded held-descriptor overlay changed")
    overlay = b64decode(b"".join(encoded.split()), validate=True)
    require(digest(overlay) == held_fd["patchSHA256"], "held-descriptor overlay changed")
    patch = runtime / "posix-held-fd.patch"
    with patch.open("xb") as transport:
        transport.write(overlay)
    execute(git + ["apply", "--check", "--index", str(patch)], checkout, env)
    execute(git + ["apply", "--index", str(patch)], checkout, env)
    tree = execute(git + ["write-tree"], checkout, env)
    require(execute(git + ["diff", "--no-renames", "--name-only", c2_tree, tree], checkout, env).splitlines()
            == held_fd["paths"], "held-descriptor overlay left the reviewed source scope")
    for path, binding in held_fd["sourceBytes"].items():
        require(digest((checkout / path).read_bytes()) == binding["candidate"], f"changed C6 source: {path}")
    return tree


def bind_checkout(checkout, runtime, git, env, manifest):
    patch = runtime / "source.patch"
    encoded = (INPUTS / "source.patch.b64").read_bytes()
    require(digest(encoded) == manifest["candidatePatchTransportSHA256"], "encoded patch changed")
    source_patch = b64decode(b"".join(encoded.split()), validate=True)
    lock = INPUTS / "pubspec.lock"
    require(digest(source_patch) == manifest["candidatePatchSHA256"], "candidate patch changed")
    require(digest(lock.read_bytes()) == manifest["lockSHA256"], "Dart lockfile changed")
    require(execute(git + ["rev-parse", "HEAD"], checkout, env) == manifest["checkout"],
            "wrong source checkout")
    require(execute(git + ["rev-parse", "HEAD^{tree}"], checkout, env) == manifest["checkoutTree"],
            "wrong source checkout tree")
    require(execute(git + ["rev-parse", "HEAD:packages/dart"], checkout, env) == manifest["checkoutDartTree"],
            "wrong baseline Dart subtree")
    require(not execute(git + ["status", "--porcelain"], checkout, env), "checkout already has changes")
    with patch.open("xb") as transport:
        transport.write(source_patch)
    execute(git + ["apply", "--check", "--index", str(patch)], checkout, env)
    execute(git + ["apply", "--index", str(patch)], checkout, env)
    paths = execute(git + ["diff", "--cached", "--name-only"], checkout, env).splitlines()
    require(paths == manifest["sourcePaths"], "candidate left the pinned source scope")
    tree = execute(git + ["write-tree"], checkout, env)
    require(tree == manifest["priorCandidateIndex"], "unexpected prior candidate index")
    encoded_overlay = (INPUTS / "windows-enumeration.patch.b64").read_bytes()
    require(digest(encoded_overlay) == manifest["windowsEnumerationTransportSHA256"], "encoded overlay changed")
    overlay_bytes = b64decode(b"".join(encoded_overlay.split()), validate=True)
    require(digest(overlay_bytes) == manifest["windowsEnumerationPatchSHA256"], "overlay changed")
    overlay = runtime / "windows-enumeration.patch"
    with overlay.open("xb") as transport:
        transport.write(overlay_bytes)
    execute(git + ["apply", "--check", "--index", str(overlay)], checkout, env)
    execute(git + ["apply", "--index", str(overlay)], checkout, env)
    require(execute(git + ["diff", "--cached", "--name-only"], checkout, env).splitlines()
            == manifest["sourcePaths"], "overlay left the pinned source scope")
    windows_tree = execute(git + ["write-tree"], checkout, env)
    c2_tree = bind_posix_descriptor(checkout, runtime, git, env, manifest, windows_tree)
    tree = bind_posix_held_fd(checkout, runtime, git, env, manifest, c2_tree)
    require(tree == manifest["candidateIndex"], "unexpected candidate index")
    require(execute(git + ["rev-parse", tree + ":packages/dart"], checkout, env) == manifest["dartTree"],
            "unexpected candidate Dart tree")
    return tree, lock


def main():
    require(platform.system() == "Windows" and platform.machine().lower() in ("amd64", "x86_64"),
            "expected Windows x64")
    checkout, evidence, runtime = hosted_paths()
    evidence.mkdir()
    runtime.mkdir()
    env = dict(os.environ, TEMP=str(runtime), TMP=str(runtime), TMPDIR=str(runtime),
               PUB_CACHE=str(runtime / "pub-cache"), LUXO_TEST_VOLUME=checkout.anchor)
    git = ["git", "--no-replace-objects", "-C", str(checkout)]
    package = checkout / "packages/dart"
    dart_tool = package / ".dart_tool"
    manifest = json.loads((INPUTS / "manifest.json").read_bytes())
    try:
        index, lock = bind_checkout(checkout, runtime, git, env, manifest)
        files, selector = source_spec(checkout, manifest)
        dart = Path(shutil.which("dart") or "").resolve()
        require(dart.is_file(), "Dart SDK executable not found")
        sdk = execute([str(dart), "--version"], package, env)
        require(sdk.startswith(f"Dart SDK version: {manifest['sdkVersion']} (stable) ")
                and sdk.endswith(f'on "{manifest["dartABI"]}"'), "unexpected Dart SDK version or ABI")
        revision = (dart.parent.parent / "revision").read_text(encoding="utf-8").strip()
        require(revision == manifest["sdkRevision"], "unexpected Dart SDK revision")
        volume = execute(["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
                          "[System.IO.DriveInfo]::new($env:LUXO_TEST_VOLUME).DriveFormat"], checkout, env)
        require(volume == "NTFS", "expected local NTFS")
        shutil.copyfile(lock, package / "pubspec.lock")
        dart_command = [str(dart)]
        record(dart_command + ["pub", "get", "--enforce-lockfile"], package, env, evidence, "locked-pub-get", 180)
        require(digest((package / "pubspec.lock").read_bytes()) == manifest["lockSHA256"],
                "Dart package resolution changed the lock")
        record(dart_command + ["analyze", "--fatal-infos"], package, env, evidence, "analyze", 180)
        coverage = evidence / "raw-windows-release-coverage"
        events = record(dart_command + ["test", "--concurrency=1", "--reporter=json", "--branch-coverage",
                        f"--coverage={coverage}", *files, "--name", selector],
                        package, env, evidence, "windows-release", 600)
        test_names = verify_tests(events.read_bytes(), manifest["expectedTests"], files)
        require(test_names == manifest["expectedNamesSHA256"], "test name digest differs")
        required = {f"{name}.vm.json" for name in files}
        actual = {report.relative_to(coverage).as_posix() for report in coverage.rglob("*.vm.json")}
        require(required == actual, f"unexpected set of raw VM reports: {sorted(actual)}")
        raw = {name: (coverage / name).read_bytes() for name in sorted(actual)}
        verified = verify_coverage(raw.values(), manifest["minimumNativePositions"], manifest["addedPhysicalPositions"])
        patch_status = execute(git + ["status", "--porcelain", "--untracked-files=no"], checkout, env)
        require(all(line.startswith(("M  ", "A  ")) for line in patch_status.splitlines()),
                "candidate changed while verifying")
        require(execute(git + ["write-tree"], checkout, env) == index, "index changed while verifying")
        source_spec(checkout, manifest)
        fixture = checkout / ".tmp"
        require(not fixture.exists() or (fixture.resolve() == fixture and not any(fixture.iterdir())),
                "test scratch contains leftover fixtures")
    finally:
        try:
            if dart_tool.exists() or dart_tool.is_symlink():
                require(dart_tool.resolve() == dart_tool, "unexpected package cache path")
                shutil.rmtree(dart_tool)
        finally:
            shutil.rmtree(runtime)

    summary = {
        "checkout": manifest["checkout"], "index": index, "dartTree": manifest["dartTree"],
        "canonicalCandidate": manifest["canonicalCandidate"], "sdk": sdk, "sdkRevision": revision,
        "platform": platform.platform(), "volume": volume, "run": os.environ["GITHUB_RUN_ID"],
        "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "diagnostic": os.environ["GITHUB_SHA"],
        "manifestSHA256": digest((INPUTS / "manifest.json").read_bytes()), "tests": len(manifest["expectedTests"]),
        "skipped": 0, "eventsSHA256": digest(events.read_bytes()), "namesSHA256": test_names,
        "rawCoverageSHA256": {name: digest(data) for name, data in raw.items()}, "physicalCoverage": verified,
        "priorNativeRelease": manifest["priorNativeRelease"], "priorHardLink": manifest["priorHardLink"],
        "priorNativeH": manifest["priorNativeH"],
        "sourcePosixDescriptor": manifest["posixDescriptor"],
        "sourcePosixHeldFd": manifest["posixHeldFd"],
        "priorWindowsFixedNative": manifest["priorWindowsFixedNative"], "priorC2Native": manifest["priorC2Native"],
        "priorC3Native": manifest["priorC3Native"],
        "temporaryCacheRemoved": True,
    }
    (evidence / "receipt.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({key: summary[key] for key in ("tests", "skipped", "dartTree", "sdk", "volume")}), flush=True)


if __name__ == "__main__":
    main()
