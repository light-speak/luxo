"""Time the genuine stream identity helper on the original 8573C runner."""

from contextlib import contextmanager
from hashlib import sha256
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import sys
import subprocess
from zipfile import ZipFile
import tarfile
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PARENT = "e363f78faea815b772edd686f1b43eb62dc5e4a5"
PUBLIC_HEAD = "4ff487059fe612e3d8e96b8a39d828e7654c02da"
BRANCH = "diagnostics/pr83-stream-identity-inner"
WORKFLOW = ".github/workflows/diagnose-pr83-stream-identity-inner.yml"
PREFIX = "pr83-stream-identity-inner"
PACKAGE = "pkg/lux/api"
INNER = "OrdinaryStreamIdentityHelper"
MODULE = "github.com/light-speak/luxo"
ABI = r"newGateway|AuthMiddleware|prepareStreamHandler|identityFromCtx|WitnessPrepareStream|main.measureBatch"
LEGACY = "BenchmarkStreamIdentityRecovery"
REGRESSION = f"{MODULE}/{PACKAGE}/{LEGACY.removeprefix('Benchmark')}/Identity/After-2 sec/op"
SENSITIVE_INPUTS = (
    "pkg/lux/api/stream_prepare.go",
    "pkg/lux/api/websocket.go",
    "pkg/lux/api/stream_prepare_bench_test.go",
    "pkg/lux/luvia/luvia.go",
    "pkg/lux/luvia/middleware.go",
)

# Exact old stock and actual public-call evidence stay independently verifiable.
HISTORY = {
    "formal": (15283973721, 46195681805, "d98fbc8653c10121eb51206b36334bf1c70ce801",
        "8fbfc08e75813aed811dfee695ac376667feb140bb180fc95b44dcb40971aaa8"),
    "projection": (15286275720, 46199014727, "2d443c9f3413f91918873514976d42974fdb1338",
        "844671c44366bb0e53554844e39836bf0c7454fae5982da7038cb11df119284c"),
    "public8573": (15291525854, 46214614485, PUBLIC_HEAD,
        "bb669bd49db4ce13b5e09674d5bfc67a614a4e68cfa00f59392f7d966124c35a"),
    "publicBoth": (15292050023, 46214614485, PUBLIC_HEAD,
        "bb3eb5c0ce9f36c3992143c3d8c20d55b5c671c2e8e8b6bdffea54e8d68ee637"),
}


def load(path, name):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

old = load(HERE.parent/"diagnose-pr83-gateway-timing/run.py", "gateway_timing_original")
call, git, digest, require, record = (getattr(old, key) for key in ("call", "git", "digest", "require", "record"))
probe = old.load(HERE.parent/"diagnose-pr83-gateway/probe.py", "ordinary_gateway_probe")
OUTPUT = ROOT/".tmp"/(PREFIX + "-evidence")
SUMMARY = OUTPUT.parent/(PREFIX + "-summary.json")
PROGRAM = HERE/"timing.go.txt"
ADAPTER = HERE/"adapter.go.txt"
PROJECTION_ZIP = HERE/"history-projection.zip"
PROJECTION_META = HERE/"history-projection.json"
PROJECTION_SIZE = 155612
PROJECTION_METADATA_SHA = "fc5828c3b74d4ff64fd24fae5a9fe5ff61fe5119e5285cc576758a6e49dc88e8"
RECOVERY_PATHS = [("M", WORKFLOW),
    ("A", "scripts/diagnose-pr83-stream-identity-inner/history-projection.json"),
    ("A", "scripts/diagnose-pr83-stream-identity-inner/history-projection.zip"),
    ("M", "scripts/diagnose-pr83-stream-identity-inner/run.py")]
FORMAL_NAMES = {
    f"{LEGACY}/{mode}/{side}-2" for mode in ("NoIdentity", "Identity", "Forwarded") for side in ("Before", "After")
}


