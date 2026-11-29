#!/usr/bin/env python3
"""Compare PR 84 shard 05 with the same benchmarks and different trace linkage."""

from hashlib import sha256
import io
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/pr84-9v45-trace-linkage-native"
NAME = "pr84-9v45-trace-linkage"
REPO = "light-speak/luxo"
REF = "refs/heads/diagnostics/pr84-9v45-trace-linkage"
SLOTS = range(1, 9)
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
HEAD = "961708c215ee6d65e158f28a303bf7e772374adc"
DIAGNOSTIC_PARENT = "857608921dbc4b10e131d08ad1618de7238861eb"
SOURCE = {
    "A": {"sha": BASE, "tree": "a19a07dec0b57e1477a34b49971bda58ec4218e7"},
    "H": {"sha": HEAD, "tree": "bf64c8d8e57053c4574a7e049bdb06b07c99ec5e"},
}
HARNESS = "5376367706e217b18a676dfe932004a0f5419a04"
HARNESS_DIGESTS = {
    "run.py": "c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea",
    "manifest.json": "0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0",
    "go-capture.py": "b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9",
    "project.py": "ecc0ff8fea2b3d38dd0ee843a35847ce6c6bd38c888cbe3f613158f2516bf872",
}
FILES = {
    ".github/workflows/diagnose-pr84-9v45-shard05.yml",
    "scripts/diagnose-pr84-9v45-shard05/run.py",
}
PROFILE_SHA = "7d212d3a143c70f8978c46ccd56b12e5aaa184cb06bdb061b1dbade9a1e5dad3"


CPU = "AMD EPYC 9V45 96-Core Processor"
PACKAGE = "pkg/lux/api"
PROFILE = "api-non-identity"
STEM = "pkg-lux-api-api-non-identity"
LEAVES = (
    "BenchmarkBinaryErrorEnvelope/structured/decode/after-2",
    "BenchmarkBinaryErrorEnvelope/structured/decode/before-2",
    "BenchmarkWSStreamIdentityEnvelope/json/former-api-2",
)
SELECTOR = "|".join("/".join(f"^{part}$" for part in name[:-2].split("/")) for name in LEAVES)
TRACE_SYMBOLS = ("DecodeDebugTrace", "DecodeDebugTraceHeader", "decodeDebugTraceHeaderBytes", "decodeDebugSpan",
                 "decodeDebugSpans", "readDebugSpanList", "validateDebugTraceByteBudget")
