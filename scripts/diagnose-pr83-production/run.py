#!/usr/bin/env python3
"""Qualify the combined handler and scope 08 candidate on the original hosted CPUs."""

import gzip
from hashlib import sha256
from io import BytesIO
from itertools import product
import json
import os
import re
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "pr83-production"
OUT = ROOT / ".tmp" / (NAME + "-native")
SUMMARY = OUT.parent / (NAME + "-summary.json")
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
HEAD = "4ef1b1a267ab24b35c1e97cdf752756c3ca14196"
SOURCE = {
    "A": {"sha": BASE, "tree": "a19a07dec0b57e1477a34b49971bda58ec4218e7"},
    "H": {"sha": HEAD, "tree": "81f806f21c98c989475de115056dac2042ef751e"},
    "C": {"sha": HEAD, "tree": "a3f84905b5be1c41c985a6ab0efe9d2165f4db8d"},
}
ENGINE = "0bbbe20156af2fccc04f41e0b7401c06446bacc5"
ENGINE_SHA = "6cffaa566f25e2e027b82edc9598255ce732293b355a0313c6f73a4538ea5efc"
PROFILE_SHA = "91f603ea09eda28dfd60a961f19f1e3376b283789d20d78f4e43b59915d6f7d9"
CANDIDATE_PATCHES = {
    "scope01": {"tree": "15720f6f8fec3e9c6eed9a3d0d897f568238af46",
                "sha256": "a7ea50ea7508dd0a66aba669d0713c473e663b32cadb1ecea2c667cc86146c43"},
    "scope08": {"tree": "9bbe83534ee9b52053fa10f5bb7f3d5e57a2ddea",
                "sha256": "703280d02088088c434a6443a3334b18c7f90a2c871ac8ab7537e5d788226096"},
}
CANDIDATE_PATHS = ["pkg/lux/api/binary.go", "pkg/lux/api/router.go"]
PAIRS = ("AA", "HH", "CC", "AH", "AC", "HC")
SLOTS = range(1, 7)
FILES = {f".github/workflows/diagnose-{NAME}.yml",
         *(str((HERE / name).relative_to(ROOT)) for name in ("run.py", "scope01.patch.gz", "scope08.patch.gz"))}