def bound_head():
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ["GITHUB_SHA"] == head and os.environ["GITHUB_REPOSITORY"] == old.REPO and
            os.environ["GITHUB_EVENT_NAME"] == "push" and os.environ["GITHUB_REF"] == "refs/heads/" + BRANCH,
            "unexpected identity timing event")
    paths = [WORKFLOW, *[path.relative_to(ROOT).as_posix() for path in
             (ADAPTER, HERE/"run.py", PROGRAM, PROJECTION_META, PROJECTION_ZIP)]]
    require(git(ROOT, "show", "-s", "--format=%P", head) == PARENT and
            git(ROOT, "diff", "--no-renames", "--name-status", PARENT, head).splitlines() ==
            [kind + "\t" + path for kind, path in RECOVERY_PATHS], "unexpected identity timing parent or paths")
    for path in paths:
        require((ROOT/path).read_bytes() == call("git", "-C", ROOT, "show", f"{head}:{path}"),
                f"diagnostic checkout changed: {path}")
    return head


def configure():
    old.bound_head = bound_head
    old.OUTPUT = OUTPUT
    old.PREFIX = PREFIX
    old.PACKAGE = PACKAGE
    old.NAMES = tuple(f"Benchmark{INNER}/{mode}-2" for mode in old.MODES)


def projection_metadata(metadata):
    identifier, run, head, expected = HISTORY["projection"]
    require((metadata["id"], metadata["workflow_run"]["id"], metadata["workflow_run"]["head_sha"],
             metadata["size_in_bytes"], metadata["digest"]) ==
            (identifier, run, head, PROJECTION_SIZE, "sha256:" + expected), "projection metadata mismatch")
    require(metadata["url"] == f"https://api.github.com/repos/{old.REPO}/actions/artifacts/{identifier}" and
            metadata["archive_download_url"] == metadata["url"] + "/zip" and
            metadata["workflow_run"]["repository_id"] == metadata["workflow_run"]["head_repository_id"] == 1199679598,
            "projection metadata repository or URL changed")


def unavailable(response):
    if response.returncode != 1:
        return None
    try:
        body = json.loads(response.stdout)
    except (ValueError, UnicodeDecodeError):
        return None
    status = str(body.get("status")) if isinstance(body, dict) else ""
    message = {"404": "Not Found", "410": "Gone"}.get(status)
    if message and body.get("message") == message and f"(HTTP {status})" in response.stderr.decode():
        return int(status)
    return None


def projection_payload():
    endpoint = f"repos/{old.REPO}/actions/artifacts/{HISTORY['projection'][0]}"
    def request(path):
        return subprocess.run(["gh", "api", path], cwd=ROOT, capture_output=True, timeout=120)
    response = request(endpoint)
    failure = response
    reason = unavailable(response)
    if response.returncode == 0:
        metadata = json.loads(response.stdout)
        projection_metadata(metadata)
        if not metadata["expired"]:
            archive = request(endpoint + "/zip")
            if archive.returncode == 0:
                return archive.stdout, metadata, {"kind": "github-live", "metadataCurrent": True}
            failure = archive
            reason = unavailable(archive)
        else:
            reason = "expired-live-metadata"
    require(reason is not None, "projection lookup failed without verified unavailability: " +
            failure.stderr.decode(errors="replace").strip())
    metadata_bytes = PROJECTION_META.read_bytes()
    require(sha256(metadata_bytes).hexdigest() == PROJECTION_METADATA_SHA,
            "frozen official projection metadata bytes changed")
    metadata = json.loads(metadata_bytes)
    projection_metadata(metadata)
    require(metadata["expired"] is False, "original projection metadata was not a usable snapshot")
    transport = {"kind": "frozen-official-original", "metadataCurrent": False, "verifiedUnavailable": reason,
                 "originalURL": metadata["url"], "originalMetadataSHA256": PROJECTION_METADATA_SHA}
    return PROJECTION_ZIP.read_bytes(), metadata, transport


@contextmanager
def projection_archive():
    raw, metadata, transport = projection_payload()
    expected = HISTORY["projection"][3]
    require(len(raw) == PROJECTION_SIZE and sha256(raw).hexdigest() == expected,
            "projection archive size or SHA differs")
    with ZipFile(io.BytesIO(raw)) as archive:
        require(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()),
                "projection archive CRC or members differ")
        yield archive, transport | {"archiveSHA256": expected, "archiveSize": len(raw)}