HOT = (
    r"BinaryErrorEnvelope|DecodeBinaryError$|readBinaryErrorFields$|validateBinaryError$|decodeFormerBinaryError$|"
    r"benchmarkBinaryErrorDecode|WSStreamIdentityEnvelope|AppendJSONString$|AppendQuote\[go.shape.string\]$|"
    + r"api\.(" + "|".join(TRACE_SYMBOLS) + ")$"
)
SYMBOLS = (b"BenchmarkWSStreamIdentityEnvelope", b"benchmarkBinaryErrorDecode", b"DecodeBinaryError")
MODES = ("trace-free", "trace-header")
BENCH_ROOTS = {b"BenchmarkBinaryErrorEnvelope", b"BenchmarkWSStreamIdentityEnvelope"}
HEADER_TEST = b"TestDebugTraceFailureMarkerValidation"
TRACE_TEST = Path(PACKAGE) / "trace_encoding_test.go"
TRACE_TEST_SHA = {
    "A": "fd9747cf063b1422c721ca86cdbf6b2a66db7f3cfeda22bfc1d4d070b6b1fc51",
    "H": "6cbd0b94dbcc1dd0e8a69f33f6030cb24a132e96aa59fbe7c4085db141bcb91e",
}
FIXTURES = {
    "protocol_bench_test.go": {
        "sha256": "c693f55e6eb129196c5803be1aa625c075c5661d4ba50acb36dd375aae5bf10b",
        "span": [[140, 257]],
        "imports": ["bytes", "encoding/json", "fmt", "strings", "testing", "github.com/light-speak/luxo/pkg/lux/codec"],
    },
    "protocol_test.go": {
        "sha256": "8165d6656b411e435829a04dd30de505851bc9ea476b30339a619e15b3675a53",
        "span": [[21, 28]],
        "imports": ["testing"],
    },
    "stream_bench_test.go": {
        "sha256": "7b25510f1e0dd365682002af9d64985a5a4700b6d1cc4b5371ca7f732517f8a7",
        "span": [[248, 284]],
        "imports": ["strconv", "testing", "github.com/light-speak/luxo/pkg/lux/codec"],
    },
}
TRACE_BENCH = "trace_encoding_bench_test.go"
TRACE_BENCH_SPEC = {
    "sha256": "86220a6087746796388289140f172dca68f30201f48c7107b7ef84f285b59a16",
    "span": [[10, 30]],
    "imports": ["fmt", "testing"],
}
HEADER_SPANS = {"A": [[140, 154]], "H": [[240, 254]]}
PROJECTED_COMMON = {
    "protocol_bench_test.go": "d0309e29fca5dd4264d3ecedbde331769c723e0e10fa6eb1f5e4c78abd4f007b",
    "protocol_test.go": "e2b2122142a58e1a869be7ca14e3e9ede31ffc53a24d899f94e3dde5af7dcfaa",
    "stream_bench_test.go": "c5e0e09c7ecc04ae42ab00fc547dd4b09a1bf54724c6d4117dcc21df189c47aa",
}
PROJECTED = {
    "trace-free": PROJECTED_COMMON,
    "trace-header": {
        **PROJECTED_COMMON,
        TRACE_BENCH: "18cb091710c69be77be76e182bbf9e86e29bdaa27db6e0b4e8002f16aa337283",
        TRACE_TEST.name: "d1a72e99069d0cddc4345e1222addd7479075390d1736d419535953f1965ade2",
    },
}
OVERLAY_SHA = {
    "trace-free": "ac1d4377d6cd3b3e542aff0d5fa0de3d43848d6369c1039c2644fa770aec469c",
    "trace-header": "b98f3bdc4c9e875e99dfa7e5d093e630924a3315cb8b5cdeb21327dfdd6ec155",
}
GO_FIELDS = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN")
NATIVE_GO = ("go1.27.1", "linux", "amd64", "linux", "amd64", "v1", "1", "", "local")
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call("git", "--no-replace-objects", *args, cwd=cwd)


def text(data):
    return data.decode().strip()


def write(path, data):
    with path.open("x") as stream:
        json.dump(data, stream, indent=2, sort_keys=True)
        stream.write("\n")


def sha(data):
    return sha256(data).hexdigest()


def binding():
    need(BASE in text(git("show", "-s", "--format=%P", HEAD)).split(), "formal product revisions are unrelated")
    need(set(text(git("diff", "--no-renames", "--name-only", BASE, HEAD)).splitlines())
         == {str(TRACE_TEST), f"{PACKAGE}/trace.go"}, "unexpected product delta")
    for name, spec in {**FIXTURES, TRACE_BENCH: TRACE_BENCH_SPEC}.items():
        for role in SOURCE:
            need(sha(git("show", f"{SOURCE[role]['sha']}:{PACKAGE}/{name}")) == spec["sha256"], "formal measured fixture differs")
    for row in SOURCE.values():
        need(text(git("rev-parse", row["sha"] + "^{tree}")) == row["tree"], "wrong formal product tree")
    return {"source": SOURCE, "formalRun": 46303924254, "formalAttempt": 1, "formalJob": 141480538413,
            "harness": HARNESS, "profile": PROFILE, "leaves": list(LEAVES), "selector": SELECTOR,
            "previousNativeRun": 46313365712, "traceCorrectnessSHA256": TRACE_TEST_SHA, "headerSpans": HEADER_SPANS,
            "fixtureSourceSHA256": {name: spec["sha256"] for name, spec in {**FIXTURES, TRACE_BENCH: TRACE_BENCH_SPEC}.items()},
            "projectedFixtureSHA256": PROJECTED, "overlaySHA256": OVERLAY_SHA}


