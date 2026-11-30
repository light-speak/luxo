"""Bind the Base64 qualification to its source tree and authenticated native witness."""

import argparse
from collections import Counter
from decimal import Decimal
import gzip
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
from statistics import median
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "pr205-base64-go-quality"
REPO = "light-speak/luxo"
REPO_ID = 1199679598
REF = "refs/heads/diagnostics/" + NAME
A = ("eac40330133a7230475fd5239adf671c3866fb10", "4987c612b9711f23bffee4da25ccd106cdfe5cca")
D = ("807a5b0bf014c1daf3abca284c9a7d4cf3fca953", "c988b5e9634c45d2cd2cfebe3c962bdc462bbc45")
C = "9162222306720fc656edb94d3a6afee365fbbe36"
PATCH_SHA = "46b90ed70efc0e7e89cc4eb05d85987e9795f5b16ed8b08a4c272c2bc3caa077"
FORMAL_WORKFLOW = "71b21a59e52843a3985a34ec589c6770567a2055"
SETUP_MODULES_ACTION = "07740fd2b3ce4a474be4cd0c0839d5c99b265f1d"
FILES = {f".github/workflows/diagnose-{NAME}.yml", f"scripts/diagnose-{NAME}/materialize.py",
         f"scripts/diagnose-{NAME}/product.patch.gz"}
PRODUCT_PATHS = {"pkg/lux/jsonutil/scalar.go", "pkg/lux/jsonutil/scalar_test.go"}
NATIVE = {"run": 46351111487, "attempt": 1, "head": "c0a56db74d7b76b9e232fc008257657c3f78c7dd",
          "artifact": 15347270940, "sha256": "fbf1fb3eaf743150f193b5571f9b8fde1254e52a6c0892a3b76a461be67507f6",
          "slot": 7, "cpu": "AMD EPYC 7763 64-Core Processor", "boot": "288fe52c-371b-4a4e-9069-fdef1653b449"}
PROFILE_SHA = "7d212d3a143c70f8978c46ccd56b12e5aaa184cb06bdb061b1dbade9a1e5dad3"
OVERLAY_SHA = "7357317ea427346f74b2c3fe8d2ff9c515f78087dd82792d069348156c0fb0d9"
FIXTURE_BLOB = "5983133bb9d0b47625b0242f8ff35ee9b7c40afd"
SCOPE15 = {"run": 46348235500, "attempt": 1, "scope": "15", "artifact": 15346500131,
           "sha256": "3f0bd1ea3ab2a7f883209095c68aee16515519a120d07a4cc56cd693e4562fec",
           "leaves": [f"BenchmarkCanonicalJSONBytes/{name}-2" for name in ("empty/canonical", "empty/decode", "small/decode")]}
LEAVES = [f"BenchmarkCanonicalJSONBytes/{kind}/{operation}-2"
          for kind in ("empty", "small", "escaped", "long72KB", "escaped4096", "list0", "list1", "list128", "escapedList128")
          for operation in ("decode", "canonical")]
ROLES = {"A": "base", "H": "candidate"}


def need(condition, reason):
    if not condition:
        raise ValueError(reason)


def digest(data):
    return sha256(data).hexdigest()


def git(repo, *args, data=None, env=None):
    return subprocess.run(["git", "--no-replace-objects", "-C", str(repo), *args], input=data,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True, env=env).stdout


def rev(repo, selector):
    return git(repo, "rev-parse", selector).decode().strip()


def check_inputs(repo):
    for revision, tree in (A, D):
        need(rev(repo, f"{revision}^{{tree}}") == tree, "product revision tree differs")
        need(rev(repo, f"{revision}:pkg/lux/api/binary_bench_test.go") == FIXTURE_BLOB, "benchmark fixture differs")
    git(repo, "merge-base", "--is-ancestor", A[0], D[0])
    need(rev(repo, f"{D[0]}:.github/workflows/test.yml") == FORMAL_WORKFLOW, "formal Go workflow differs")
    need(rev(repo, f"{D[0]}:.github/actions/setup-modules/action.yml") == SETUP_MODULES_ACTION, "workspace action differs")
    patch = gzip.decompress((HERE / "product.patch.gz").read_bytes())
    need(digest(patch) == PATCH_SHA, "product patch differs")
    return patch


