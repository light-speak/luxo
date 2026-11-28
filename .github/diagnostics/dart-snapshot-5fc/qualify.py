"""Verify exact Dart snapshot, release and launcher behavior natively."""

import argparse
from base64 import b64decode
from contextlib import contextmanager
from hashlib import sha256
import json
import os
import platform
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import sys
from zipfile import ZipFile


BASE = "7f0081dd69fb625de0b00db783315599dc78ca22"
PARENT_CHAIN = (
    "b9a8f16a7c5a93343414a6c65781fd9c334e63b2",
    "fdb12699f56ec69494534e9b51a3afcb0e9f42b5",
    "e732e237b3fdd6b8b57a9d42c615d087ac69431f",
    "10b3b0b44c6b21bc9e1c9b066fdee02dcb04bd09",
    "c33d63aa0bd378a2cd15d0a5f0ec056f65900fd8",
    "4a329846b7d57ff0d127ade5c9a3f981418489ab",
    "51d21553ba71a75a2ea13f5e22c37a040d470559",
    "dcb827bbdee6e12efe3ff0753f0a307012464769",
    "7d61367bf79fc2828133c6085bb5f1fb0f1055dd",
    "53775b0ae72985c671cb7565aec16d6380280a93",
    "321f5268f195f6b3fefed5780d2e79a66d5ddb4c",
    "52ac87397267602b56cacd926c3370e9cc73bdbc",
    "4247c57406c05ae0b69c4fa44f96396fb1d0f18d",
    "5fc47e2a77a5a964e945dc6867ddb7061ce9e9fd",
)
BRANCH = "refs/heads/diagnostics/dart-snapshot-5fc"
BASE_TREE = "3dec72f0d356c170d87e48c52780baeb9ad429e3"
TREE = "b545ef93d8d6d5fd22dad8a69163cc8663aeaba3"
DART_TREE = "b4341e2f701cc1e18dc4e8a70fe6b34dd68f131c"
PATCH_SHA = "d0398a3ac2f767a40428dc1b935723a294eb310eacbe9bdd427d7542f48c8334"
LOCK_SHA = "0d107eca2444e58cd48cb37abc48bf7115ed04f5101e6ba753ab13dea7e3f8bc"
PUBSPEC_SHA = "294368c6b2cc61a62c83880cdca56d1137de356ef9a7682a6396d4fcce9dc5f9"
DART_REVISION = "b530c21f7de367b94fb04787bfed9d8e989d75e8"
FIXTURE = ".github/diagnostics/dart-snapshot-5fc"
WORKFLOW = ".github/workflows/dart-snapshot-5fc-native.yml"
PRODUCT_FILES = {
    ".github/workflows/dart-release-windows.yml": "51268bed20c46490008819f9d3a6d338ef28b8aa722e2bb3be9f4f2b87973d57",
    "packages/dart/bin/build.dart": "b86ae7d79cd288b03575ae513eaaac0649325c13ebc4bc78ff50d329a097d997",
    "packages/dart/bin/flutter.dart": "050468180d1d143d8b43a4a676c052fd02b2f8fabe10f8e5bbef393ab0360add",
    "packages/dart/lib/src/builder/artifact_publish.dart": "9e530f0bf67b0b923887066641f549e9b93250731ce1570e0a7dc45276d240a6",
    "packages/dart/lib/src/builder/selection_build.dart": "05d4c526c338b4d07b5639f677ed2da946db012aea0fa13691d043b0a968de4c",
    "packages/dart/lib/src/builder/snapshot_directory.dart": "821b414d5ad31cbef15dce1734de0e834278731311aad4850319deb8bdfcb0f8",
    "packages/dart/lib/src/builder/snapshot_names.dart": "037653ab16b3a1d0433a6f25fbcbb15a67ad75ec86410c57131ef4c973bcfd02",
    "packages/dart/lib/src/builder/snapshot_posix.dart": "4e065be0f4c324e8625e1d353759920c3a293aa60cfc707748962908a6f08ce4",
    "packages/dart/lib/src/builder/snapshot_topology.dart": "0de91eb4974f3c1ac92403a06fb3827bb46f5db21e1be5e55aca40e91f9ad365",
    "packages/dart/lib/src/builder/snapshot_windows.dart": "04bf75aa57f0a28e2beb1a2c0659cb687c20065cd02b432825d5466c2fe5b288",
    "packages/dart/test/select_fixture.dart": "8928cc9983c72cd48743b42fd61e1154fddc7a9b5c12524177658d0ae8b75a3f",
    "packages/dart/test/selection_build_test.dart": "cfbc7548966365cd32469a8022a53d18e93e300955536587390e2e4d08e86903",
}
CLEAR_263_ASSETS = {
    "vanishing_entry.part.dart": "7553491cb12d8afd969181cfa118719e415b3067bfa01c43f1846f96feadc5ba",
    "owned_ntfs_clear_263_test.dart": "71c7f3bbffd564c23ba4c72f1390c2d8a7ad1c3ceeff330080354b7b76f19901"
}
HANDLE_ERROR_ASSETS = {
    "native_handle_errors.part.dart": "b405dfda8b0c0e39d3c08a72959aef5700e5a2add96792920ab104a1034ed0ee",
    "owned_ntfs_handle_errors_test.dart": "7cbaae9315cfb8c8d1fb5dc05d4b4cc59e1d2b12d68ee5a695607a5ef090540a",
}
FILE_ID_EVENT_ASSETS = {
    "native_file_id_event.part.dart": "f24d7c0fa690bac0802fe74c5dada72da070c5c16735038b4184a5d7e214810f",
    "owned_windows_file_id_event_test.dart": "ff99b8275e61502abc0a98e4a760c324d9b29bb14771608f64d80f0f3303ce11",
}
WINDOWS_ABI_ASSETS = {
    "windows_abi_data.part.dart": "ec2f8947d0936af41d5358d3d324730c71cc2b3adfe8eb8884d34534d4bcaa07",
    "owned_windows_abi_data_test.dart": "84238cb5b11a08086f900bef8cc9773ac0488474abf633d3540f75e37fe6c3ac",
}
ISOLATED_LIBRARY = {
    "artifact_publish.dart": "9e530f0bf67b0b923887066641f549e9b93250731ce1570e0a7dc45276d240a6",
    "native_uri.dart": "fbc4fdd68a7712a2d1bc1538f9ec04eb1686e684fc7d745d4bcfe11fe4ca121a",
    "snapshot_directory.dart": "821b414d5ad31cbef15dce1734de0e834278731311aad4850319deb8bdfcb0f8",
    "snapshot_names.dart": "037653ab16b3a1d0433a6f25fbcbb15a67ad75ec86410c57131ef4c973bcfd02",
    "snapshot_posix.dart": "4e065be0f4c324e8625e1d353759920c3a293aa60cfc707748962908a6f08ce4",
    "snapshot_topology.dart": "0de91eb4974f3c1ac92403a06fb3827bb46f5db21e1be5e55aca40e91f9ad365",
    "snapshot_windows.dart": "04bf75aa57f0a28e2beb1a2c0659cb687c20065cd02b432825d5466c2fe5b288",
}
COMMON = (
    "build close releases an unconsumed prepared output",
    "build rejects a client outside lib and cleans the snapshot",
    "build can retry after package config omits the project",
    "build cannot close until an active refresh completes",
    "build refuses to clean a replacement workspace",
)
SPLIT_DEVICE = "snapshot rejects cross-device shared scratch and retries privately"
JUNCTION = "snapshot refresh rejects a Windows junction and can retry"
COMPONENT = "build rejects a regular scratch file and can retry"
UNRESOLVABLE = "an unresolvable Dart path leaves the prior snapshot unchanged"
READ_ONLY_CLOSE = "snapshot close retries after a Windows read-only file denies deletion"
SHAPE_RENAME = "snapshot refresh retries a Windows directory rename after its child closes"
PUBLISH_SHAPE = "snapshot publishes its own staged artifact"
READ_LOCK = "snapshot refresh retries a Windows read blocked by a byte-range lock"
SCRATCH_ACCESS = "snapshot prepare retries after Windows denies scratch subdirectories"
ROLLBACK_MISSING = "snapshot rollback accepts a temporary file already removed"
WINDOWS_ABI_FILE = "test/owned_windows_abi_data_test.dart"
WINDOWS_ABI_PART = "windows_abi_data.part.dart"
WINDOWS_ABI_COPY = "test/windows_abi_data"
WINDOWS_ABI_TAG = "windows-abi-data"
WINDOWS_ABI_CASES = (
    "simulated successful FileIdInfo rejects only an all-zero ID",
    "simulated Windows transfer maps only read EOF to zero bytes",
)
ADDED_RELEASE_TESTS = (UNRESOLVABLE, READ_ONLY_CLOSE, SHAPE_RENAME, READ_LOCK, SCRATCH_ACCESS, ROLLBACK_MISSING)
RELEASE_FILES = ("test/artifact_publish_test.dart", "test/selection_build_test.dart",
                 "test/dart_launcher_source_test.dart")