REF = "refs/heads/diagnostics/" + NAME
REPO = "light-speak/luxo"
FORMAL_RUN = 46313958809
FOLLOWUP = {
    "run": 46337630929, "attempt": 1,
    "intelArtifacts": {"15341061544": "774c852b15af0b81e16acfe1af7053ee4c3543f856ea2fddaea785c6d4a1e0af",
                       "15340882032": "1ab92e227bbff0231a052c491bd11d1f40512e48b1ebad7beda51aca2c4b27ae"},
    "layoutRun": 46339136565, "layoutArtifact": 15341771477,
    "layoutSHA256": "f9702da81927c6216d11c5ef94b3247b462190037be7412615648f4fd527f41d",
}
PREVIOUS_NATIVE = {
    "run": 46343958510, "attempt": 1,
    "head": "053d93db596d7a37cc2fc2f419bee4ced08c6779",
    "candidateTree": CANDIDATE_PATCHES["scope01"]["tree"],
    "qualification": "verifier JSON key mismatch; repaired offline",
    "slots": {
        "2": {"artifact": 15344375892, "sha256": "8c9629c254e6add95c3f34417be84908c658854c3db05573a3d04f7fdccaf6b1",
              "confirmed": {"05": {"AC": ["BenchmarkWSJSONEnvelopeUnicode/ascii1024/before-2"]}}},
        "5": {"artifact": 15343254165, "sha256": "ea2a188a2c47a1e15101c19a7db5b2c1d0cbc1f13e46474511c7d68b95dabd7e",
              "confirmed": {"08": {"AC": ["BenchmarkBinarySelection/width=1/selected=1/branches=0/request-2",
                                           "BenchmarkBinarySelection/width=128/selected=1/branches=0/request-2",
                                           "BenchmarkBinarySelection/width=16/selected=1/branches=0/request-2",
                                           "BenchmarkHTTPCompletionSampling/0-2"]}}},
        "6": {"artifact": 15343413714, "sha256": "456358868323131c261a93bd5407f9e94bd9e3d5cd8f7b7f8b4119e822d02302",
              "confirmed": {"05": {"AC": ["BenchmarkWSJSONEnvelopeUnicode/ascii1024/before-2"]}}},
    },
}
FORMAL = {
    "01": {"job": 141507570188, "artifact": 15331564843,
           "logSHA256": "cedf7acce9292be77e9527d1cfb0fc941f174fe50e81399a827c0d87cb7a413c",
           "sha256": "dead9d13270df86688c337eaf3e61e56f18056de54159730fb243f57c580c2d4"},
    "05": {"job": 141507570194, "artifact": 15332072546,
           "logSHA256": "1ce94925011453aed4c3e73184889f5ac28b0a1c42e837d300603c0db125cdcd",
           "sha256": "0bba8711ba1211b14af7d1fa23c9eed0d94b550aef69a9b4df02011b05631104"},
    "08": {"job": 141507570205, "artifact": 15331739656,
           "logSHA256": "fe47d40576e735791d5ec143c804f40f659d53f33f399553706d9ce788bea72e",
           "sha256": "72eedfb2c2f946abc9edfe327cd7dc45d782ca510189bac9016822c56d562bd6"},
}
PACKAGE = "pkg/lux/api"
INTEL = "Intel(R) Xeon(R) 6975P-C"
AMD = "AMD EPYC 7763 64-Core Processor"
FIXTURES = {
    "handler_panic_bench_test.go": "01122e4a09e5c6d6a20018f47566fb801ad4888db504fd9d2c932be56146e302",
    "request_unicode_bench_test.go": "19e7c0283fa89c679533f893b688eaacb345fd9bf01409017b15753759f7ddc4",
    "binary_selection_bench_test.go": "28b8dc4368329a2c150ad5d808c5cfdabdf584ee98981fe8eadb21ac28c3b46d",
    "binary_selection_test.go": "5959544ceccb01e2679aec8032564480f18d90f1debb9b8a07a0e062dc7ca740",
}
SCOPE08_CONTROLS = tuple(sorted((
    "BenchmarkBinarySelection/width=1/selected=1/branches=2/request",
    "BenchmarkBinarySelection/width=16/selected=16/branches=4/request",
    "BenchmarkBinarySelection/width=1/selected=1/branches=16/request",
    "BenchmarkBinarySelection/width=128/selected=128/branches=0/request",
    "BenchmarkHTTPCompletionSampling/1",
    "BenchmarkHTTPCompletionSampling/100",
    "BenchmarkHTTPCompletionSampling/18446744073709551615",
)))
LOG_FIXTURE = "request_log_async_test.go"
LOG_FIXTURE_SHA = {
    "A": "ce47aebb7d132885536fe9eb2fb4a12b1f08d7b0d68ecc3b5f24b10b4dd720dc",
    "H": "18953d4af73fe0cdc9d8cbced337215e73f2eade18d892a31322534ca3a9c022",
    "C": "18953d4af73fe0cdc9d8cbced337215e73f2eade18d892a31322534ca3a9c022",
}
LOG_BENCH_SHA = "fb471af3aac33b78bc95c48e940b3895c3638e301f82e84026c471126d798fb6"
C_ENV = {"CC": "gcc", "CXX": "g++", "CGO_CFLAGS": "-O2 -g", "CGO_CPPFLAGS": "", "CGO_CXXFLAGS": "-O2 -g",
         "CGO_FFLAGS": "-O2 -g", "CGO_LDFLAGS": "-O2 -g", "GOEXPERIMENT": ""}