def projection_samples(archive):
    runtime = old.original_tools(old.MEASURE_CPU, probe.PRODUCT)
    names = tuple(f"{LEGACY}/Identity/{side}-2" for side in ("After", "Before"))
    expected = [{"Name": name, "Package": PACKAGE} for name in names]
    require(json.loads(archive.read("xeon-api/expected.json")) == {"Base": expected, "Head": expected},
            "projection original timed selector changed")
    rows = ["process\tblock\tpair\tcomparison\tmode\tside\tarm"]
    for block, index, comparison, sides in runtime.schedule():
        modes = ("stock", "projected") if (block + index) % 2 == 0 else ("projected", "stock")
        for mode in modes:
            for side in sides:
                point = (len(rows), block, index, comparison, mode, ("left", "right")[side], comparison[side])
                rows.append("\t".join(map(str, point)))
    require(len(rows) == 241 and archive.read("xeon-api/order.tsv").decode().splitlines() == rows,
            "projection original process order changed")
    for mode in ("stock", "projected"):
        for arm in ("A", "H"):
            runtime.inventory(archive.read(f"xeon-api/{mode}/{arm}/inventory.raw"), FORMAL_NAMES,
                              old.MEASURE_CPU, PACKAGE, one_iteration=True)
        for comparison in ("AA", "HH", "AH"):
            for group in (1, 2):
                for side in ("left", "right"):
                    runtime.inventory(archive.read(f"xeon-api/{mode}/{comparison}-{group}.{side}.raw"),
                                      names, old.MEASURE_CPU, PACKAGE, repeats=10)
    results = json.loads(archive.read("status.json"))["results"]["xeon-api"]["comparisons"]
    require(set(results) == {"stock", "projected"}, "projection comparison modes changed")
    for mode, wanted in (("stock", 1), ("projected", 0)):
        result = results[mode]
        require(result["processes"] == 120 and result["gates"].keys() == old.GATE_KEYS and
                result["gates"]["AH-1.forward"] == wanted and all(
                    value == 0 for key, value in result["gates"].items() if key != "AH-1.forward"),
                "projection prior gates changed")
    return {"originalProcesses": {"stock": 120, "projected": 120}, "timedNames": list(names),
            "oneIterationNames": sorted(FORMAL_NAMES), "originalLeafSamples": 480,
            "priorGatesPreserved": True}


def authenticate_history():
    results = {}
    for role, (identifier, run, head, digest_value) in HISTORY.items():
        if role == "projection":
            with projection_archive() as (archive, transport):
                results[role] = {"artifact": identifier, "digest": "sha256:" + digest_value,
                                 **verify_prior(role, archive), "transport": transport}
            continue
        endpoint = f"repos/{old.REPO}/actions/artifacts/{identifier}"
        meta = json.loads(call("gh", "api", endpoint))
        actual = (meta["id"], meta["workflow_run"]["id"], meta["workflow_run"]["head_sha"], meta["digest"])
        require(not meta["expired"] and actual == (identifier, run, head, "sha256:" + digest_value),
                f"historical {role} metadata mismatch")
        with old.artifact_zip(meta) as archive:
            results[role] = {"artifact": identifier, "digest": meta["digest"], **verify_prior(role, archive)}
    return results