WINDOWS_RELEASE_COUNT = 85
# The prior complete native release report plus the owned directory-page tests.
WINDOWS_RELEASE_NAMES_SHA = "08d870402e572a424b3cb53a9a9d9ae2057b033526fbe6112e65cfd2e9e62db2"
FIXTURE_ENV = "LUXO_TEST_POSIX_SPLIT_DEVICE_PROJECT"


def suites(system, windows_abi_data_only=False):
    require(system in ("linux", "windows"), f"unexpected runner platform: {system}")
    if windows_abi_data_only:
        require(system == "windows", "Windows ABI data qualification requires Windows")
        return ((WINDOWS_ABI_TAG, WINDOWS_ABI_CASES, {"snapshot_windows.dart": (49, 368)},
                 {"snapshot_windows.dart": (48, 368)}),)
    selection_lines = {
        "selection_build.dart": (27, 166, 182),
        "snapshot_directory.dart": (118, 277 if system == "linux" else 243),
    }
    if system == "linux":
        return (("selection", COMMON, selection_lines, {}),
                ("split-device", (SPLIT_DEVICE,), {"snapshot_directory.dart": (51,)}, {}))
    selection_lines["selection_build.dart"] += (144,)
    return (
        ("selection", COMMON + (UNRESOLVABLE,), selection_lines, {"selection_build.dart": (144,)}),
        ("junction", (JUNCTION,), {"snapshot_windows.dart": (114,)}, {}),
        ("component-open", (COMPONENT, READ_ONLY_CLOSE), {
            "artifact_publish.dart": (594,),
            "snapshot_windows.dart": (343,),
        }, {"snapshot_windows.dart": (342,)}),
        ("shape-rename", (SHAPE_RENAME,), {"snapshot_windows.dart": (193,)}, {"snapshot_windows.dart": (192,)}),
        ("publish-shape", (PUBLISH_SHAPE,), {"snapshot_windows.dart": (152, 156)},
         {"snapshot_windows.dart": (151, 155)}),
        ("read-lock", (READ_LOCK,), {"snapshot_windows.dart": (392, 393, 394)},
         {"snapshot_windows.dart": (391,)}),
        ("scratch-access", (SCRATCH_ACCESS,), {"artifact_publish.dart": (594,)},
         {"snapshot_windows.dart": (91,)}),
    )


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def digest(data):
    return sha256(data).hexdigest()


