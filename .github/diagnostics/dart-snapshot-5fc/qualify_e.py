"""Replay the exact snapshot candidate on hosted Linux and NTFS."""

import argparse
from base64 import b64decode
import json
import os
from pathlib import Path
import platform
import runpy
import shutil
import signal
import subprocess
import tempfile
from zipfile import ZipFile

here = Path(__file__).resolve().parent
base = runpy.run_path(str(here / "qualify.py"))
linux = runpy.run_path(str(here / "qualify_linux.py"))
require, git, digest = (base[key] for key in ("require", "git", "digest"))
parent = "566648e51c3500126acb0551aa9d7d3e01c3dbf5"
branch = "refs/heads/diagnostics/dart-snapshot-5fc-linux-e"
product_base = "1c5d134313eb028b16e212b09fb36e5e13bf22fc"
base_tree = "e2128b06102eb308112706b45345e7a3600e5426"
product_tree = "bd6f3d9779e0e12487dd37b78efee1a1deff11e6"
dart_tree = "d0935fba010b56c814d5042534572aabf2f0033d"
patch_sha = "8edd362848bcdbec0f3a59e629ac562fe0fd2f22969d9bd04c422002d0243b61"
manifest_sha = "1d3968952cb7be11c105bfd2acdd437f18fbb8ff28055a53f222d295d1555134"
e_files = ("qualify_e.py", "e-product.patch.b64", "e-full-sdk.json")
windows_uri = "package:luxo_client/src/builder/snapshot_windows.dart"
directory_uri = "package:luxo_client/src/builder/snapshot_directory.dart"
windows_release_run = 46187089416
linux_close_run = 46193282391
hard_link_test = ("test/selection_build_test.dart", "snapshot refresh preserves an ambiguous hard-linked alias")
web_files = tuple(f"test/{name}_test.dart" for name in (
    "int64", "int64_codec", "int64_json", "socket_web", "uint64", "error_response",
    "json_parameters", "http_protocol", "codec_metadata", "codec", "codec_text", "unicode",
))


def assets(repo, offline):
    head = git(repo, "rev-parse", "HEAD").decode().strip()
    if offline:
        require(head == parent, "offline staging requires the published diagnostic parent")
    else:
        parents = git(repo, "rev-list", "--parents", "-n", "1", "HEAD").decode().split()
        require(parents == [head, parent] and os.environ.get("GITHUB_EVENT_NAME") == "push"
                and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
                and os.environ.get("GITHUB_REF") == branch and os.environ.get("GITHUB_SHA") == head,
                "expected the next hosted snapshot diagnostic commit")
        changes = set(git(repo, "diff", "--no-renames", "--name-status", parent, head).decode().splitlines())
        expected = {f"M\t{base['WORKFLOW']}", f"M\t{base['FIXTURE']}/qualify_e.py"}
        require(changes == expected, "unexpected diagnostic scope")
        files = [base["WORKFLOW"]] + [f"{base['FIXTURE']}/{name}" for name in (
            *e_files, "qualify.py", "qualify_linux.py", "pubspec.lock",
        )]
        for name in files:
            require((repo / name).read_bytes() == git(repo, "show", f"{head}:{name}"), f"checkout differs: {name}")
    folder = repo / base["FIXTURE"]
    lock = (folder / "pubspec.lock").read_bytes()
    patch = b64decode(b"".join((folder / "e-product.patch.b64").read_bytes().split()), validate=True)
    manifest = (folder / "e-full-sdk.json").read_bytes()
    require(digest(lock) == base["LOCK_SHA"] and digest(patch) == patch_sha and digest(manifest) == manifest_sha,
            "unexpected patch, test list or Dart lock digest")
    return head, lock, patch, json.loads(manifest)


def stage(repo, scratch, patch, lock):
    require(git(repo, "rev-parse", "HEAD", "HEAD^{tree}").decode().splitlines() == [product_base, base_tree],
            "unexpected pinned product base")
    index = scratch / "candidate.index"
    change = scratch / "candidate.patch"
    change.write_bytes(patch)
    git(repo, "read-tree", product_base, index=index)
    git(repo, "apply", "--cached", "--check", "--binary", str(change), index=index)
    git(repo, "apply", "--cached", "--binary", str(change), index=index)
    tree = git(repo, "write-tree", index=index).decode().strip()
    require(tree == product_tree and git(repo, "rev-parse", f"{tree}:packages/dart").decode().strip() == dart_tree,
            "unexpected Dart candidate tree")
    archive = scratch / "source.zip"
    git(repo, "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=zip", f"--output={archive}", tree)
    source = scratch / "src"
    with ZipFile(archive) as bundle:
        tracked = {name.decode() for name in git(repo, "ls-tree", "-r", "--name-only", "-z", tree).split(b"\0") if name}
        packed = {entry.filename for entry in bundle.infolist() if not entry.is_dir()}
        require(tracked == packed, "archive differs from the tracked product paths")
        bundle.extractall(source)
        hashes = {name: digest(bundle.read(name)) for name in sorted(tracked)}
    package = source / "packages/dart"
    (package / "pubspec.lock").write_bytes(lock)
    verify_inputs(source, hashes)
    return package, hashes


