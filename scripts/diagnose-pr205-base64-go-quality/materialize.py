"""Bind the Base64 qualification to its source tree and authenticated native witness."""

import argparse
from collections import Counter
from decimal import Decimal
import gzip
from hashlib import sha256
from io import BytesIO
from itertools import product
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
PARENT = ("fc9a73838b72b233fcdb807c09299eb75add9ec5", "bd3dcd860d2859aea450bb0ed2487563ab60985c")
H = ("d8c2fe595f5f9d1d8ab8650473205cdffae59e1e", "9162222306720fc656edb94d3a6afee365fbbe36")
H_PARENT = "807a5b0bf014c1daf3abca284c9a7d4cf3fca953"
G = "93a119b42e728c8d984e6053aa5f384b083a320b"
PATCH_SHA = "e940bd0561b8463550aca6adecbfe5fde0ec1cf7a8f27917224713df776bc072"
TOOL_BLOBS = {
    ".github/workflows/test.yml": "71b21a59e52843a3985a34ec589c6770567a2055",
    ".github/actions/setup-modules/action.yml": "07740fd2b3ce4a474be4cd0c0839d5c99b265f1d",
    "scripts/setup-modules.sh": "d9f282b35fa9be87516dbcda8317669f83eb23e3",
    "scripts/check-go.sh": "0290f8a7ed27053728528e048a7c96dc391e53eb",
    "scripts/benchgate": "c0cfa2c9fbe059b6b2a598be6f016988535f509b",
}
FILES = {f".github/workflows/diagnose-{NAME}.yml", f"scripts/diagnose-{NAME}/materialize.py",
         f"scripts/diagnose-{NAME}/product.patch.gz"}
PRODUCT_PATHS = {"pkg/lux/jsonutil/scalar.go", "pkg/lux/jsonutil/scalar_test.go"}
NATIVE = {"run": 46381804328, "attempt": 1, "head": "647670c5fe9ff48e5dfc34a92799a94fccca79ea",
          "artifact": 15359088491, "sha256": "35dac2bc2b18609f51949c0f6691fde034afb5c9f0c76c7dcb2b1c20b4b16672",
          "name": "pr205-base64-array-46381804328-1-slot-4",
          "slot": 4, "cpu": "AMD EPYC 7763 64-Core Processor", "bootID": "e96e9051-cee4-4256-aa6e-aa51e7732309"}
QUALIFIER = {"artifact": 15360620339, "name": "pr205-base64-array-summary-46381804328-1",
             "sha256": "990cf5bf2f976236a2803edeffadcdd65d6ac55e3e000bc3e0a90a7a56d1e889"}
EVENT = {"run": str(NATIVE["run"]), "attempt": str(NATIVE["attempt"]), "head": NATIVE["head"]}
SOURCE = {"A": {"revision": A[0], "tree": A[1]}, "H": {"revision": H[0], "tree": H[1]},
          "F": {"revision": G, "tree": G}}  # The original native workflow labels G as F.
PROFILE = "api-canonical-json"
PROFILE_SHA = "7d212d3a143c70f8978c46ccd56b12e5aaa184cb06bdb061b1dbade9a1e5dad3"
OVERLAY_SHA = "7357317ea427346f74b2c3fe8d2ff9c515f78087dd82792d069348156c0fb0d9"
FIXTURE_BLOB = "5983133bb9d0b47625b0242f8ff35ee9b7c40afd"
SCOPE15 = {"run": 46356160751, "attempt": 1, "scope": "15", "artifact": 15349102304,
           "sha256": "aee59d3e81a127681b3f0cac8875c716ea7596dfe0154ef0bc3b086adee091aa",
           "failedLeaf": "BenchmarkCanonicalJSONBytes/list128/decode-2"}