def git(repo, *args, index=None):
    env = {name: value for name, value in os.environ.items() if not name.startswith("GIT_")}
    env.update(GIT_NO_LAZY_FETCH="1", GIT_OPTIONAL_LOCKS="0")
    if index is not None:
        env["GIT_INDEX_FILE"] = str(index)
    return subprocess.check_output(["git", "--no-replace-objects", "-C", str(repo), *args], env=env)


def diagnostic_assets(repo, offline):
    patch_name = "product.patch.b64"
    payload = (patch_name, "pubspec.lock", *CLEAR_263_ASSETS, *HANDLE_ERROR_ASSETS,
               *FILE_ID_EVENT_ASSETS, *WINDOWS_ABI_ASSETS)
    if offline:
        source = Path(__file__).resolve().parent
        assets = {name: (source / name).read_bytes() for name in payload}
    else:
        head = git(repo, "rev-parse", "HEAD").decode().strip()
        parent = git(repo, "rev-list", "--parents", "-n", "1", "HEAD").decode().split()
        chain = git(repo, "rev-list", "--first-parent", "-n", str(len(PARENT_CHAIN) + 1), head).decode().split()
        require(os.environ.get("GITHUB_REF") == BRANCH and os.environ.get("GITHUB_EVENT_NAME") == "push"
                and head == os.environ.get("GITHUB_SHA") and parent == [head, PARENT_CHAIN[0]]
                and chain == [head, *PARENT_CHAIN],
                "expected one diagnostic append to the pinned qualification")
        paths = git(repo, "diff", "--no-renames", "--name-status", PARENT_CHAIN[-1], head, "--").decode().splitlines()
        expected = {f"A\t{WORKFLOW}"} | {f"A\t{FIXTURE}/{name}" for name in ("qualify.py", "qualify_linux.py", *payload)}
        require(set(paths) == expected, "unexpected files in the diagnostic branch")
        appended = {f"M\t{WORKFLOW}", f"M\t{FIXTURE}/qualify.py"}
        appended.update(f"A\t{FIXTURE}/{name}" for name in WINDOWS_ABI_ASSETS)
        relative = set(git(repo, "diff", "--no-renames", "--name-status", PARENT_CHAIN[0], head, "--").decode().splitlines())
        require(relative == appended, "unexpected scope in the coverage append")
        assets = {name: git(repo, "show", f"{head}:{FIXTURE}/{name}") for name in payload}
    cases = {name: assets[name] for name in WINDOWS_ABI_ASSETS}
    for name, expected in (CLEAR_263_ASSETS | HANDLE_ERROR_ASSETS | FILE_ID_EVENT_ASSETS | WINDOWS_ABI_ASSETS).items():
        require(digest(assets[name]) == expected, f"isolated diagnostic asset differs: {name}")
    return b64decode(b"".join(assets[patch_name].split()), validate=True), assets["pubspec.lock"], cases