def verify_prior(role, archive):
    if role == "formal":
        primary = archive.read("benchmark-primary-base.txt") + archive.read("benchmark-primary-head.txt")
        leaves = re.findall(rb"(?m)^(BenchmarkStreamIdentityRecovery/\S+)\s", primary)
        require(set(name.decode() for name in leaves) == FORMAL_NAMES and len(leaves) == 120 and
                REGRESSION.encode() + b" +9.00%" in archive.read("benchmark-gate.txt") and
                b"+6.50%" in archive.read("benchmark-gate.txt") and
                b"api-non-identity" in archive.read("benchmark-confirmation-batch.tsv") and
                old.MEASURE_CPU.encode() in archive.read("benchmark-environment.txt"), "formal baseline changed")
        return {"retainedSixLeafFamily": True, "confirmedTimingRemains": True}
    if role == "projection":
        route = json.loads(archive.read("route.json"))
        require(route["cpu"] == old.MEASURE_CPU and route["diagnostic"] == HISTORY["projection"][2] and
                route["cases"] == ["xeon-api"] and
                REGRESSION.encode() in archive.read("xeon-api/stock/AH-1.forward.gate.txt") and
                archive.read("xeon-api/projected/AH-1.forward.gate.txt").startswith(b"performance gate passed:"),
                "native stock/projected contrast changed")
        return {"stockAndProjectionRetained": True, "boot": route["bootID"], **projection_samples(archive)}
    if role == "public8573":
        status = json.loads(archive.read("status.json"))
        require(status["route"]["cpu"] == old.MEASURE_CPU and status["processes"] == 120 and
                status["gateCodes"].keys() == old.GATE_KEYS and not any(status["gateCodes"].values()) and
                status["temporaryRemoved"] and archive.read("module-cache-clean.txt") == b"module_cache_removed=true\n",
                "previous native stream path is incomplete")
        return {"publicPrepareAndCloseMeasured": True, "boot": status["route"]["boot"]}
    data = json.loads(archive.read("pr83-gateway-timing-summary.json"))
    require(data["head"] == PUBLIC_HEAD and not data["missingCPUs"] and not data["failedSlots"] and
            len([slot for slot in data["reused6975P-C"]["slots"] if slot["route"]["matched"]]) == 7 and
            any(slot["route"]["matched"] for slot in data["slots"]),
            "public two-CPU evidence incomplete")
    return {"publicBothCPUsRetained": True}


def check_code(text):
    sections = {part.splitlines()[0]: part for part in re.split(r"(?m)(?=^TEXT )", text.strip()) if part.startswith("TEXT ")}
    def find(name):
        keys = [title for title in sections if name + "(SB)" in title]
        require(len(keys) == 1, f"missing linked {name}")
        return sections[keys[0]]
    prefix = f"{MODULE}/{PACKAGE}."
    inner = prefix + "(*Router).prepareStreamHandler"
    caller = find("main.measureBatch")
    if f"CALL {inner}(SB)" not in caller:
        wrapper = prefix + "WitnessPrepareStream"
        require(f"CALL {wrapper}(SB)" in caller and f"CALL {inner}(SB)" in find(wrapper),
                "timed call does not reach production preparation")
    identity = prefix + "(*Router).identityFromCtx"
    require(f"CALL {identity}(SB)" in find(inner) and
            len(re.findall(r"(?m)\bCALL (?!\S+\(SB\))\S+\s*$", find(identity))) == 2,
            "stream helper lost the production extractor")
    find(f"{MODULE}/pkg/lux/luvia.newGateway.func1")
    require("PrepareInternalStream(SB)" not in caller and "InternalStream).Close(SB)" not in caller,
            "ordinary stream lifecycle was included in the new timing")
    return {"productionStreamHelper": True, "includesSubscriptionLifecycle": False,
            "adapterInlined": f"CALL {inner}(SB)" in caller}