PACKAGE = "pkg/lux/api"
GROUP = "epyc7763-base64-array-stock"
PAIRS = ("AA", "HH", "FF", "AH", "AF", "HF")
STEM = "pkg-lux-api-" + PROFILE
LEAVES = [f"BenchmarkCanonicalJSONBytes/{kind}/{operation}-2"
          for kind in ("empty", "small", "escaped", "long72KB", "escaped4096", "list0", "list1", "list128", "escapedList128")
          for operation in ("decode", "canonical")]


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


def check_tool_blobs(repo, revision):
    for name, expected in TOOL_BLOBS.items():
        need(rev(repo, f"{revision}:{name}") == expected, f"formal tool differs: {name}")


def check_inputs(repo):
    for revision, tree in (A, H):
        need(rev(repo, f"{revision}^{{tree}}") == tree, "product revision tree differs")
        need(rev(repo, f"{revision}:{PACKAGE}/binary_bench_test.go") == FIXTURE_BLOB, "benchmark fixture differs")
    need(git(repo, "show", "-s", "--format=%P", H[0]).decode().split() == [H_PARENT], "unexpected D8 parent")
    git(repo, "merge-base", "--is-ancestor", A[0], H[0])
    check_tool_blobs(repo, H[0])
    patch = gzip.decompress((HERE / "product.patch.gz").read_bytes())
    need(digest(patch) == PATCH_SHA, "product patch differs")
    return patch


def verify_candidate(repo, tree):
    need(tree == G, "replayed product tree differs")
    files = git(repo, "diff", "--no-renames", "--name-only", H[0], G).decode().splitlines()
    need(set(files) == PRODUCT_PATHS, "replayed product paths differ")
    for name in ("go.mod", "go.sum", f"{PACKAGE}/binary_bench_test.go"):
        need(rev(repo, f"{G}:{name}") == rev(repo, f"{H[0]}:{name}"), "candidate dependency or fixture differs")
    check_tool_blobs(repo, G)


def verify_event(repo):
    active = rev(repo, "HEAD")
    fields = ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT", "GITHUB_SHA")
    need(tuple(os.environ.get(field) for field in fields) == (REPO, "push", REF, "github-hosted", active),
         "unexpected hosted event")
    need(git(repo, "show", "-s", "--format=%P", active).decode().split() == [PARENT[0]] and
         rev(repo, f"{PARENT[0]}^{{tree}}") == PARENT[1], "wrong fast-forward diagnostic parent")
    changes = git(repo, "diff", "--no-renames", "--name-status", PARENT[0], active).decode().splitlines()
    need(set(changes) == {f"M\t{name}" for name in FILES}, "unexpected diagnostic files")
    need(not git(repo, "status", "--porcelain", "--untracked-files=no"), "diagnostic tracked checkout differs")
    return active


def download_native(record):
    api = f"repos/{REPO}/actions/artifacts/{record['artifact']}"
    meta = json.loads(subprocess.check_output(["gh", "api", api]))
    return meta, subprocess.check_output(["gh", "api", api + "/zip"])


def samples(raw, leaves, repeats=10):
    rows = raw.decode().splitlines()
    headers = {"goos: ": "linux", "goarch: ": "amd64", "pkg: ": "github.com/light-speak/luxo/pkg/lux/api", "cpu: ": NATIVE["cpu"]}
    for prefix, value in headers.items():
        need([row[len(prefix):].rstrip(" \t") for row in rows if row.startswith(prefix)] == [value] * repeats,
             f"wrong or missing native sample header {prefix}")
    need(rows.count("PASS") == repeats and "FAIL" not in rows, "incomplete native sample")
    data = {name: [] for name in leaves}
    for row in rows:
        if not row.startswith("Benchmark"):
            continue
        leaf, iterations, nanos, time_unit, size, bytes_unit, count, alloc_unit = row.split()
        ns = Decimal(nanos)
        need(leaf in data and iterations.isdigit() and (int(iterations) == 1 if repeats == 1 else int(iterations) > 0)
             and ns.is_finite() and ns > 0
             and (time_unit, bytes_unit, alloc_unit) == ("ns/op", "B/op", "allocs/op")
             and size.isdigit() and count.isdigit(), "wrong native sample row")
        data[leaf].append((ns, int(size), int(count)))
    need(Counter({key: len(value) for key, value in data.items()}) == dict.fromkeys(leaves, repeats), "wrong native leaf inventory")
    return data