def verify_candidate(repo, tree):
    need(tree == C, "replayed product tree differs")
    files = git(repo, "diff", "--no-renames", "--name-only", D[0], C).decode().splitlines()
    need(set(files) == PRODUCT_PATHS, "replayed product paths differ")
    for name in ("go.mod", "go.sum"):
        need(rev(repo, f"{C}:{name}") == rev(repo, f"{D[0]}:{name}"), "candidate dependency lock differs")
    need(rev(repo, f"{C}:.github/workflows/test.yml") == FORMAL_WORKFLOW, "candidate official workflow differs")


def verify_event(repo):
    active = rev(repo, "HEAD")
    fields = ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT", "GITHUB_SHA")
    need(tuple(os.environ.get(field) for field in fields) == (REPO, "push", REF, "github-hosted", active),
         "unexpected hosted event")
    parents = git(repo, "show", "-s", "--format=%P", active).decode().split()
    need(parents == [D[0]], "checked diagnostic is not a direct child of D")
    changes = git(repo, "diff", "--no-renames", "--name-status", D[0], active).decode().splitlines()
    need(set(changes) == {f"A\t{name}" for name in FILES}, "unexpected diagnostic files")
    need(not git(repo, "status", "--porcelain", "--untracked-files=no"), "diagnostic tracked checkout differs")
    return active


def download_native():
    api = f"repos/{REPO}/actions/artifacts/{NATIVE['artifact']}"
    meta = json.loads(subprocess.check_output(["gh", "api", api]))
    return meta, subprocess.check_output(["gh", "api", api + "/zip"])


def samples(raw, leaves):
    rows = raw.decode().splitlines()
    headers = {"goos: ": "linux", "goarch: ": "amd64", "pkg: ": "github.com/light-speak/luxo/pkg/lux/api", "cpu: ": NATIVE["cpu"]}
    for prefix, value in headers.items():
        need([row[len(prefix):].rstrip(" \t") for row in rows if row.startswith(prefix)] == [value] * 10,
             f"wrong or missing native sample header {prefix}")
    need(rows.count("PASS") == 10 and "FAIL" not in rows, "incomplete native sample")
    data = {name: [] for name in leaves}
    for row in rows:
        if not row.startswith("Benchmark"):
            continue
        leaf, iterations, nanos, time_unit, size, bytes_unit, count, alloc_unit = row.split()
        ns = Decimal(nanos)
        need(leaf in data and iterations.isdigit() and int(iterations) > 0 and ns.is_finite() and ns > 0
             and (time_unit, bytes_unit, alloc_unit) == ("ns/op", "B/op", "allocs/op")
             and size.isdigit() and count.isdigit(), "wrong native sample row")
        data[leaf].append((ns, int(size), int(count)))
    need(Counter({key: len(value) for key, value in data.items()}) == dict.fromkeys(leaves, 10), "wrong native leaf inventory")
    return data


def verify_groups(archive, folder, leaves, result):
    controls = {f"{side}-{block}.{direction}" for side in ("AA", "HH") for block in (1, 2)
                for direction in ("forward", "reverse")}
    status = controls | {"AH-1.forward"}
    need(result["processes"] == 120 and result["codes"] == dict.fromkeys(status, 0)
         and result["overlaySHA256"] == OVERLAY_SHA, "native scope failed or was incomplete")
    prefix = f"base64/{folder}samples/"
    for key in status:
        need(archive.read(prefix + key + ".gate.txt").startswith(b"performance gate passed:"), "wrong native gate transcript")
    groups = {}
    for block in (1, 2):
        initial, candidate = (None, None)
        for pair in ("AA", "HH", "AH"):
            left, right = (samples(archive.read(prefix + f"{pair}-{block}.{side}.raw"), leaves)
                           for side in ("left", "right"))
            if pair == "AH":
                initial, candidate = left, right
        groups[str(block)] = {leaf: [str(median(b) - median(a)) for a, b in zip(zip(*initial[leaf]), zip(*candidate[leaf]))]
                              for leaf in leaves}
    return {"leaves": len(leaves), "processes": 120, "pairedGateStatuses": result["codes"], "medianDifferencesNSBytesAllocs": groups}