def activation():
    active = text(git("rev-parse", "HEAD"))
    need((os.environ["GITHUB_SHA"], os.environ["GITHUB_REPOSITORY"], os.environ["GITHUB_EVENT_NAME"], os.environ["GITHUB_REF"])
         == (active, REPO, "push", REF), "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == DIAGNOSTIC_PARENT, "unexpected diagnostic parent")
    need(set(text(git("diff", "--no-renames", "--name-status", DIAGNOSTIC_PARENT, active)).splitlines())
         == {"M\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


def boot():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def route():
    active, run, attempt = activation()
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    slot = int(os.environ["SLOT"])
    need(len(models) == 1 and slot in SLOTS and os.environ["RUNNER_ENVIRONMENT"] == "github-hosted", "wrong hosted runner")
    cpu = models.pop()
    if cpu == CPU:
        need(text(call("uname", "-sm")) == "Linux x86_64" and
             'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
             text(call("getconf", "_NPROCESSORS_ONLN")) == "4", "wrong original runner platform")
    return {"slot": slot, "head": active, "run": run, "attempt": attempt, "cpu": cpu, "matched": cpu == CPU, "boot": boot()}


def harness():
    checkout = Path(os.environ.get("PR84_NATIVE_HARNESS", ROOT / ".tmp/pr84-native-harness")).resolve()
    need(text(git("rev-parse", "HEAD", cwd=checkout)) == HARNESS, "wrong paired harness commit")
    path = checkout / "scripts/diagnose-pr83-amd"
    need(all(sha((path / name).read_bytes()) == value for name, value in HARNESS_DIGESTS.items()), "paired harness source differs")
    runtime = runpy.run_path(str(path / "run.py"))["measure"].__globals__
    runtime["CONFIG"] = {**runtime["CONFIG"], "cpu": CPU, "A": {"commit": BASE}}
    return runtime, path


def archive_source(role, target):
    target.mkdir()
    with tarfile.open(fileobj=io.BytesIO(git("archive", SOURCE[role]["sha"]))) as archive:
        members = archive.getmembers()
        for member in members:
            path = Path(member.name)
            need((member.isfile() or member.isdir()) and not path.is_absolute() and ".." not in path.parts and
                 path.name != ".gitattributes", "unexpected source archive member")
        archive.extractall(target, members=members)
    (target / ".tmp").mkdir()
    call("sh", target / "scripts/setup-modules.sh", target, cwd=target)


def build_tools(go, work, head, native):
    tools = work / "tools"
    tools.mkdir()
    for name in ("benchplan", "benchrun", "benchgate"):
        call(go, "build", "-p", "1", "-o", tools / name, "./scripts/" + name, cwd=head)
    if native:
        call(go, "install", BENCHSTAT, cwd=head, env={**os.environ, "GOBIN": str(tools)})
    profile = call(tools / "benchrun", "performance-profile")
    need(sha(profile) == PROFILE_SHA, "formal compiler profile differs")
    (OUT / "compile-profile.txt").write_bytes(profile)
    return tools


def plan(tools, output):
    expected, targets, batch, selected = (output / name for name in ("expected.json", "targets.tsv", "batch.tsv", "confirmation.json"))
    leaves = [{"Package": PACKAGE, "Name": name} for name in LEAVES]
    write(expected, {"Base": leaves, "Head": leaves})
    targets.write_text("".join(f"{PACKAGE}\t{name}\n" for name in LEAVES))
    call(tools / "benchplan", "--confirmation-plan", expected, targets, batch, selected)
    call(tools / "benchplan", "--verify-profile-batch", "confirmation", selected, batch)
    need(batch.read_text() == f"{PACKAGE}\t{PROFILE}\t{SELECTOR}\n", "formal confirmation leaf differs")
    return expected


def verify_projection(read, mode):
    need(sha(read(STEM + ".overlay.json")) == OVERLAY_SHA[mode], "reviewed test overlay differs")
    need(json.loads(read("projection.json")) == {"retained": PROJECTED[mode], "replaced": 129},
         "reviewed test projection differs")
    roots = read("roots.txt").splitlines()
    required = BENCH_ROOTS
    if mode == "trace-header":
        required = required | {b"BenchmarkDebugTraceIDDecoding", HEADER_TEST}
        need(read("header-check.raw").splitlines()[-1:] == [b"PASS"], "original header correctness test failed")
    need(set(roots) == required and len(roots) == len(required), "compiled test roots differ")
    name_prefix = "github.com/light-speak/luxo/pkg/lux/api."
    linked = {row.rsplit(maxsplit=1)[-1].removeprefix(name_prefix)
              for row in read("symbols.txt").decode().splitlines()} & set(TRACE_SYMBOLS)
    if mode == "trace-free":
        need(not linked, "a changed trace decoder was linked into the trace-free scope")
    else:
        need({"DecodeDebugTrace", "DecodeDebugTraceHeader"} <= linked, "a trace decoder was missing from the header scope")
    return sorted(linked)


def compile_arm(go, wrapper, runtime, projector, role, source, work, output, native):
    mode = output.name
    evidence = output / role
    evidence.mkdir()
    build = work / f"binary-{mode}-{role}"
    build.mkdir()
    fixtures = FIXTURES.copy()
    if mode == "trace-header":
        fixtures[TRACE_BENCH] = TRACE_BENCH_SPEC
        fixtures[TRACE_TEST.name] = {"sha256": TRACE_TEST_SHA[role], "span": HEADER_SPANS[role], "imports": ["testing"]}
    projected = build / "fixtures"
    write(evidence / "projection.json", projector(source, projected, PACKAGE, {"files": fixtures}))
    binary = build / (STEM + ".test")
    call(wrapper, "test", "-trimpath", "-c", f"-overlay={projected / 'overlay.json'}", "./" + PACKAGE, "-o", binary,
         cwd=source, env={**os.environ, "GOWORK": str(source / "go.work"),
                          "LUXO_WITNESS_REAL_GO": go, "LUXO_WITNESS_PROFILE_LOG": str(evidence)})
    info = call(go, "version", "-m", binary)
    need(info.splitlines()[0].endswith(b": go1.27.1") and b"\tbuild\tCGO_ENABLED=1\n" in info, "wrong linked Go compiler or CGO")
    if native:
        runtime["inspect_binary"](go, binary, evidence, HOT, work)
    else:
        (evidence / "buildinfo.txt").write_bytes(info)
        symbols = call(go, "tool", "nm", "-size", binary).decode().splitlines()
        (evidence / "symbols.txt").write_text("\n".join(line for line in symbols if re.search(HOT, line)) + "\n")
    cwd = source / PACKAGE
    (evidence / "roots.txt").write_bytes(call(binary, "-test.list=.*", cwd=cwd))
    if mode == "trace-header":
        result = call(binary, "-test.run=^" + HEADER_TEST.decode() + "$", "-test.count=1", cwd=cwd)
        (evidence / "header-check.raw").write_bytes(result)
    verify_projection(lambda name: (evidence / name).read_bytes(), mode)
    raw = runtime["sample"](binary, source, PACKAGE, SELECTOR, "1x")
    headers = {key: value.rstrip() for key, value in (line.split(b": ", 1) for line in raw.splitlines()
               if line.startswith((b"goos: ", b"goarch: ", b"cpu: ")))}
    cpu, platform = (CPU, (b"linux", b"amd64")) if native else (headers[b"cpu"].decode(), (headers[b"goos"], headers[b"goarch"]))
    runtime["inventory"](raw, LEAVES, cpu, PACKAGE, platform, one_iteration=True)
    (evidence / "inventory.raw").write_bytes(raw)
    return binary


def run(runtime, harness_path, route_record):
    native = route_record is not None
    proof = binding()
    os.environ.update(GOWORK="off", GOTOOLCHAIN="local", GOFLAGS="")
    if native:
        need(not os.environ.get("GOMAXPROCS"), "runner overrides Go startup CPU count")
    else:
        os.environ["GOMAXPROCS"] = "2"
    go = shutil.which("go")
    need(go is not None, "missing Go compiler")
    values = tuple(call(go, "env", *GO_FIELDS).decode().splitlines())
    need(values == NATIVE_GO if native else values[0] == "go1.27.1" and values[6] == "1", "wrong Go configuration")
    write(OUT / "binding.json", {**proof, "native": native, "go": dict(zip(GO_FIELDS, values)),
          "goSHA256": runtime["digest"](Path(go)), "host": text(call("uname", "-a"))})
    if native:
        (OUT / "lscpu.json").write_bytes(call("lscpu", "--json"))
    projector = runpy.run_path(str(harness_path / "project.py"))["project"]
    with TemporaryDirectory(prefix="pr84-9v45-trace-linkage-", dir=OUT.parent) as folder:
        work = Path(folder)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        arms = {role: work / role for role in SOURCE}
        for role, source in arms.items():
            archive_source(role, source)
        need((arms["A"] / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(), "Go workspaces differ")
        tools = build_tools(go, work, arms["H"], native)
        write(OUT / "tools.json", {path.name: runtime["digest"](path) for path in tools.iterdir()})
        wrapper = work / "go-wrapper/go"
        wrapper.parent.mkdir()
        shutil.copyfile(harness_path / "go-capture.py", wrapper)
        wrapper.chmod(0o700)
        for role, source in arms.items():
            need(sha((source / TRACE_TEST).read_bytes()) == TRACE_TEST_SHA[role], "source trace fixture differs")
        results = {}
        order = MODES if not native or route_record["slot"] % 2 else MODES[::-1]
        for mode in order:
            results[mode] = execute_mode(go, tools, wrapper, runtime, projector, arms, work, mode, native)
        if native:
            need(boot() == route_record["boot"], "runner changed during paired samples")
    result = {"native": native, "privateWorkRemoved": True, "modes": results, "modeOrder": order}
    if native:
        result["route"] = route_record
    write(OUT / ("result.json" if native else "preflight.json"), result)


def dependency_inventory(raw):
    # The generated test main points into the build cache, where A and H have different keys.
    generated = b"github.com/light-speak/luxo/pkg/lux/api.test\t"
    return [line for line in raw.splitlines() if not line.startswith(generated)]


def execute_mode(go, tools, wrapper, runtime, projector, arms, work, mode, native):
    output = OUT / mode
    output.mkdir()
    expected = plan(tools, output)
    binaries = {role: compile_arm(go, wrapper, runtime, projector, role, source, work, output, native)
                for role, source in arms.items()}
    deps = STEM + ".dependencies.tsv"
    need(dependency_inventory((output / "A" / deps).read_bytes()) ==
         dependency_inventory((output / "H" / deps).read_bytes()), "timed dependency closure differs")
    if not native:
        return {"discovered": LEAVES}
    samples = output / "samples"
    samples.mkdir()
    count = runtime["measure"](arms, binaries, PACKAGE, SELECTOR, LEAVES, samples)
    codes = runtime["gate"](tools, expected, arms["H"], samples, PACKAGE, LEAVES)
    return {"processes": count, "codes": codes}


def verify_sample(archive, route_record, runtime):
    data = json.loads(archive.read("binding.json"))
    need(all(data[key] == value for key, value in binding().items()) and data["native"] and
         tuple(data["go"][key] for key in GO_FIELDS) == NATIVE_GO, "native inputs differ")
    need(sha(archive.read("compile-profile.txt")) == PROFILE_SHA, "native compile profile differs")
    result = json.loads(archive.read("result.json"))
    order = MODES if route_record["slot"] % 2 else MODES[::-1]
    need(result["route"] == route_record and result["privateWorkRemoved"] and result["modes"].keys() == set(MODES)
         and tuple(result["modeOrder"]) == order, "incomplete matched native result")
    need(not any(name.endswith((".test", ".elf", ".exe")) for name in archive.namelist()), "artifact includes full binary")
    return {mode: verify_scope(archive, runtime, mode, result["modes"][mode]) for mode in MODES}


def verify_scope(archive, runtime, mode, result):
    def read(name):
        return archive.read(f"{mode}/{name}")

    codes = result["codes"]
    need(result["processes"] == 120 and codes.keys() == runtime["CONTROLS"] | {"AH-1.forward"} and
         all(type(code) is int and code in (0, 1) for code in codes.values()), "incomplete paired result")
    order = ["process\tblock\tpair\tcomparison\tside\tarm"]
    for block, pair, comparison, sides in runtime["schedule"]():
        for side in sides:
            point = (len(order), block, pair, comparison, ("left", "right")[side], comparison[side])
            order.append("\t".join(map(str, point)))
    need(read("samples/order.tsv").decode().splitlines() == order, "paired process order differs")
    need(read("batch.tsv").decode() == f"{PACKAGE}\t{PROFILE}\t{SELECTOR}\n", "native selector differs")
    sections, linkage = {}, {}
    for role in SOURCE:
        linkage[role] = verify_projection(lambda name: read(f"{role}/{name}"), mode)
        runtime["inventory"](read(f"{role}/inventory.raw"), LEAVES, CPU, PACKAGE, one_iteration=True)
        need(re.search(rb"\]\s+\.text\s+PROGBITS\s+", read(f"{role}/sections.txt")) and
             all(symbol in read(f"{role}/hot.txt") and symbol in read(f"{role}/symbols.txt") for symbol in SYMBOLS), "linked disassembly absent")
        info = read(f"{role}/buildinfo.txt")
        need(info.splitlines()[0].endswith(b": go1.27.1") and all(field in info for field in (b"\tbuild\tGOOS=linux\n",
             b"\tbuild\tGOARCH=amd64\n", b"\tbuild\tGOAMD64=v1\n", b"\tbuild\tCGO_ENABLED=1\n")), "wrong native ELF")
        sections[role] = json.loads(read(f"{role}/elf.json"))
        need(sections[role].keys() == {"fileSHA256", "text", "rodata"} and
             all(re.fullmatch("[0-9a-f]{64}", value) for value in sections[role].values()), "linked section digest absent")
    deps = STEM + ".dependencies.tsv"
    need(dependency_inventory(read(f"A/{deps}")) == dependency_inventory(read(f"H/{deps}")),
         "compiled dependency closure differs")
    for comparison in runtime["PAIRS"]:
        for block in (1, 2):
            for side in ("left", "right"):
                raw = read(f"samples/{comparison}-{block}.{side}.raw")
                runtime["inventory"](raw, LEAVES, CPU, PACKAGE, repeats=10)
    for gate, code in codes.items():
        report = read(f"samples/{gate}.gate.txt").decode()
        need("performance gate passed:" in report if code == 0 else runtime["rejected_gate"](report, gate.split("-")[0]),
             "gate result and official evaluator disagree")
    return {"codes": codes, "sections": sections, "traceSymbols": linkage, "textIdentical": sections["A"]["text"] == sections["H"]["text"],
            "hotDisassemblyIdentical": read("A/hot.txt") == read("H/hot.txt")}


def summarize(runtime):
    active, run, attempt = activation()
    artifacts = json.loads(call("gh", "api", f"repos/{REPO}/actions/runs/{run}/artifacts?per_page=100"))["artifacts"]
    entries = []
    for slot in SLOTS:
        name = f"{NAME}-{run}-{attempt}-{slot}"
        matches = [item for item in artifacts if item["name"] == name and not item["expired"]]
        need(len(matches) == 1, f"missing or repeated native slot {slot}")
        meta = matches[0]
        raw = call("gh", "api", f"repos/{REPO}/actions/artifacts/{meta['id']}/zip")
        identity = meta["workflow_run"]
        need((identity["head_sha"], identity["id"], identity["repository_id"]) == (active, int(run), 1199679598) and
             len(raw) == meta["size_in_bytes"] and meta["digest"] == "sha256:" + sha(raw), "native artifact identity differs")
        with ZipFile(io.BytesIO(raw)) as archive:
            need(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), "native archive damaged")
            row = json.loads(archive.read("route.json"))
            need((row["slot"], row["head"], row["run"], row["attempt"]) == (slot, active, run, attempt) and
                 row["matched"] == (row["cpu"] == CPU), "native CPU route differs")
            entry = {"route": row, "artifact": meta["id"], "digest": meta["digest"]}
            if row["matched"]:
                entry["modes"] = verify_sample(archive, row, runtime)
            else:
                need(archive.namelist() == ["route.json"], "unmatched slot entered the timed path")
            entries.append(entry)
    matched = [entry for entry in entries if entry["route"]["matched"]]
    need(len({entry["route"]["boot"] for entry in entries}) == len(SLOTS), "repeated runner boot")
    missing = [] if matched else [CPU]
    failed = {entry["route"]["slot"]: [key for key, scope in entry["modes"].items() if any(scope["codes"].values())]
              for entry in matched}
    failed = {slot: keys for slot, keys in failed.items() if keys}
    write(ROOT / ".tmp/pr84-9v45-trace-linkage-summary.json", {**binding(), "slots": entries, "matched": len(matched),
          "missingCPU": missing, "failed": failed})
    need(not missing and not failed, "original runner unavailable, unstable controls, or confirmed regression")


def main():
    mode = sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    if mode == ["--probe"]:
        row = route()
        write(OUT / "route.json", row)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
            print("matched=" + str(row["matched"]).lower(), file=stream)
        return
    runtime, path = harness()
    if mode == ["--summarize"]:
        summarize(runtime)
    elif mode == ["--preflight"]:
        need(text(git("rev-parse", "HEAD")) == DIAGNOSTIC_PARENT, "preflight checkout must be the previous diagnostic commit")
        run(runtime, path, None)
    else:
        need(not mode, "use --probe, --preflight or --summarize")
        row = route()
        need(row["matched"] and json.loads((OUT / "route.json").read_bytes()) == row, "unmatched or changed route")
        run(runtime, path, row)


if __name__ == "__main__":
    main()