def order_lines():
    yield "process\tblock\tpair\tcomparison\tside\tarm"
    ordinal = 0
    for block, offset in product((1, 2), range(10)):
        rotated = PAIRS[offset % len(PAIRS):] + PAIRS[:offset % len(PAIRS)]
        order = rotated if block == 1 else rotated[::-1]
        sides = (0, 1) if (block + offset) % 2 else (1, 0)
        for pair, side in product(order, sides):
            ordinal += 1
            yield "\t".join(map(str, (ordinal, block, offset + 1, pair, ("left", "right")[side], pair[side])))


def verify_groups(archive, result):
    prefix = GROUP + "/"
    need(archive.read(prefix + "order.tsv").decode().splitlines() == list(order_lines()),
         "original interleaved sampling schedule differs")
    expected = [{"Name": leaf, "Package": PACKAGE} for leaf in LEAVES]
    need(json.loads(archive.read(prefix + "expected.json")) == dict.fromkeys(("Base", "Head"), expected),
         "wrong archived 18-leaf inventory")
    roots = sorted(leaf.removesuffix("-2").split("/") for leaf in LEAVES)
    selector = "|".join("/".join(f"^{part}$" for part in path) for path in roots)
    need(archive.read(prefix + "batch.tsv").decode() == f"{PACKAGE}\t{PROFILE}\t{selector}\n",
         "wrong archived confirmation filter")
    need(set(result["pairs"]) == set(PAIRS[3:]), "missing comparison arm")
    samples_by_pair = {}
    for pair, block in product(PAIRS, (1, 2)):
        samples_by_pair[pair, block] = {
            side: samples(archive.read(prefix + f"{pair}-{block}.{side}.raw"), LEAVES)
            for side in ("left", "right")
        }
    for role in SOURCE:
        samples(archive.read(prefix + role + "/inventory.raw"), LEAVES, repeats=1)
        need(digest(archive.read(prefix + f"{role}/{STEM}.overlay.json")) == OVERLAY_SHA,
             "three-arm native benchmark overlay differs")
    controls = {f"{side}-{block}.{direction}" for side in ("AA", "HH") for block in (1, 2)
                for direction in ("forward", "reverse")}
    status = controls | {"AH-1.forward"}
    comparisons = {}
    for pair, evidence in result["pairs"].items():
        need(evidence["processes"] == 120 and evidence["gates"] == dict.fromkeys(status, 0)
             and not evidence["confirmed"], "native comparison or same-side gate failed")
        for key in status:
            need(archive.read(prefix + pair + "/" + key + ".gate.txt").startswith(b"performance gate passed:"),
                 "native gate transcript differs")
        # Compare the archived normalized rows used by each gate to the raw rows of the correct arm.
        names = {"AA": pair[0] * 2, "HH": pair[1] * 2, "AH": pair}
        for name, raw in names.items():
            for block, side in product((1, 2), ("left", "right")):
                logged = archive.read(prefix + f"{pair}/{name}-{block}.{side}.txt")
                need(samples(logged, LEAVES) == samples_by_pair[raw, block][side], "gated inputs differ from original raw")
        medians = {}
        for block in (1, 2):
            sides = samples_by_pair[pair, block]
            medians[str(block)] = {leaf: [str(median(r - l for l, r in zip(*values))) for values in
                                        zip(zip(*sides["left"][leaf]), zip(*sides["right"][leaf]))]
                                   for leaf in LEAVES}
        comparisons[pair.replace("F", "G")] = {"gates": evidence["gates"],
                                               "pairedMedianDifferenceNSBytesAllocs": medians}
    return {"leaves": LEAVES, "processes": 240, "comparisons": comparisons}