def verify_inputs(source, hashes):
    for name, expected in hashes.items():
        path = source / name
        require(path.is_file() and not path.is_symlink() and digest(path.read_bytes()) == expected,
                f"pinned input changed: {name}")
    lock = source / "packages/dart/pubspec.lock"
    require(digest(lock.read_bytes()) == base["LOCK_SHA"], "Dart lock changed")


def report_tests(path):
    suites, starts, events = {}, {}, []
    done = []
    for line in path.read_bytes().splitlines():
        row = json.loads(line)
        kind = row["type"]
        if kind == "suite":
            suite = row["suite"]
            require(suite["id"] not in suites, "duplicate test suite ID")
            suites[suite["id"]] = (suite["path"].replace("\\", "/"), suite["platform"])
        elif kind == "testStart":
            test = row["test"]
            require(test["id"] not in starts, "duplicate test ID")
            starts[test["id"]] = test
        elif kind == "testDone" and not row["hidden"]:
            test = starts[row["testID"]]
            filename, _target = suites[test["suiteID"]]
            events.append((filename, test["name"], row["result"], row["skipped"]))
        elif kind == "done":
            done.append(row["success"])
    require(done == [True], "missing successful Dart JSON done event")
    failed = [(file, name) for file, name, status, _skip in events if status != "success"]
    require(not failed, f"Dart test failures: {failed}")
    return suites, events


def case_alias_probe(workspace):
    require(workspace == workspace.resolve(strict=True), "expected the actual selection fixture root")
    identity = base["stat_tuple"](workspace)
    with tempfile.TemporaryDirectory(prefix="case-alias-", dir=workspace) as folder:
        folder = Path(folder)
        (folder / "Shape").write_bytes(b"")
        original = (folder / "Shape").lstat()
        require(original.st_dev == identity[0], "case alias probe crossed devices")
        try:
            alias = (folder / "shape").lstat()
        except FileNotFoundError:
            return {"workspace": identity, "aliases": False}
        require(os.path.samestat(original, alias), "case alias probe resolved to an unrelated file")
        return {"workspace": identity, "aliases": True}


def require_case_alias_skip(path):
    rows = [json.loads(line) for line in path.read_bytes().splitlines()]
    suites = {row["suite"]["id"] for row in rows if row["type"] == "suite" and
              row["suite"]["path"] == hard_link_test[0] and row["suite"]["platform"] == "vm"}
    tests = [row["test"]["id"] for row in rows if row["type"] == "testStart" and
             row["test"]["suiteID"] in suites and row["test"]["name"] == hard_link_test[1] and
             row["test"]["metadata"]["skip"] is False]
    reasons = [row["message"] for row in rows if row["type"] == "print" and row.get("messageType") == "skip" and
               row["testID"] in tests]
    require(len(suites) == len(tests) == 1 and reasons == ["requires native case aliases"],
            "wrong dynamic skip for the hard-link alias test")


def verify_full(path, manifest, system, aliases=None):
    suites, events = report_tests(path)
    expected = {(name, "vm") for name in manifest["vmSuiteFiles"]}
    require(set(suites.values()) == expected and len(suites) == len(expected), "Dart VM file list differs")
    names = sorted((file, name) for file, name, _status, _skip in events)
    observed = digest("".join(f"{file}\0{name}\n" for file, name in names).encode())
    require(observed == manifest["vmNamesSHA256"] and len(names) == manifest["vmTestCount"]
            and len(set(names)) == len(names), "Dart VM test inventory differs")
    skipped = sorted((file, name) for file, name, _status, skip in events if skip)
    expected_skips = [tuple(pair) for pair in manifest["expectedSkip"][system]]
    if system == "Linux":
        require(type(aliases) is bool and hard_link_test in names and hard_link_test not in expected_skips,
                "missing case alias fixture capability or hard-link test")
        if not aliases:
            require_case_alias_skip(path)
            expected_skips.append(hard_link_test)
    require(skipped == sorted(expected_skips), f"Dart VM skips differ: {skipped}")
    return {"passed": len(names) - len(skipped), "skipped": skipped, "namesSHA256": observed}