API_OVERLAY = "13ed9b58f43344fc4beee5c168faad0ba0fb4ab7d411541d9005b76d559a45d0"
OVERLAYS = {"01": "97de0ac5d2ed7d48121407c09f77362880de891ea94ec37bb3603e7e36464a81",
            "05": API_OVERLAY, "08": API_OVERLAY}
DIFF = {
    "internal/benchlayout/layout_test.go", "internal/benchlayout/profile.go",
    "pkg/lux/api/request_log_async.go", "pkg/lux/api/request_log_async_test.go",
    "scripts/benchplan/inventory.go", "scripts/benchplan/profiles_test.go",
    "scripts/benchrun/linked_fixtures_test.go", "scripts/benchrun/main.go",
    "scripts/benchrun/transport_fixtures.go", "scripts/benchrun/transport_fixtures_test.go",
}


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call("git", "--no-replace-objects", *args, cwd=cwd)


def text(data):
    return data.decode().strip()


def sha(data):
    return sha256(data).hexdigest()


def scopes(Scope):
    widths = (1, 128, 16)
    return {
        "01": Scope(INTEL, FORMAL["01"]["job"], PACKAGE, "api-handler-panic",
                    tuple(f"BenchmarkHandlerResponseBuffer/{name}" for name in ("BusinessError", "Bytes4KiB", "Empty", "Int")),
                    "BenchmarkHandlerResponseBuffer",
                    r"BenchmarkHandlerResponseBuffer|callHandler"),
        "05": Scope(INTEL, FORMAL["05"]["job"], PACKAGE, "api-non-identity",
                    tuple(f"BenchmarkWSJSONEnvelopeUnicode/ascii1024/{name}" for name in ("before", "strict")),
                    "BenchmarkWSJSONEnvelopeUnicode",
                    r"BenchmarkWSJSONEnvelopeUnicode|parseWSEnvelopeBeforeUnicode|parseWSEnvelopeUnicode"),
        "08": Scope(AMD, FORMAL["08"]["job"], PACKAGE, "api-non-identity",
                    tuple(f"BenchmarkBinarySelection/width={width}/selected=1/branches=0/request" for width in widths)
                    + ("BenchmarkHTTPCompletionSampling/0",), "BenchmarkBinarySelection",
                    r"BenchmarkBinarySelection|BenchmarkHTTPCompletionSampling|ParseBinaryRequestInto|decodeFieldMask|logHTTPCompletion"),
    }