def stage(repo, scratch, patch, lock):
    require(git(repo, "rev-parse", "HEAD").decode().strip() == BASE, "pinned base checkout differs")
    require(git(repo, "rev-parse", BASE + "^{tree}").decode().strip() == BASE_TREE, "pinned base tree mismatch")
    require(digest(patch) == PATCH_SHA and digest(lock) == LOCK_SHA, "diagnostic patch or lock digest mismatch")
    data = scratch / "product.patch"
    data.write_bytes(patch)
    index = scratch / "candidate.index"
    git(repo, "read-tree", BASE, index=index)
    git(repo, "apply", "--cached", "--check", "--binary", str(data), index=index)
    git(repo, "apply", "--cached", "--binary", str(data), index=index)
    actual = git(repo, "write-tree", index=index).decode().strip()
    require(actual == TREE, f"patched source tree differs: {actual}")
    changed = git(repo, "diff", "--name-only", BASE_TREE, actual, "--").decode().splitlines()
    require(set(changed) == set(PRODUCT_FILES), "unexpected product file in the verified patch")
    require(git(repo, "rev-parse", f"{actual}:packages/dart").decode().strip() == DART_TREE,
            "patched Dart subtree differs")
    archive = scratch / "source.zip"
    # Git can otherwise export CRLF on Windows even from the exact LF tree.
    git(repo, "-c", "core.autocrlf=false", "-c", "core.eol=lf",
        "archive", "--format=zip", f"--output={archive}", actual, "VERSION", "packages/dart", ".github/workflows/dart-release-windows.yml")
    source = scratch / "source"
    with ZipFile(archive) as bundle:
        entries = set(bundle.namelist())
        require(entries.issuperset(PRODUCT_FILES), "expected product files missing from the archive")
        bundle.extractall(source)
    for name, expected in PRODUCT_FILES.items():
        require(digest((source / name).read_bytes()) == expected, f"archived source differs: {name}")
    package = source / "packages/dart"
    require(digest((package / "pubspec.yaml").read_bytes()) == PUBSPEC_SHA, "patched pubspec input differs")
    (package / "pubspec.lock").write_bytes(lock)
    return package


def release_spec(package):
    workflow = (package.parents[1] / ".github/workflows/dart-release-windows.yml").read_text(encoding="utf-8")
    command = re.search(r"^ +dart test --concurrency=1 --reporter expanded ([^\n]+)\n +--name '([^'\n]+)'$", workflow, re.M)
    require(command is not None, "cannot find the Windows release test command")
    files, selector = tuple(command[1].split()), command[2]
    require(files == RELEASE_FILES, "unexpected set of Windows release test files")
    for name in ADDED_RELEASE_TESTS + (PUBLISH_SHAPE,):
        require(re.fullmatch(selector, name), f"Windows release selector omits {name}")
    return files, selector