def archive_native(meta, raw, record):
    identity = meta["workflow_run"]
    need((meta["id"], meta["name"], meta["expired"], meta["size_in_bytes"], meta["digest"], digest(raw),
          identity["id"], identity["head_sha"], identity["repository_id"], identity["head_repository_id"])
         == (record["artifact"], record["name"], False, len(raw), "sha256:" + record["sha256"],
             record["sha256"], NATIVE["run"], NATIVE["head"], REPO_ID, REPO_ID), "native artifact identity differs")
    archive = ZipFile(BytesIO(raw))
    need(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), "invalid native ZIP")
    return archive


def verify_qualifier(meta, raw, route, implementation, linkage, correctness):
    with archive_native(meta, raw, QUALIFIER) as z:
        need(z.namelist() == ["summary.json"], "unexpected qualification archive members")
        summary = json.loads(z.read("summary.json"))
        need(summary["event"] == EVENT and summary["qualified"] is True and summary["formalGateWaived"] is False
             and summary["sources"] == SOURCE, "qualification source or outcome differs")
        slots = summary["slots"]
        need({entry["route"]["slot"] for entry in slots} == set(range(1, 7)) and len(slots) == 6
             and len({entry["route"]["bootID"] for entry in slots}) == 6, "wrong qualification routes")
        matched = [entry for entry in slots if entry["route"]["matched"]]
        wanted = {"route": route, "artifact": NATIVE["artifact"], "digest": "sha256:" + NATIVE["sha256"],
                  "result": {"qualified": True, "implementation": implementation, "correctness": correctness,
                             "native": {"confirmed": {}, "controlFailures": [], "links": linkage}}}
        need(matched == [wanted] and all("result" not in entry for entry in slots if not entry["route"]["matched"]),
             "qualification did not authenticate the same native proof")


def verify_native(meta, raw, qualifier_meta, qualifier_raw):
    with archive_native(meta, raw, NATIVE) as archive:
        read = lambda name: json.loads(archive.read(name + ".json"))
        route = read("route")
        need(route == EVENT | {"cpu": NATIVE["cpu"], "slot": NATIVE["slot"], "bootID": NATIVE["bootID"],
                               "matched": True, "target": "epyc7763"}, "wrong native runner")
        compiler = read("compiler")["env"]
        need({key: compiler[key] for key in ("GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOEXPERIMENT")} ==
             dict(GOVERSION="go1.27.4", GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="1", GOEXPERIMENT=""),
             "wrong native compiler")
        need(digest(archive.read("compile-profile.txt")) == PROFILE_SHA, "wrong archived compile profile")
        official = read("original-15")
        need((official["artifact"], official["digest"], official["run"], official["scope"], official["cpu"]) ==
             (SCOPE15["artifact"], "sha256:" + SCOPE15["sha256"], SCOPE15["run"], SCOPE15["scope"], NATIVE["cpu"]) and
             len(official["failures"]) == 1 and official["failures"][0].startswith(
                 "confirmed performance regression: github.com/light-speak/luxo/" +
                 PACKAGE + "/" + SCOPE15["failedLeaf"].removeprefix("Benchmark") + " sec/op "),
             "wrong preserved formal scope 15 failure")
        result = read("summary")
        case = result["case"]
        need(result["route"] == route and result["sources"] == SOURCE and result["patchSHA256"] == PATCH_SHA
             and result["scratchRemoved"] is True and result["formalGateWaived"] is False
             and (case["id"], case["route"], case["package"], case["profile"], case["leaves"]) ==
                 (GROUP, "epyc7763", PACKAGE, PROFILE, LEAVES)
             and read(GROUP + "/comparison") == result["result"], "wrong archived source, case or runner outcome")
        comparisons = verify_groups(archive, result["result"])
        links = result["result"]["linkage"]
        implementation = read(GROUP + "/implementation")
        need(set(implementation["hot"]) == set(SOURCE) and all(item["scalarDirectCall"] is True for item in
             implementation["hot"].values()) and implementation["hot"]["F"]["arrayTrimBypass"] is not None and
             all(implementation["hot"][arm]["arrayTrimBypass"] is None for arm in ("A", "H")),
             "native ELF did not bind validated array trim bypass")
        correctness = read("correctness")
        verify_qualifier(qualifier_meta, qualifier_raw, route, implementation, links, correctness)
    return {"artifact": NATIVE, "qualifier": QUALIFIER, "source": SOURCE, "comparisons": comparisons,
            "fixtureBlob": FIXTURE_BLOB, "compileProfileSHA256": PROFILE_SHA,
            "scope15HistoricalFailure": official, "formalGateWaived": False}