def verify_platform(package, env, output):
    system = platform.system()
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted", "expected a GitHub-hosted runner")
    if system == "Linux":
        require(platform.machine() == "x86_64" and platform.freedesktop_os_release().get("VERSION_ID") == "24.04"
                and os.geteuid() != 0, "expected an unprivileged Ubuntu 24.04 x64 runner")
        return {"system": system}
    require(system == "Windows" and platform.machine().lower() in ("amd64", "x86_64"), "expected Windows x64")
    volume = base["record_command"](
        ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
         "[System.IO.DriveInfo]::new($env:LUXO_TEST_VOLUME).DriveFormat"],
        package, env | {"LUXO_TEST_VOLUME": package.anchor}, output, "fixture-volume", 30,
    ).read_text(encoding="utf-8").strip()
    require(volume == "NTFS", f"expected local NTFS, found {volume}")
    return {"system": system, "fixtureFilesystem": volume}


def sdk_environment(scratch, package, env, output):
    source = package.parents[1]
    go = shutil.which("go")
    node = shutil.which("node")
    require(go is not None and node is not None, "missing Go or Node for the Dart fixture suite")
    tool_env = env | {"GOWORK": "off", "GOENV": "off", "GOTOOLCHAIN": "local",
                      "GOFLAGS": "-modcacherw", "GOCACHE": str(scratch / "go-cache"), "GOPATH": str(scratch / "go-path"),
                      "GOMODCACHE": str(scratch / "go-mod"), "GOTMPDIR": env["TMPDIR"]}
    record = base["record_command"]
    go_version = record([go, "env", "GOVERSION"], source, tool_env, output, "go-version", 30).read_text().strip()
    node_version = record([node, "--version"], source, tool_env, output, "node-version", 30).read_text().strip()
    require(go_version == "go1.27.1" and node_version == "v26.9.0", "unexpected Go or Node toolchain")
    bash = shutil.which("bash")
    if os.name == "nt":
        git_executable = shutil.which("git")
        require(git_executable is not None, "Git for Windows is unavailable")
        bash = Path(git_executable).resolve().parents[1] / "bin/bash.exe"
        require(bash.is_file(), "Git Bash is unavailable")
        bash = str(bash)
    require(bash is not None, "bash is unavailable")
    record([bash, "scripts/setup-modules.sh", "."], source, tool_env, output, "go-workspace", 3 * 60)
    work = source / "go.work"
    require(work.is_file(), "candidate Go modules were not bound")
    tool_env["GOWORK"] = str(work)
    return tool_env


def qualify_linux(dart, package, output, env, receipt):
    gate = base["run_gate"]
    names = (
        "POSIX close retires nested files and preserves a staged link target",
        "POSIX close retries a marked directory after a native permission error",
    )
    receipt["posixClose"] = gate(dart, package, output, env, "posix-close", names,
        {"snapshot_posix.dart": (289, 425, 432, 441, 442, 444, 447), "snapshot_directory.dart": (12, 14, 19)}, {})
    workspace = package.parents[1] / ".tmp"
    with base["split_device_fixture"](workspace) as fixture:
        before = base["split_device_identity"](workspace, fixture)
        linux["validate_identity"](before, os.geteuid())
        receipt["splitDeviceIdentity"] = before
        report = gate(dart, package, output, env | {base["FIXTURE_ENV"]: str(fixture)},
                      "split-device", (base["SPLIT_DEVICE"],), {"snapshot_directory.dart": (58,)},
                      {"snapshot_directory.dart": (57,)})
        linux["verify_test_source"](output / "split-device.stdout", package)
        raw = vm_coverage(output / "raw-split-device-coverage", linux["TEST"])
        positions = exact_source(raw, directory_uri)
        require(positions["hits"].get(58) == positions["branchHits"].get(57) == 1,
                "expected exactly one native cross-device rejection")
        require(base["split_device_identity"](workspace, fixture) == before, "fixture identity changed")
    require(not fixture.exists(), "owned split-device fixture remains")
    receipt.update(splitDevice=report, ownedMountRemoved=True)