def prepare_windows_abi_data(package, cases):
    original = package / "lib/src/builder"
    copied = package / WINDOWS_ABI_COPY
    test = package / WINDOWS_ABI_FILE
    require(not copied.exists() and not copied.is_symlink()
            and not test.exists() and not test.is_symlink(), "isolated Windows ABI fixture paths already exist")
    files = {name: (original / name).read_bytes() for name in ISOLATED_LIBRARY}
    require({name: digest(data) for name, data in files.items()} == ISOLATED_LIBRARY,
            "the isolated Windows ABI fixture does not match the exact builder source")
    marker = b"part 'snapshot_windows.dart';\n"
    library = files["artifact_publish.dart"]
    require(library.count(marker) == 1, "expected one Windows part declaration in the builder library")
    library = library.replace(marker, marker + f"part '{WINDOWS_ABI_PART}';\n".encode())
    bindings = (
        (b"""late final _getFileInformation = _kernel
    .lookupFunction<
      Int32 Function(Pointer<Void>, Int32, Pointer<Void>, Uint32),
      int Function(Pointer<Void>, int, Pointer<Void>, int)
    >('GetFileInformationByHandleEx');
""", b"late final _getFileInformation = _simulatedFileIdInfo;\n"),
        (b"""late final _windowsLastError = _bindWindowsLastError();
int Function() _bindWindowsLastError() {
  final getLastError = _kernel
      .lookupFunction<Uint32 Function(), int Function()>(
        'GetLastError',
        isLeaf: true,
      );
  // Resolve the first invocation before an output operation sets its error.
  getLastError();
  return getLastError;
}
""", b"late final _windowsLastError = _simulatedLastError;\n"),
    )
    for original_binding, substitute in bindings:
        require(library.count(original_binding) == 1, "the copied Win32 binding differs from the exact source")
        library = library.replace(original_binding, substitute)
    files["artifact_publish.dart"] = library
    copied.mkdir()
    for name, data in files.items():
        (copied / name).write_bytes(data)
    (copied / WINDOWS_ABI_PART).write_bytes(cases[WINDOWS_ABI_PART])
    test.write_bytes(cases[test.name])
    return {"sources": {name: digest(data) for name, data in files.items()}, "testSHA256": digest(test.read_bytes()),
            "partSHA256": digest(cases[WINDOWS_ABI_PART])}


def verify_report(path, expected, *, selector=None, files=()):
    starts = {}
    passed = []
    done = []
    tested_files = set()
    for line in path.read_text(encoding="utf-8").splitlines():
        row = json.loads(line)
        if row["type"] == "suite":
            tested_files.add(row["suite"]["path"].replace("\\", "/"))
        if row["type"] == "testStart":
            starts[row["test"]["id"]] = row["test"]["name"]
        if row["type"] == "testDone" and not row["hidden"]:
            name = starts[row["testID"]]
            require(row["result"] == "success" and not row["skipped"], f"test failed or skipped: {name}")
            passed.append(name)
        if row["type"] == "done":
            done.append(row["success"])
    if selector is None:
        matched = sorted(passed) == sorted(expected)
    else:
        matched = set(expected).issubset(passed) and len(set(passed)) == len(passed) and all(
            re.fullmatch(selector, name) for name in passed)
        require(tested_files == set(files), f"incomplete Windows release test files: {sorted(tested_files)}")
    require(done == [True] and matched, f"incomplete test run: expected {sorted(expected)}, observed {sorted(passed)}")
    return sorted(passed)


def record_command(command, pkg, env, output, tag, timeout):
    stdout, stderr = output / f"{tag}.stdout", output / f"{tag}.stderr"
    with stdout.open("wb") as out, stderr.open("wb") as err:
        subprocess.run(command, cwd=pkg, env=env, stdout=out, stderr=err, check=True, timeout=timeout)
    return stdout


def verify_sdk():
    sdk = Path(shutil.which("dart") or "").resolve()
    require(sdk.is_file(), "dart SDK executable not found")
    version = subprocess.check_output([str(sdk), "--version"], stderr=subprocess.STDOUT).decode().strip()
    expected = os.environ["EXPECTED_DART_ABI"]
    require(version.startswith("Dart SDK version: 3.13.4 (stable) ") and version.endswith(f'on "{expected}"'),
            f"unexpected Dart release or ABI: {version}")
    revision = (sdk.parent.parent / "revision").read_text().strip()
    require(revision == DART_REVISION, f"unexpected Dart SDK revision: {revision}")
    return str(sdk), version


def stat_tuple(path):
    values = path.lstat()
    return [values.st_dev, values.st_ino, values.st_uid, values.st_mode]


def split_device_identity(root, fixture):
    scratch = fixture / '.tmp'
    require(fixture.is_absolute() and fixture == fixture.resolve(strict=True) and fixture.parent == root,
            'Split-device project must be a real direct child of checkout .tmp')
    require(scratch.is_dir() and not scratch.is_symlink(), 'Split-device scratch must be a real directory')
    require(set(fixture.iterdir()) == {scratch} and not list(scratch.iterdir()), 'Split-device fixture is not empty')
    project, mounted = stat_tuple(fixture), stat_tuple(scratch)
    require(project[0] != mounted[0], 'Project and scratch use the same st_dev')
    return [project, mounted]