def receipt():
    return {"A": SOURCE["A"], "H": SOURCE["H"], "G": {"parent": H[0], "tree": G, "patchSHA256": PATCH_SHA},
            "toolchain": "Go 1.27.4", "formalToolBlobs": TOOL_BLOBS,
            "checksAreOn": "G", "priorNative": NATIVE, "priorQualifier": QUALIFIER}


def preflight(repo, directory, patch, meta, raw, qualifier_meta, qualifier_raw):
    with TemporaryDirectory(dir=directory, prefix="pr205-base64-quality-index-") as stage:
        env = {**os.environ, "GIT_INDEX_FILE": str(Path(stage) / "index")}
        git(repo, "read-tree", H[0], env=env)
        git(repo, "apply", "--cached", "--whitespace=error-all", "-", data=patch, env=env)
        verify_candidate(repo, git(repo, "write-tree", env=env).decode().strip())
        git(repo, "apply", "--cached", "--reverse", "--whitespace=error-all", "-", data=patch, env=env)
        need(git(repo, "write-tree", env=env).decode().strip() == H[1], "reverse product replay differs")
    prior = verify_native(json.loads(meta.read_bytes()), raw.read_bytes(),
                          json.loads(qualifier_meta.read_bytes()), qualifier_raw.read_bytes())
    print(json.dumps(receipt() | {"native": prior}, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--preflight", type=Path, nargs=5,
                        metavar=("INDEX_DIR", "META", "ZIP", "QUALIFIER_META", "QUALIFIER_ZIP"))
    args = parser.parse_args()
    repo = args.repo.resolve()
    if args.preflight:
        preflight(repo, args.preflight[0], check_inputs(repo), *args.preflight[1:])
        return
    diagnostic = verify_event(repo)
    directory = repo / ".tmp"
    need(directory.resolve().parent == repo, "project scratch root resolves elsewhere")
    directory.mkdir(exist_ok=True)
    candidate = directory / (NAME + "-C")
    evidence = directory / (NAME + "-evidence")
    evidence.mkdir()
    prior = verify_native(*download_native(NATIVE), *download_native(QUALIFIER))
    (evidence / "native-7763.json").write_text(json.dumps(prior, indent=2) + "\n")
    # H is a sibling of the old diagnostics and is absent in their initial shallow checkout.
    git(repo, "fetch", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--depth=5",
        f"https://github.com/{REPO}.git", H[0])
    patch = check_inputs(repo)
    git(repo, "worktree", "add", "--quiet", "--detach", str(candidate), H[0])
    git(candidate, "apply", "--index", "--whitespace=error-all", "-", data=patch)
    verify_candidate(candidate, git(candidate, "write-tree").decode().strip())
    proof = receipt() | {"diagnostic": diagnostic, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    (evidence / "source.json").write_text(json.dumps(proof, indent=2) + "\n")


if __name__ == "__main__":
    main()