def build(role, product, runtime, work):
    commit = product[role][0]
    source = work/role
    source.mkdir()
    with tarfile.open(fileobj=io.BytesIO(call("git", "--no-replace-objects", "-C", old.INPUT, "archive", commit))) as tar:
        require(not any(Path(path).name == ".gitattributes" for path in tar.getnames()), "product archive changed")
        tar.extractall(source, filter="data")
    evidence = OUTPUT/role
    evidence.mkdir()
    source_hashes = {name: digest(source/name) for name in SENSITIVE_INPUTS}
    adapter_file = source/PACKAGE/"witness_prepare_stream.go"
    app = source/"witness_identity_stream.go"
    for copied, original in ((adapter_file, ADAPTER), (app, PROGRAM)):
        with copied.open("xb") as out:
            out.write(original.read_bytes())
    require(source_hashes == {name: digest(source/name) for name in SENSITIVE_INPUTS}, "adapter touched production files")
    deps = call("go", "list", "-deps", app, directory=source)
    packages = set(deps.decode().splitlines())
    require(not any(name == "testing" or name.startswith("testing/") for name in packages) and
            {f"{MODULE}/{PACKAGE}", f"{MODULE}/pkg/lux/luvia"} <= packages, "invalid ordinary dependency graph")
    (evidence/"dependencies.txt").write_bytes(deps)
    binary = work/("identity-" + role)
    call("go", "build", "-trimpath", "-buildvcs=false", "-o", binary, app, directory=source)
    runtime.inspect_binary("go", binary, evidence, ABI, work)
    require((evidence/"buildinfo.txt").read_text().splitlines()[0].endswith("go1.27.1"), "linked toolchain changed")
    code = check_code((evidence/"hot.txt").read_text())
    record(evidence/"call-path.json", code | {"inputSHA256": source_hashes})
    return source, binary


def measure(slot):
    binding = probe.bind(old.INPUT)
    runtime = old.original_tools(slot["cpu"], binding["revisions"])
    history = authenticate_history()
    record(OUTPUT/"history.json", history)
    with TemporaryDirectory(prefix=PREFIX + ".", dir=OUTPUT.parent) as tmp:
        work = Path(tmp)
        os.environ.update(GOCACHE=str(work/"cache"), TMPDIR=str(work), GOTMPDIR=str(work), GOMAXPROCS="2")
        os.environ.pop("GOEXPERIMENT", None)
        os.environ.pop("GODEBUG", None)
        record(OUTPUT/"binding.json", {"product": binding, "toolchain": old.toolchain(),
            "probeSHA256": digest(PROGRAM), "adapterSHA256": digest(ADAPTER), "originalFormalGateRemains": True})
        arms = {role: build(role, binding["revisions"], runtime, work) for role in ("A", "H")}
        tools = old.build_tools(arms["H"][0], work)
        folder = OUTPUT/"samples"
        count = old.collect(runtime, arms, folder, slot["cpu"])
        expected = folder/"expected.json"
        names = [{"Package": PACKAGE, "Name": name} for name in old.NAMES]
        record(expected, {"Base": names, "Head": names})
        codes = runtime.gate(tools, expected, arms["H"][0], folder, PACKAGE, old.NAMES)
        flagged = []
        for group in (1, 2):
            data = call(tools/"benchgate", "--confirmation-targets", folder/f"AH-{group}.forward.csv")
            (folder/f"AH-{group}.check-targets.tsv").write_bytes(data)
            flagged.extend(data.decode().splitlines())
        report = old.received_gates((folder/"AH-1.forward.gate.txt").read_text(), codes)
        require(old.boot() == slot["boot"], "native timing host changed")
    require(not work.exists(), "native build or scratch remained")
    record(OUTPUT/"status.json", {"route": slot, "temporaryRemoved": True, "processes": count, "gateCodes": codes,
        "result": report, "flaggedGroupTargets": flagged, "oldFormalResultRetained": True,
        "includesSubscriptionLifecycle": False, "stockRetimed": False})


def eligible_rows(rows):
    require(sorted(row["route"]["slot"] for row in rows) == list(old.SLOTS) and
            len({row["route"]["boot"] for row in rows}) == len(rows), "missing or duplicate 8573C routing evidence")
    selected = [row for row in rows if row["route"]["matched"]]
    require(all(row["route"]["cpu"] == old.MEASURE_CPU for row in selected), "wrong CPU measured the focused helper")
    failed = [row["route"]["slot"] for row in selected
              if row["verdict"]["confirmed"] or row["verdict"]["noisyControls"] or row["flaggedGroupTargets"]]
    return bool(selected), failed