@contextmanager
def split_device_fixture(root):
    require(os.environ.get('RUNNER_ENVIRONMENT') == 'github-hosted'
            and FIXTURE_ENV not in os.environ, 'Expected an owned GitHub-hosted mount')
    uid, gid = os.geteuid(), os.getegid()
    require(uid != 0, 'Run the Dart test as the unprivileged runner user')
    project = Path(tempfile.mkdtemp(prefix='dart-split-device-', dir=root))
    scratch = project / '.tmp'
    try:
        scratch.mkdir(mode=0o700)
        options = f'size=16m,uid={uid},gid={gid},mode=0770,nosuid,nodev,noexec'
        subprocess.run(['sudo', '-n', 'mount', '-t', 'tmpfs', '-o', options, project.name, str(scratch)], check=True)
        yield project
    finally:
        if scratch.exists():
            mount = subprocess.run(
                ['findmnt', '--noheadings', '--raw', '--output', 'SOURCE,FSTYPE', '--mountpoint', str(scratch)],
                capture_output=True, text=True, check=False,
            )
            if mount.returncode == 0:
                require(mount.stdout.split() == [project.name, 'tmpfs'], 'Unexpected fixture mount identity')
                subprocess.run(['sudo', '-n', 'umount', str(scratch)], check=True)
            else:
                require(mount.returncode == 1 and not mount.stderr.strip(), 'Cannot inspect the fixture mount')
            scratch.rmdir()
        project.rmdir()


def coverage_receipt(raw, required, branches):
    reports = sorted(raw.rglob("*.vm.json"))
    require(reports, "native Dart selection did not export VM coverage")
    names = tuple(Path(path).name for path in PRODUCT_FILES if "/lib/src/builder/" in path)
    counts = {name: {"hits": {}, "branchHits": {}} for name in names}
    for report in reports:
        for entry in json.loads(report.read_text(encoding="utf-8"))["coverage"]:
            name = entry["source"].split("/")[-1]
            if name not in counts:
                continue
            for metric, tally in counts[name].items():
                positions = entry.get(metric, [])
                require(len(positions) % 2 == 0, f"invalid coverage positions for {name}")
                for line, hits in zip(positions[::2], positions[1::2]):
                    tally[line] = tally.get(line, 0) + hits
    for metric, expected in (("hits", required), ("branchHits", branches)):
        for name, lines in expected.items():
            for line in lines:
                require(counts[name][metric].get(line, 0) > 0, f"unexecuted native {metric}: {name}:{line}")
    return {"sources": counts, "rawReportCount": len(reports),
            "scope": "Selected Dart VM statement and branch positions; compiler subprocesses are verified by test events."}


def run_gate(dart, package, output, env, tag, names, required, branches):
    raw = output / f"raw-{tag}-coverage"
    pattern = "^(?:" + "|".join(re.escape(name).replace(r"\ ", " ") for name in names) + ")$"
    test_file = WINDOWS_ABI_FILE if tag == WINDOWS_ABI_TAG else "test/selection_build_test.dart"
    command = [dart, "test", "--concurrency=1", "--reporter=json", "--branch-coverage",
               f"--coverage={raw}", test_file, "--name", pattern]
    report = record_command(command, package, env, output, tag, 5 * 60)
    passed = verify_report(report, names)
    measured = coverage_receipt(raw, required, branches)
    if tag == WINDOWS_ABI_TAG:
        measured["isolatedDataPositions"] = verify_windows_abi_raw(package, raw)
    (output / f"coverage-{tag}.json").write_text(json.dumps(measured, indent=2) + "\n", encoding="utf-8")
    return {"passed": passed, "requiredPhysicalLines": required, "requiredPhysicalBranches": branches}


def verify_windows_abi_raw(package, raw):
    reports = list(raw.rglob("*.vm.json"))
    require(len(reports) == 1 and reports[0].name == Path(WINDOWS_ABI_FILE).name + ".vm.json",
            "expected one raw VM report for the ABI data tests")
    document = reports[0].read_bytes()
    filename = "snapshot_windows.dart"
    entries = json.loads(document)["coverage"]
    items = [entry for entry in entries if entry["source"].replace("\\", "/").endswith("/" + filename)]
    require(len(items) == 1 and items[0]["source"].replace("\\", "/").endswith(f"/{WINDOWS_ABI_COPY}/{filename}"),
            "ABI data coverage must come from the bound library copy")
    require(digest((package / WINDOWS_ABI_COPY / filename).read_bytes())
            == digest((package / "lib/src/builder" / filename).read_bytes()) == ISOLATED_LIBRARY[filename],
            "Windows snapshot source changed during qualification")
    positions = items[0]["branchHits"]
    require(len(positions) % 2 == 0, "invalid physical positions for Windows ABI data")
    values = dict(zip(positions[::2], positions[1::2]))
    require(len(values) * 2 == len(positions), "duplicate physical positions for Windows ABI data")
    require(values.get(40, 0) == 0, "simulated successful FileIdInfo unexpectedly hit native-query failure")
    return {"source": items[0]["source"], "branchHits": {line: values[line] for line in (48, 368)},
            "inputKind": "simulated Windows ABI data", "rawSHA256": digest(document)}