def vm_coverage(raw, test):
    path = raw / (test + ".vm.json")
    require(path.is_file() and path.resolve(strict=True) == path and list(raw.rglob("*.vm.json")) == [path],
            "expected exactly one VM report at the real test path")
    return path


def exact_source(raw, uri):
    found = [entry for entry in json.loads(raw.read_bytes())["coverage"] if entry["source"] == uri]
    require(len(found) == 1, f"expected one exact VM source: {uri}")
    counts = {}
    for kind in ("hits", "branchHits"):
        pairs = found[0][kind]
        counts[kind] = dict(zip(pairs[::2], pairs[1::2]))
        require(len(pairs) == 2 * len(counts[kind]), f"malformed VM positions for {uri}")
    return counts


def qualify_windows(dart, package, output, env, receipt):
    receipt["windowsRelease"] = base["run_release"](dart, package, output, env, base["release_spec"](package))
    raw = output / "raw-windows-release-coverage/test/selection_build_test.dart.vm.json"
    positions = exact_source(raw, directory_uri)
    windows = exact_source(raw, windows_uri)
    require(all(positions["hits"].get(line, 0) > 0 for line in (12, 14, 19)), "native Windows naming coverage is incomplete")
    receipt["windowsVMPositions"] = {kind: len(values) for kind, values in windows.items()}
    receipt["windowsNamingHits"] = {line: positions["hits"][line] for line in (12, 14, 19)}


def wasm_environment(scratch, package, env, output):
    require("NODE_OPTIONS" not in env, "unexpected inherited Node options")
    preload = scratch / "wasm-node-location.cjs"
    # The package:test Node Wasm launcher does not install the JS node preamble.
    preload.write_text("""const { sep } = require('node:path');
const { pathToFileURL } = require('node:url');
if (globalThis.location == null) {
  Object.defineProperty(globalThis, 'location', {
    configurable: true,
    value: { get href() { return pathToFileURL(process.cwd() + sep).href; } },
  });
}
""", encoding="ascii")
    wasm_env = env | {"NODE_OPTIONS": "--require " + json.dumps(str(preload))}
    probe = base["record_command"](
        ["node", "-p", "JSON.stringify({node: process.version, href: globalThis.location?.href})"],
        package, wasm_env, output, "wasm-node-location", 30,
    )
    require(json.loads(probe.read_bytes()) == {"node": "v26.9.0", "href": package.as_uri() + "/"},
            "Node Wasm launcher lacks an exact file URL for its working directory")
    return wasm_env


def verify_web(path):
    suites, events = report_tests(path)
    require(set(suites.values()) == {(name, "node") for name in web_files} and len(suites) == len(web_files) and
            {file for file, _name, _status, _skip in events} == set(web_files) and
            not any(skip for _file, _name, _status, skip in events), "incomplete Node web suite")
    return {"passed": len(events), "suites": len(suites), "skipped": 0}


def qualify_web(dart, package, scratch, output, env, receipt, failures):
    receipt["webSDK"] = by_compiler = {}
    for compiler in ("dart2js", "dart2wasm"):
        try:
            compiler_env = wasm_environment(scratch, package, env, output) if compiler == "dart2wasm" else env
            web = base["record_command"]([dart, "test", "-p", "node", "-c", compiler, "-j", "1",
                  "--reporter=json", *web_files], package, compiler_env, output, f"web-sdk-{compiler}", 7 * 60)
            by_compiler[compiler] = verify_web(web)
        except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
            failures.append(f"web SDK {compiler}: {error}")