def verify_slot(meta, head, run, attempt, slot):
    with old.artifact_zip(meta) as archive:
        route = json.loads(archive.read("route.json"))
        require((route["slot"], route["head"], route["run"], route["attempt"], route["matched"]) ==
                (slot, head, run, attempt, route["cpu"] == old.MEASURE_CPU) and route["boot"], "wrong focused runner identity")
        result = {"artifact": meta["id"], "digest": meta["digest"], "route": route}
        if not route["matched"]:
            require(archive.namelist() == ["route.json"], "wrong CPU performed work")
            return result
        status = json.loads(archive.read("status.json"))
        binding = json.loads(archive.read("binding.json"))
        code = {}
        for side in ("A", "H"):
            code[side] = json.loads(archive.read(f"{side}/call-path.json"))
            require(all(code[side][key] == val for key, val in
                        check_code(archive.read(f"{side}/hot.txt").decode()).items()), "call path receipt differs")
        require(status["route"] == route and status["temporaryRemoved"] and status["oldFormalResultRetained"] and
                not status["includesSubscriptionLifecycle"] and not status["stockRetimed"] and
                binding["originalFormalGateRemains"] and binding["probeSHA256"] == digest(PROGRAM) and
                binding["adapterSHA256"] == digest(ADAPTER) and binding["product"]["revisions"] ==
                {side: list(pair) for side, pair in probe.PRODUCT.items()} and
                code["A"]["inputSHA256"] == code["H"]["inputSHA256"] and
                archive.read("module-cache-clean.txt") == b"module_cache_removed=true\n", "incomplete focused evidence")
        old.check_samples(archive, route["cpu"], status["processes"])
        verdict = old.received_gates(archive.read("samples/AH-1.forward.gate.txt").decode(), status["gateCodes"])
        flagged = (archive.read("samples/AH-1.check-targets.tsv") +
                   archive.read("samples/AH-2.check-targets.tsv")).decode().splitlines()
        require(status["result"] == json.loads(json.dumps(verdict)) and status["flaggedGroupTargets"] == flagged,
                "strict evidence status mismatch")
        history = json.loads(archive.read("history.json"))
        require(history.keys() == HISTORY.keys(), "missing historical evidence")
        transport = history["projection"]["transport"]
        require(transport["archiveSHA256"] == HISTORY["projection"][3] and
                transport["archiveSize"] == PROJECTION_SIZE and
                (transport["kind"] == "github-live" and transport["metadataCurrent"] is True or
                 transport["kind"] == "frozen-official-original" and transport["metadataCurrent"] is False and
                 transport["verifiedUnavailable"] in (404, 410, "expired-live-metadata") and
                 transport["originalMetadataSHA256"] == PROJECTION_METADATA_SHA),
                "historical projection transport differs")
        return result | {"verdict": verdict, "flaggedGroupTargets": flagged}


def summarize():
    head = bound_head()
    run, attempt = (os.environ[key] for key in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"))
    metas = old.artifacts(run)
    rows = []
    for slot in old.SLOTS:
        meta = old.artifact_meta(metas, f"{PREFIX}-{run}-{attempt}-{slot}", head, run)
        rows.append(verify_slot(meta, head, run, attempt, slot))
    matched, failed = eligible_rows(rows)
    OUTPUT.parent.mkdir(exist_ok=True)
    record(SUMMARY, {"head": head, "run": run, "attempt": attempt, "matched": matched, "failedSlots": failed,
        "originalFormalGateRemains": True, "focusedThresholdPassed": matched and not failed, "rows": rows})
    require(matched and not failed, "the focused original-CPU witness remains incomplete or failed")


def main():
    configure()
    if sys.argv[1:] == ["--summarize"]:
        summarize()
        return
    slot = old.route()
    OUTPUT.mkdir(parents=True, exist_ok=True)
    if sys.argv[1:] == ["--probe"]:
        record(OUTPUT/"route.json", slot)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as out:
            print("matched=" + str(slot["matched"]).lower(), file=out)
        return
    require(not sys.argv[1:] and slot["matched"] and slot == json.loads((OUTPUT/"route.json").read_bytes()),
            "focused original processor route was not verified")
    measure(slot)


if __name__ == "__main__":
    main()