def run_release(dart, package, output, env, release):
    files, selector = release
    raw = output / "raw-windows-release-coverage"
    command = [dart, "test", "--concurrency=1", "--reporter=json", "--branch-coverage",
               f"--coverage={raw}", *files, "--name", selector]
    report = record_command(command, package, env, output, "windows-release", 10 * 60)
    passed = verify_report(report, ADDED_RELEASE_TESTS + (PUBLISH_SHAPE,), selector=selector, files=files)
    require(len(passed) == WINDOWS_RELEASE_COUNT, f"expected {WINDOWS_RELEASE_COUNT} Windows release tests, found {len(passed)}")
    names_sha = digest(("\n".join(passed) + "\n").encode("utf-8"))
    require(names_sha == WINDOWS_RELEASE_NAMES_SHA, "Windows release test names differ from the pinned selector")
    expected_reports = {name + ".vm.json" for name in files}
    actual_reports = {report.relative_to(raw).as_posix() for report in raw.rglob("*.vm.json")}
    require(actual_reports == expected_reports, f"unexpected Windows release VM reports: {sorted(actual_reports)}")
    measured = coverage_receipt(raw, {"snapshot_names.dart": (10, 36, 44, 54, 60, 62)},
                                {"snapshot_windows.dart": (91, 151, 155, 192, 248, 317, 366),
                                 "snapshot_names.dart": (35, 43, 52, 56, 59)})
    (output / "coverage-windows-release.json").write_text(json.dumps(measured, indent=2) + "\n", encoding="utf-8")
    return {"status": "passed", "passed": passed, "testFiles": files, "testNamesSHA256": names_sha,
            "selectorSHA256": digest(selector.encode("utf-8"))}