def qualify(package, scratch, output, manifest, receipt):
    dart, version = base["verify_sdk"]()
    receipt.update(sdk=version, sdkRevision=base["DART_REVISION"], platform=platform.platform(),
                   runnerImage=os.environ.get("ImageOS"), runnerImageVersion=os.environ.get("ImageVersion"))
    temp = scratch / "temp"
    temp.mkdir()
    env = dict(os.environ, PUB_CACHE=str(scratch / "pub-cache"), TMP=str(temp), TEMP=str(temp), TMPDIR=str(temp))
    receipt.update(verify_platform(package, env, output))
    require(base["FIXTURE_ENV"] not in env and "LUXO_WS_RENEWAL_URL" not in env,
            "expected a fresh runner without an inherited live-test fixture")
    record = base["record_command"]
    record([dart, "pub", "get", "--enforce-lockfile"], package, env, output, "locked-pub-get", 5 * 60)
    source = package.parents[1]
    (source / ".tmp").mkdir()
    native = qualify_windows if receipt["system"] == "Windows" else qualify_linux
    failures = []
    try:
        native(dart, package, output, env, receipt)
    except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
        failures.append(f"native: {error}")
    try:
        env = sdk_environment(scratch, package, env, output)
        record([dart, "analyze", "--fatal-infos"], package, env, output, "analyze", 5 * 60)
        probe = case_alias_probe(source / ".tmp") if receipt["system"] == "Linux" else None
        full = record([dart, "test", "--concurrency=1", "--reporter=json"], package, env, output, "full-sdk", 18 * 60)
        if probe is not None:
            require(case_alias_probe(source / ".tmp") == probe, "selection fixture capability changed")
        receipt["fullSDK"] = verify_full(full, manifest, receipt["system"], None if probe is None else probe["aliases"])
        if probe is not None:
            receipt["hardLinkedAlias"] = {**probe, "nativeCoverage": "executed" if probe["aliases"] else "open"}
    except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
        failures.append(f"full SDK: {error}")
    if receipt["system"] == "Linux":
        qualify_web(dart, package, scratch, output, env, receipt, failures)
    for folder in (source / ".tmp", package / ".tmp"):
        entries = sorted(path.name for path in folder.iterdir()) if folder.exists() else []
        if entries:
            failures.append(f"{folder.relative_to(source).as_posix()} retained entries: {entries}")
    (output / "pubspec.lock").write_bytes((package / "pubspec.lock").read_bytes())
    require(not failures, "\n".join(failures))


def interrupted(_signum, _frame):
    raise KeyboardInterrupt("Dart snapshot qualification interrupted")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-only", action="store_true")
    parser.add_argument("--repo", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    parser.add_argument("--base-repo", type=Path, default=os.environ.get("PINNED_DART_BASE_REPO"))
    args = parser.parse_args()
    require(args.repo and args.base_repo, "explicit diagnostic and pinned base checkouts required")
    repo = args.repo.resolve(strict=True)
    root = repo / ".tmp"
    root.mkdir(exist_ok=True)
    require(root == root.resolve(strict=True), "expected real project .tmp")
    output = root / "dart-snapshot-5fc-evidence"
    if not args.verify_only:
        output.mkdir()
    receipt = dict(productBase=product_base, baseTree=base_tree, productTree=product_tree, dartTree=dart_tree,
                   patchSHA256=patch_sha, lockSHA256=base["LOCK_SHA"], testsManifestSHA256=manifest_sha,
                   diagnosticParent=parent, run=os.environ.get("GITHUB_RUN_ID"),
                   attempt=os.environ.get("GITHUB_RUN_ATTEMPT"), priorWindows=windows_release_run, priorLinux=linux_close_run)
    scratch = None
    signal.signal(signal.SIGTERM, interrupted)
    try:
        head, lock, patch, manifest = assets(repo, args.verify_only)
        receipt["diagnosticHead"] = head
        scratch = Path(tempfile.mkdtemp(prefix="dart-e-", dir=root))
        package, hashes = stage(args.base_repo.resolve(strict=True), scratch, patch, lock)
        receipt["trackedFiles"] = len(hashes)
        receipt["trackedSourceSHA256"] = digest(json.dumps(hashes, sort_keys=True).encode())
        receipt["windowsSelectorSHA256"] = digest(base["release_spec"](package)[1].encode())
        if not args.verify_only:
            try:
                qualify(package, scratch, output, manifest, receipt)
            finally:
                verify_inputs(package.parents[1], hashes)
        receipt["status"] = "static-only" if args.verify_only else "passed"
    except BaseException as error:
        receipt.update(status="failed", failure=str(error))
        raise
    finally:
        try:
            if scratch is not None:
                require(not list((scratch / "src/.tmp").glob("dart-split-device-*")),
                        "owned mount needs hosted runner teardown")
                shutil.rmtree(scratch)
                receipt["scratchRemoved"] = not scratch.exists()
        except BaseException as error:
            receipt.update(status="failed", cleanupFailure=str(error))
            raise
        finally:
            if not args.verify_only:
                receipt["evidenceSHA256"] = {path.relative_to(output).as_posix(): digest(path.read_bytes())
                                             for path in sorted(output.rglob("*")) if path.is_file()}
                data = (json.dumps(receipt, indent=2) + "\n").encode()
                (output / "receipt.json").write_bytes(data)
                (output / "receipt.sha256").write_text(digest(data) + "  receipt.json\n", encoding="ascii")
    print(json.dumps(receipt, indent=2))


if __name__ == "__main__":
    main()