def verify_native(meta, raw):
    identity = meta["workflow_run"]
    need((meta["id"], meta["name"], meta["expired"], meta["size_in_bytes"], meta["digest"], digest(raw),
          identity["id"], identity["head_sha"], identity["repository_id"], identity["head_repository_id"])
         == (NATIVE["artifact"], "pr158-opt-ins-46351111487-1-7", False, len(raw), "sha256:" + NATIVE["sha256"],
             NATIVE["sha256"], NATIVE["run"], NATIVE["head"], REPO_ID, REPO_ID), "native artifact metadata or bytes differ")
    with ZipFile(BytesIO(raw)) as archive:
        need(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), "invalid native ZIP")
        read = lambda name: json.loads(archive.read(name + ".json"))
        route = read("route")
        wanted = {key: NATIVE[key] for key in ("cpu", "slot", "head", "run", "attempt", "boot")} | {"groups": ["base64"]}
        need(route == wanted, "wrong native runner")
        compiler = read("compiler")["go"]
        need({key: compiler[key] for key in ("GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED")} ==
             dict(GOVERSION="go1.27.4", GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="1"),
             "wrong native compiler")
        binding, release = read("base64/binding"), read("base64/release/binding")
        case = binding["case"]
        need((binding["base"], binding["baseTree"], binding["candidateTree"], binding["roles"], binding["compileProfileSHA256"],
              case["cpu"], case["fixtureBlob"], case["patchSHA256"], case["leaves"], case["official205"]) ==
             (*D, C, ROLES, PROFILE_SHA, NATIVE["cpu"], FIXTURE_BLOB, PATCH_SHA, LEAVES, SCOPE15), "wrong isolated source binding")
        need(release == {"base": A[0], "tree": A[1], "candidateTree": C, "roles": ROLES, "official": SCOPE15},
             "wrong formal scope15 replay binding")
        need(digest(archive.read("compile-profile.txt")) == PROFILE_SHA, "wrong archived compile profile")
        result = read("result")
        need(result["route"] == route and result["scratchRemoved"] is True and set(result["groups"]) == {"base64"},
             "wrong archived outcome")
        base64 = result["groups"]["base64"]
        comparison = {"D-to-C": verify_groups(archive, "", LEAVES, base64),
                      "A-to-C": verify_groups(archive, "release/", SCOPE15["leaves"], base64["release"])}
    return {"artifact": NATIVE, "source": {"A": A[1], "D": D[1], "C": C}, "comparisons": comparison,
            "fixtureBlob": FIXTURE_BLOB, "compileProfileSHA256": PROFILE_SHA, "scope15": SCOPE15}


def receipt():
    return {"A": {"revision": A[0], "tree": A[1]}, "D": {"revision": D[0], "tree": D[1]},
            "C": {"parent": D[0], "tree": C, "patchSHA256": PATCH_SHA}, "toolchain": "Go 1.27.4",
            "formalWorkflowBlob": FORMAL_WORKFLOW, "localWorkspaceActionBlob": SETUP_MODULES_ACTION,
            "checksAreOn": "C", "priorNative": NATIVE}


def preflight(repo, directory, patch, meta, raw):
    with TemporaryDirectory(dir=directory, prefix="pr205-base64-quality-index-") as stage:
        env = {**os.environ, "GIT_INDEX_FILE": str(Path(stage) / "index")}
        git(repo, "read-tree", D[0], env=env)
        git(repo, "apply", "--cached", "--whitespace=error-all", "-", data=patch, env=env)
        verify_candidate(repo, git(repo, "write-tree", env=env).decode().strip())
    print(json.dumps(receipt() | {"native": verify_native(json.loads(meta.read_bytes()), raw.read_bytes())}, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--preflight", type=Path, nargs=3, metavar=("INDEX_DIR", "META", "ZIP"))
    args = parser.parse_args()
    repo = args.repo.resolve()
    patch = check_inputs(repo)
    if args.preflight:
        preflight(repo, args.preflight[0], patch, *args.preflight[1:])
        return
    diagnostic = verify_event(repo)
    directory = repo / ".tmp"
    need(directory.resolve().parent == repo, "project scratch root resolves elsewhere")
    directory.mkdir(exist_ok=True)
    candidate = directory / (NAME + "-C")
    evidence = directory / (NAME + "-evidence")
    evidence.mkdir()
    prior = verify_native(*download_native())
    (evidence / "native-7763.json").write_text(json.dumps(prior, indent=2) + "\n")
    git(repo, "worktree", "add", "--quiet", "--detach", str(candidate), D[0])
    git(candidate, "apply", "--index", "--whitespace=error-all", "-", data=patch)
    verify_candidate(candidate, git(candidate, "write-tree").decode().strip())
    proof = receipt() | {"diagnostic": diagnostic, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    (evidence / "source.json").write_text(json.dumps(proof, indent=2) + "\n")


if __name__ == "__main__":
    main()