def native_test(package, scratch, output, receipt, release, windows_abi_data_only, release_only):
    dart, version = verify_sdk()
    system = "windows" if sys.platform == "win32" else sys.platform
    if release_only:
        require(system == "windows", "the formal Windows release selector requires native Windows")
    selected = () if release_only else suites(system, windows_abi_data_only)
    if system == "linux":
        require(platform.freedesktop_os_release()["VERSION_ID"] == "24.04", "expected Ubuntu 24.04")
    receipt.update(sdk=version, sdkRevision=DART_REVISION, runnerImage=os.environ.get("ImageOS"),
                   runnerImageVersion=os.environ.get("ImageVersion"), platform=platform.platform(), suites={})
    temp = scratch / "temp"
    temp.mkdir()
    env = dict(os.environ, PUB_CACHE=str(scratch / "pub-cache"), TMP=str(temp), TEMP=str(temp), TMPDIR=str(temp))
    if system == "windows":
        volume = record_command(
            ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
             "[System.IO.DriveInfo]::new($env:LUXO_TEST_VOLUME).DriveFormat"],
            package, env | {"LUXO_TEST_VOLUME": package.anchor}, output, "fixture-volume", 30,
        ).read_text(encoding="utf-8").strip()
        require(volume == "NTFS", f"Windows snapshot qualification needs local NTFS, got {volume}")
        receipt["fixtureFilesystem"] = volume
    record_command([dart, "pub", "get", "--enforce-lockfile"], package, env, output, "locked-pub-get", 5 * 60)
    lock = package / "pubspec.lock"
    require(digest(lock.read_bytes()) == LOCK_SHA, "Dart dependency resolution altered the lock")
    failures = []
    product_temp = package.parents[1] / ".tmp"
    product_temp.mkdir()
    for tag, names, required, branches in selected:
        try:
            if tag == "split-device":
                with split_device_fixture(product_temp) as fixture:
                    before = split_device_identity(product_temp, fixture)
                    coverage = run_gate(dart, package, output, env | {FIXTURE_ENV: str(fixture)}, tag, names, required, branches)
                    after = split_device_identity(product_temp, fixture)
                    require(after == before, "owned split-device fixture identity changed")
                coverage["splitDeviceIdentity"] = after
                coverage["ownedMountRemoved"] = not fixture.exists()
                require(coverage["ownedMountRemoved"], "owned split-device mount left materialized")
            else:
                coverage = run_gate(dart, package, output, env, tag, names, required, branches)
            receipt["suites"][tag] = coverage
        except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
            failures.append(f"{tag}: {error}")
    if system == "windows" and not windows_abi_data_only:
        try:
            receipt["windowsRelease"] = run_release(dart, package, output, env, release)
        except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
            receipt["windowsRelease"] = {"status": "failed", "failure": str(error)}
            failures.append(f"windows-release: {error}")
    remaining = sorted(file.name for file in product_temp.iterdir()) if product_temp.exists() else []
    receipt["retainedFixtureDirectories"] = remaining
    receipt["resolvedLockSHA256"] = digest(lock.read_bytes())
    if remaining:
        failures.append(f"test fixtures were left behind: {remaining}")
    if receipt["resolvedLockSHA256"] != LOCK_SHA:
        failures.append("Dart tests altered the lock")
    require(not failures, "\n".join(failures))
    analysis = [dart, "analyze", "--fatal-infos"]
    if windows_abi_data_only:
        analysis.extend((WINDOWS_ABI_FILE, WINDOWS_ABI_COPY))
    record_command(analysis, package, env, output, "analyze", 4 * 60)
    require(digest(lock.read_bytes()) == LOCK_SHA, "Dart analysis altered the lock")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify-only", action="store_true", help="stage the locked tree without invoking Dart")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--windows-abi-data-only", action="store_true", help="qualify fixed Windows ABI inputs without system calls")
    mode.add_argument("--windows-release-only", action="store_true", help="qualify the final Windows release selector")
    parser.add_argument("--repo", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    parser.add_argument("--base-repo", type=Path, default=os.environ.get("PINNED_DART_BASE_REPO"))
    parser.add_argument("--scratch", type=Path, default=os.environ.get("RUNNER_TEMP"))
    args = parser.parse_args()
    require(args.repo and args.base_repo and args.scratch, "explicit diagnostic, base and scratch paths required")
    root = args.scratch.resolve(strict=True)
    systems = ("windows",) if args.windows_abi_data_only else ("linux", "windows")
    expected = {system: {name: len(cases) for name, cases, _, _ in suites(system, args.windows_abi_data_only)}
                for system in systems}
    if args.windows_release_only:
        expected = {"windows": {"windows-release": WINDOWS_RELEASE_COUNT}}
    receipt = dict(base=BASE, baseTree=BASE_TREE, productTree=TREE, patchSHA256=PATCH_SHA, lockSHA256=LOCK_SHA,
                   dartTree=DART_TREE, sourceSHA256=PRODUCT_FILES, expectedTests=expected)
    if args.windows_release_only:
        receipt.update(mode="windows-release-only", expectedTestNamesSHA256=WINDOWS_RELEASE_NAMES_SHA)
    if args.windows_abi_data_only:
        receipt.update(mode="windows-abi-data-only", inputKind="simulated Windows ABI data",
                       replacedBindings=["GetFileInformationByHandleEx", "GetLastError"],
                       priorFormalWindowsRun=46187089416, priorFormalWindowsArtifact=15280201261,
                       priorNativeFileIdRun=46188951410, priorLinuxRun=46189418742)
    else:
        receipt["requiredWindowsReleaseTests"] = ADDED_RELEASE_TESTS + (PUBLISH_SHAPE,)
    if not args.verify_only:
        output = root / "dart-snapshot-5fc-evidence"
        output.mkdir()
    try:
        patch, lock, cases = diagnostic_assets(args.repo, args.verify_only)
        with tempfile.TemporaryDirectory(dir=root, prefix="dl-") as directory:
            scratch = Path(directory)
            package = stage(args.base_repo, scratch, patch, lock)
            release = release_spec(package)
            receipt["windowsReleaseSelectorSHA256"] = digest(release[1].encode("utf-8"))
            if args.windows_abi_data_only:
                require(all(re.fullmatch(release[1], name) is None for name in WINDOWS_ABI_CASES),
                        "an isolated ABI test entered the release selector")
                receipt["isolatedABILibrary"] = prepare_windows_abi_data(package, cases)
            if not args.verify_only:
                native_test(package, scratch, output, receipt, release, args.windows_abi_data_only, args.windows_release_only)
        receipt["scratchRemoved"] = not scratch.exists()
        receipt["status"] = "static-only" if args.verify_only else "passed"
        print(json.dumps(receipt, indent=2))
    except BaseException as error:
        receipt.update(status="failed", failure=str(error))
        raise
    finally:
        if not args.verify_only:
            (output / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