def activation():
    active = text(git("rev-parse", "HEAD"))
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF")
    need(tuple(os.environ[key] for key in keys) == (active, REPO, "push", REF), "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == HEAD, "unexpected diagnostic parent")
    delta = set(text(git("diff", "--no-renames", "--name-status", HEAD, active)).splitlines())
    need(delta == {"A\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


def binding(engine):
    need(text(git("merge-base", BASE, HEAD)) == BASE, "formal product revisions are unrelated")
    need(set(text(git("diff", "--no-renames", "--name-only", BASE, HEAD)).splitlines()) == DIFF, "unexpected product delta")
    replay_candidate()
    for role, arm in SOURCE.items():
        revision = arm["tree"] if role == "C" else arm["sha"]
        need(text(git("rev-parse", revision + "^{tree}")) == arm["tree"], "wrong formal product tree")
        need(all(sha(git("show", f"{revision}:{PACKAGE}/{path}")) == digest for path, digest in FIXTURES.items()),
             "formal benchmark fixture differs")
        log_fixture = git("show", f"{revision}:{PACKAGE}/{LOG_FIXTURE}")
        benchmark = re.search(rb"^func BenchmarkHTTPCompletionSampling\([^\n]+\n.*?^}\n", log_fixture, re.M | re.S)
        need(sha(log_fixture) == LOG_FIXTURE_SHA[role] and benchmark is not None and sha(benchmark[0]) == LOG_BENCH_SHA,
             "HTTP completion fixture differs")
    return {"source": SOURCE, "formalRun": FORMAL_RUN, "formalAttempt": 1, "harness": engine["HARNESS"],
            "pairedEngine": ENGINE, "pairedEngineSHA256": ENGINE_SHA, "formalArtifacts": FORMAL,
            "candidatePatches": CANDIDATE_PATCHES, "candidatePaths": CANDIDATE_PATHS, "priorRuns": FOLLOWUP,
            "historicalNative": PREVIOUS_NATIVE, "scope08Controls": [name + "-2" for name in SCOPE08_CONTROLS],
            "scope05": {"before": "historical baseline parser", "strict": "current production parser"},
            "compilerEnvironment": C_ENV, "fixtureSHA256": FIXTURES, "logFixtureSHA256": LOG_FIXTURE_SHA,
            "completionBenchmarkSHA256": LOG_BENCH_SHA, "overlaySHA256": OVERLAYS,
            "scopes": {key: {**case._asdict(), "selectors": list(case.selectors)} for key, case in engine["SCOPES"].items()}}


def normalized_dependencies(raw, package):
    prefix = ("github.com/light-speak/luxo/" + package + ".test\t").encode()
    rows, count = [], 0
    for row in raw.splitlines():
        if row.startswith(prefix):
            fields = row.split(b"\t")
            need(len(fields) == 4 and fields[-1].startswith(b"/") and b"," not in fields[-1], "invalid generated test main")
            row = b"\t".join((*fields[:-1], b"<generated test main>"))
            count += 1
        rows.append(row)
    need(count == 1, "expected one generated test main")
    return b"\n".join(rows) + b"\n"


def compiler_receipt(go):
    settings = json.loads(call(go, "env", "-json", *C_ENV, "GOGCCFLAGS"))
    need({name: settings[name] for name in C_ENV} == C_ENV, "formal C or Go flags differ")
    return {"goEnv": settings, "ccVersion": text(call(settings["CC"], "--version")),
            "runnerImageVersion": os.environ.get("ImageVersion")}


def check_compiler_receipt(data):
    need(all(data["goEnv"].get(name) == value for name, value in C_ENV.items()), "archived compiler flags differ")
    need(data["ccVersion"] and data["runnerImageVersion"], "archived compiler identity missing")


def candidate_bytes(scope):
    patch = gzip.decompress((HERE / (scope + ".patch.gz")).read_bytes())
    need(sha(patch) == CANDIDATE_PATCHES[scope]["sha256"], "candidate patch SHA differs")
    return patch


def replay_candidate():
    with TemporaryDirectory(prefix="pr83-product-index-", dir=OUT.parent) as temporary:
        env = os.environ | {"GIT_INDEX_FILE": str(Path(temporary) / "index")}
        prefix = ("git", "--no-replace-objects", "-C", str(ROOT))

        def apply(scopes):
            call(*prefix, "read-tree", HEAD, env=env)
            for scope in scopes:
                subprocess.run([*prefix, "apply", "--cached", "--whitespace=error-all", "-"],
                               input=candidate_bytes(scope), env=env, check=True)
            call(*prefix, "diff", "--cached", "--check", env=env)
            return text(call(*prefix, "write-tree", env=env))

        for scope, receipt in CANDIDATE_PATCHES.items():
            need(apply((scope,)) == receipt["tree"], "individual candidate tree differs")
        tree = apply(CANDIDATE_PATCHES)
    need(tree == SOURCE["C"]["tree"] and text(git("diff", "--name-only", HEAD, tree)).splitlines() == CANDIDATE_PATHS,
         "combined candidate tree or changed paths differ")
    return tree


def archive_source(role, target):
    arm = SOURCE[role]
    revision = arm["tree"] if role == "C" else arm["sha"]
    target.mkdir()
    with tarfile.open(fileobj=BytesIO(git("archive", revision))) as archive:
        for member in archive.getmembers():
            path = Path(member.name)
            need((member.isfile() or member.isdir()) and not path.is_absolute() and ".." not in path.parts
                 and path.name != ".gitattributes", "unexpected source archive member")
        archive.extractall(target, filter="data")
    (target / ".tmp").mkdir()
    call("sh", target / "scripts/setup-modules.sh", target, cwd=target)


def schedule():
    for block, slot in product((1, 2), range(1, 11)):
        rotation = (slot - 1) % len(PAIRS)
        order = PAIRS[rotation:] + PAIRS[:rotation]
        if block == 2:
            order = order[::-1]
        sides = (0, 1) if (block + slot) % 2 == 0 else (1, 0)
        for pair, index in product(order, sides):
            yield block, slot, pair, ("left", "right")[index], pair[index]


def measure(runtime, case, arms, binaries, output):
    with (output / "order.tsv").open("x", buffering=1) as order:
        order.write("process\tblock\tpair\tcomparison\tside\tarm\n")
        for process, (block, slot, pair, side, role) in enumerate(schedule(), 1):
            order.write(f"{process}\t{block}\t{slot}\t{pair}\t{side}\t{role}\n")
            raw = runtime["sample"](binaries[role], arms[role], case.package, case.selector, "200ms")
            runtime["inventory"](raw, case.leaves, case.cpu, case.package)
            with (output / f"{pair}-{block}.{side}.raw").open("ab") as file:
                file.write(raw)
    need(process == 240, "incomplete native process count")
    return process


def gate_pair(runtime, tools, expected, case, arms, output, pair):
    path = output / pair
    path.mkdir()
    left, right = pair
    aliases = {"AA": left * 2, "HH": right * 2, "AH": pair}
    links = []
    for (alias, source), block, side in product(aliases.items(), (1, 2), ("left", "right")):
        suffix = f"-{block}.{side}.raw"
        target = path / (alias + suffix)
        os.link(output / (source + suffix), target)
        links.append(target)
    runtime["CONFIG"]["A"]["commit"] = BASE if left == "A" else HEAD
    try:
        return runtime["gate"](tools, expected, arms[right], path, case.package, case.leaves)
    finally:
        for file in links:
            file.unlink()


def execute_scope(engine, go, tools, wrapper, runtime, arms, work, key, case, native):
    output = OUT / key
    output.mkdir()
    expected = engine["plan"](tools, output, case)
    binaries = {role: engine["compile_arm"](go, tools, wrapper, runtime, role, source, work, output, case, native)
                for role, source in arms.items()}
    for suffix in ("overlay.json", "dependencies.tsv"):
        name = case.stem + "." + suffix
        inputs = [(output / role / name).read_bytes() for role in SOURCE]
        need(len(set(inputs)) == 1, f"stock benchmark {suffix} differs")
        if suffix == "overlay.json":
            need(sha(inputs[0]) == OVERLAYS[key], "stock profile overlay differs")
    if not native:
        return {"discovered": case.leaves}
    result = sample_case(runtime, tools, expected, case, arms, binaries, output)
    if key == "08":
        controls, control = output / "controls", case._replace(selectors=SCOPE08_CONTROLS)
        controls.mkdir()
        expected = engine["plan"](tools, controls, control)
        file_hashes = {}
        for role, binary in binaries.items():
            raw = runtime["sample"](binary, arms[role], control.package, control.selector, "1x")
            runtime["inventory"](raw, control.leaves, control.cpu, control.package, one_iteration=True)
            (controls / f"{role}-inventory.raw").write_bytes(raw)
            file_hashes[role] = runtime["digest"](binary)
        result["controls"] = sample_case(runtime, tools, expected, control, arms, binaries, controls)
        result["controls"]["binarySHA256"] = file_hashes
    return result


def sample_case(runtime, tools, expected, case, arms, binaries, output):
    samples = output / "samples"
    samples.mkdir()
    runtime["CONFIG"]["cpu"] = case.cpu
    count = measure(runtime, case, arms, binaries, samples)
    comparisons = {pair: gate_pair(runtime, tools, expected, case, arms, samples, pair) for pair in PAIRS[3:]}
    return {"processes": count, "comparisons": comparisons}


def verify_binaries(read, runtime, key, case):
    overlays, dependencies, sections = [], [], {}
    for role in SOURCE:
        path = f"{role}/{case.stem}"
        overlay = read(path + ".overlay.json")
        need(sha(overlay) == OVERLAYS[key], "archived compiler overlay differs")
        normalized = read(path + ".dependencies.tsv")
        need(normalized == normalized_dependencies(read(path + ".dependencies.raw.tsv"), case.package),
             "archived compiler dependency normalization differs")
        overlays.append(overlay)
        dependencies.append(normalized)
        runtime["inventory"](read(f"{role}/inventory.raw"), case.leaves, case.cpu, case.package, one_iteration=True)
        info = read(f"{role}/buildinfo.txt")
        need(info.splitlines()[0].endswith(b": go1.27.1") and all(field in info for field in
             (b"\tbuild\tGOOS=linux\n", b"\tbuild\tGOARCH=amd64\n", b"\tbuild\tGOAMD64=v1\n", b"\tbuild\tCGO_ENABLED=1\n")),
             "wrong native compiler")
        symbols = {name.split("/")[0].encode() for name in case.leaves}
        if key == "01":
            symbols.add(b"callHandler")
        for evidence in ("symbols", "hot"):
            need(all(symbol in read(f"{role}/{evidence}.txt") for symbol in symbols),
                 "linked benchmark or handler missing")
        need(re.search(rb"\]\s+\.text\s+PROGBITS\s+", read(f"{role}/sections.txt")), "linked ELF sections missing")
        section = json.loads(read(f"{role}/elf.json"))
        need(section.keys() == {"fileSHA256", "text", "rodata"} and
             all(re.fullmatch("[0-9a-f]{64}", value) for value in section.values()), "invalid ELF digest")
        sections[role] = section
    need(len(set(overlays)) == len(set(dependencies)) == 1, "archived benchmark inputs differ")
    return sections


def verify_gates(read, runtime, case, comparisons):
    need(set(comparisons) == set(PAIRS[3:]), "missing three-arm gates")
    confirmed, codes = {}, {}
    valid = {f"github.com/light-speak/luxo/{case.package}/{name.removeprefix('Benchmark')}" for name in case.leaves}
    for pair, gates in comparisons.items():
        need(gates.keys() == runtime["CONTROLS"] | {"AH-1.forward"} and
             all(type(code) is int and code in (0, 1) for code in gates.values()), "incomplete control or strict gate")
        for name, code in gates.items():
            report = read(f"samples/{pair}/{name}.gate.txt").decode()
            need(("performance gate passed:" in report) if code == 0 else runtime["rejected_gate"](report, name.split("-")[0]),
                 "strict verdict differs from the recorded gates")
            if name == "AH-1.forward":
                findings = re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M)
                need(len(set(findings)) == len(findings) and
                     all(leaf in valid and unit in {"sec/op", "B/op", "allocs/op"} for leaf, unit in findings) and
                     bool(findings) == bool(code), "unrecognized recorded regression")
                confirmed[pair] = [{"leaf": leaf, "metric": unit} for leaf, unit in findings]
            if pair != "AH" or name != "AH-1.forward":
                codes[f"{pair}/{name}"] = code
    return {"codes": codes, "allComparisons": comparisons, "confirmed": confirmed}


def verify_scope(archive, runtime, key, case, result):
    check_compiler_receipt(json.loads(archive.read("compiler-settings.json")))
    def read(name):
        return archive.read(f"{key}/{name}")
    verdict = verify_samples(read, runtime, case, result)
    verdict["sections"] = verify_binaries(read, runtime, key, case)
    if key == "08":
        control, witness = case._replace(selectors=SCOPE08_CONTROLS), result["controls"]
        need(witness["binarySHA256"] == {role: data["fileSHA256"] for role, data in verdict["sections"].items()},
             "additional scope 08 controls did not reuse the original three binaries")
        for role in SOURCE:
            runtime["inventory"](read(f"controls/{role}-inventory.raw"), control.leaves, control.cpu,
                                 control.package, one_iteration=True)
        evidence = verify_samples(lambda name: read(f"controls/{name}"), runtime, control, witness)
        verdict["productionControls"] = evidence
        verdict["codes"].update({f"controls/{name}": code for name, code in evidence["codes"].items()})
    return verdict


def verify_samples(read, runtime, case, result):
    need(result["processes"] == 240, "incomplete three-arm sample")
    order = ["process\tblock\tpair\tcomparison\tside\tarm"] + [
        "\t".join(map(str, (index, *point))) for index, point in enumerate(schedule(), 1)]
    need(read("samples/order.tsv").decode().splitlines() == order, "paired process order differs")
    for pair, block, side in product(PAIRS, (1, 2), ("left", "right")):
        runtime["inventory"](read(f"samples/{pair}-{block}.{side}.raw"), case.leaves, case.cpu, case.package, repeats=10)
    return verify_gates(read, runtime, case, result["comparisons"])



def configure(checkout):
    need(text(git("rev-parse", "HEAD", cwd=checkout)) == ENGINE, "wrong paired engine revision")
    entry = checkout / "scripts/diagnose-pr83-query-first/run.py"
    need(sha(entry.read_bytes()) == ENGINE_SHA, "reviewed engine source differs")
    engine = runpy.run_path(str(entry))["main"].__globals__
    selected = scopes(engine["Scope"])
    compile_arm, run, write = (engine[key] for key in ("compile_arm", "run", "write"))

    def compile_with_record(go, tools, wrapper, runtime, role, source, work, output, case, native):
        binary = compile_arm(go, tools, wrapper, runtime, role, source, work, output, case, native)
        path = output / role / (case.stem + ".dependencies.tsv")
        raw = path.with_suffix(".raw.tsv")
        path.rename(raw)
        path.write_bytes(normalized_dependencies(raw.read_bytes(), case.package))
        return binary

    def run_with_record(runtime, path, route):
        need(route is not None and route["matched"], "timing requires a matching runner")
        go = shutil.which("go")
        need(go is not None, "missing Go compiler")
        compiler = compiler_receipt(go)
        check_compiler_receipt(compiler)
        write(OUT / "compiler-settings.json", compiler)
        run(runtime, path, route)

    def write_named(path, data):
        old_summary = OUT.parent / "pr83-query-first-summary.json"
        write(SUMMARY if path == old_summary else path, data)

    engine.update(ROOT=ROOT, OUT=OUT, NAME=NAME, REF=REF, FILES=FILES, BASE=BASE, HEAD=HEAD, SOURCE=SOURCE,
                  SLOTS=SLOTS, SCOPES=selected, CPUS={case.cpu for case in selected.values()},
                  PROFILE_SHA=PROFILE_SHA, OVERLAY_DIGESTS=OVERLAYS, call=call, git=git, activation=activation,
                  binding=lambda: binding(engine), compile_arm=compile_with_record, archive_source=archive_source,
                  execute_scope=lambda *args: execute_scope(engine, *args), verify_scope=verify_scope,
                  run=run_with_record, write=write_named)
    return engine


if __name__ == "__main__":
    need(sys.argv[1:] in ([], ["--probe"], ["--summarize"]), "use --probe or --summarize")
    configure(OUT.parent / "pr83-remaining-engine")["main"]()
