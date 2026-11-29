"""Time real stream preparation in a normal application on both original Xeon CPUs."""
import importlib.util
import io
import json
from hashlib import sha256
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
REPO = "light-speak/luxo"
BRANCH = "diagnostics/pr83-gateway-8573c"
PREFIX = "pr83-gateway-timing"
OUTPUT = ROOT / ".tmp/pr83-gateway-timing-evidence"
INPUT = ROOT / ".tmp/gateway-input"
HARNESS = ROOT / ".tmp/gateway-timing-tools/scripts/diagnose-pr83-amd"
PARENT = "784e9e2973059bba1ab0ebd28fb4fb20e0283f59"
HARNESS_COMMIT = "5376367706e217b18a676dfe932004a0f5419a04"
HARNESS_FILES = {
    "run.py": "c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea",
    "manifest.json": "0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0",
}
BASE_CPU = "Intel(R) Xeon(R) 6975P-C"
MEASURE_CPU = "INTEL(R) XEON(R) PLATINUM 8573C"
BASE_RUN = 46213400757
BASE_ATTEMPT = 1
BASE_SUMMARY = (15290498510, "sha256:317fc3f8975c04f10c116aac3e7c5bc1c80b505bab99ce22892da034cee3e74f")
SLOTS = range(1, 9)
PACKAGE = "pkg/lux/luvia"
MODES = ("authenticated", "cleared")
NAMES = tuple("BenchmarkOrdinaryGatewayPreparedStream/" + mode + "-2" for mode in MODES)
JSON_FIELDS = {"Go", "OS", "Architecture", "Procs", "Cases"}
SAMPLE_FIELDS = {"Mode", "Iterations", "ElapsedNS", "Bytes", "Allocations"}
TIMING = HERE / "timing.go.txt"
TIMING_SHA = "d79b26153803ff690ca99e5f122bde50c80fab855cbc437d6cb5333a5693ca6b"
BASE_APP = HERE.parent / "diagnose-pr83-gateway/application.go.txt"
BASE_APP_SHA = "ba980b99c94766e9336dc42af7ea7e55284a7658d841a239db102bb1b6e5c603"
PROJECTION_SHA = "c6362f2e883e698d3faf177b935a7b6eb4061a1710fdab1eb40d1cd13f99f540"
PREVIOUS = {"run": 46212629394, "attempt": 1, "head": "7fa32867a00db617b79bbf668532a33c8307f4f1", "go": "go1.27.1",
            "cpu": "Intel(R) Xeon(R) 6975P-C", "artifacts": {
                "15291050022": "1917d38fc26d0c712bdc38fc20932a5b50a5791900bdf0713e793f4eff69150a",
                "15290975194": "a78fe7b7470aaf4e2cbb9e576f80878b30db5176587b4d62a3a5b157689a3ec5",
            }}
DIFF = [".github/workflows/diagnose-pr83-gateway-timing.yml", "scripts/diagnose-pr83-gateway-timing/run.py"]
CONTRASTS = ("AA", "HH", "AH")
GATE_KEYS = {f"{key}-{block}.{side}" for key in ("AA", "HH") for block in (1, 2)
             for side in ("forward", "reverse")} | {"AH-1.forward"}


def require(ok, problem):
    if not ok:
        raise RuntimeError(problem)


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def call(*args, directory=ROOT):
    return subprocess.check_output(args, cwd=directory)


def git(repo, *args):
    return call("git", "--no-replace-objects", "-C", repo, *args).decode().strip()


def record(path, data):
    with path.open("x") as out:
        json.dump(data, out, indent=2, sort_keys=True)
        out.write("\n")


def load(path, name):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def project(source):
    require(sha256(source).hexdigest() == BASE_APP_SHA, "signed Gateway fixture changed")
    text = source.decode()
    changes = (
        ('\n\t"encoding/json"', ""),
        ('\n\t"os"', ""),
        ('''func main() {
	if len(os.Args) != 2 || (os.Args[1] != "authenticated" && os.Args[1] != "cleared") {
		log.Fatal("expected authenticated or cleared")
	}
	mode := os.Args[1]''', 'func scenario(mode string) sample {'),
        ("\tunaryCalls, preparedCalls := 0, 0\n", """\tunaryCalls, preparedCalls := 0, 0
	checking := true
	var preparedContext context.Context
"""),
        ('''		if err := checkIdentity(ctx, identity, authenticated); err != nil {
			return nil, err
		}
		preparedCalls++''', '''		if checking {
			if err := checkIdentity(ctx, identity, authenticated); err != nil {
				return nil, err
			}
			preparedCalls++
		}'''),
        ("\t\tsubscription.Close()\n", "\t\tsubscription.Close()\n\t\tpreparedContext = r.Context()\n"),
        ("\tdefer cancel()\n\tmust(router.CloseRequestLogs(ctx))", "\tmust(router.CloseRequestLogs(ctx))\n\tcancel()"),
        ('''	must(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"mode": mode, "status": writer.code, "unary": unaryCalls, "prepared": preparedCalls, "logs": 1,
	}))''', '''	if preparedContext == nil {
		log.Fatal("production middleware did not provide a context")
	}
	checking = false
	return measure(router, preparedContext, mode)'''),
    )
    for old, new in changes:
        require(text.count(old) == 1, "unexpected signed fixture shape")
        text = text.replace(old, new)
    return text.encode()


def projected():
    app = project(BASE_APP.read_bytes())
    require(sha256(app).hexdigest() == PROJECTION_SHA and digest(TIMING) == TIMING_SHA, "timing fixture changed")
    return app


def bound_head():
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ["GITHUB_SHA"] == head and os.environ["GITHUB_REPOSITORY"] == REPO and
            os.environ["GITHUB_EVENT_NAME"] == "push" and os.environ["GITHUB_REF"] == "refs/heads/" + BRANCH,
            "unexpected timing event")
    require(git(ROOT, "show", "-s", "--format=%P", head) == PARENT and
            git(ROOT, "diff", "--name-status", PARENT, head).splitlines() == ["M\t" + name for name in DIFF],
            "unexpected diagnostic parent or scope")
    projected()
    return head


def boot():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def route():
    head = bound_head()
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    slot = int(os.environ["SLOT"])
    require(os.environ["RUNNER_KIND"] == "github-hosted" and slot in SLOTS and len(models) == 1, "unexpected native route")
    cpu = models.pop()
    if cpu == MEASURE_CPU:
        require(call("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                call("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong matching native platform")
    return {"slot": slot, "cpu": cpu, "matched": cpu == MEASURE_CPU, "boot": boot(), "head": head,
            "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}


def validate_sample(raw, cpu):
    row = json.loads(raw)
    require(set(row) == JSON_FIELDS and (row["Go"], row["OS"], row["Architecture"], row["Procs"]) ==
            ("go1.27.1", "linux", "amd64", 2) and len(row["Cases"]) == len(MODES), "wrong ordinary sample envelope")
    lines = ["goos: linux", "goarch: amd64", "pkg: github.com/light-speak/luxo/" + PACKAGE, "cpu: " + cpu]
    for sample, mode, name in zip(row["Cases"], MODES, NAMES):
        require(set(sample) == SAMPLE_FIELDS and sample["Mode"] == mode and
                all(type(sample[key]) is int for key in ("Iterations", "ElapsedNS", "Bytes", "Allocations")) and
                1 <= sample["Iterations"] <= 1_000_000_000 and 200_000_000 <= sample["ElapsedNS"] <= 30_000_000_000 and
                sample["Bytes"] >= 0 and sample["Allocations"] >= 0, "invalid or incomplete timed mode")
        n = sample["Iterations"]
        lines.append(f"{name}\t{n}\t{sample['ElapsedNS']/n:.6f} ns/op\t{sample['Bytes']//n} B/op\t{sample['Allocations']//n} allocs/op")
    return ("\n".join([*lines, "PASS", ""])).encode()


def original_tools(cpu, product):
    path = HARNESS / "run.py"
    require(git(HARNESS, "rev-parse", "HEAD") == HARNESS_COMMIT and
            all(digest(HARNESS / name) == value for name, value in HARNESS_FILES.items()), "wrong gate harness")
    runtime = load(path, "exact_gate")
    runtime.CONFIG = {**runtime.CONFIG, "cpu": cpu, "A": {"commit": product["A"][0]}}
    return runtime


def toolchain():
    names = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOFLAGS", "GOWORK")
    values = call("go", "env", *names).decode().splitlines()
    require(values == ["go1.27.1", "linux", "amd64", "linux", "amd64", "v1", "1", "", "off"], "wrong Go or flags")
    return dict(zip(names, values))


def build_tools(source, work):
    tools = work / "tools"
    tools.mkdir()
    for name in ("benchgate", "benchplan"):
        call("go", "build", "-p", "1", "-o", tools / name, "./scripts/" + name, directory=source)
    subprocess.run(["go", "install", "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"],
                   check=True, cwd=source, env={**os.environ, "GOBIN": str(tools)})
    record(OUTPUT / "tools.json", {path.name: digest(path) for path in tools.iterdir()})
    return tools


def build(role, product, runtime, work):
    source = work / role
    source.mkdir()
    commit = product[role][0]
    with tarfile.open(fileobj=io.BytesIO(call("git", "--no-replace-objects", "-C", INPUT, "archive", commit))) as tar:
        require(not any(Path(name).name == ".gitattributes" for name in tar.getnames()), "product archive changed")
        tar.extractall(source, filter="data")
    app, timed = source / "gateway_witness.go", source / "gateway_measure.go"
    app.write_bytes(projected())
    shutil.copyfile(TIMING, timed)
    binary = work / ("app-" + role)
    deps = call("go", "list", "-deps", app, timed, directory=source)
    require(b"testing" not in deps.splitlines() and b"github.com/light-speak/luxo/pkg/lux/luvia" in deps.splitlines(),
            "test or missing production dependency")
    call("go", "build", "-trimpath", "-buildvcs=false", "-o", binary, app, timed, directory=source)
    evidence = OUTPUT / role
    evidence.mkdir()
    (evidence / "dependencies.txt").write_bytes(deps)
    runtime.inspect_binary("go", binary, evidence, r"newGateway|PrepareInternalStream|prepareStreamHandler|AuthMiddleware|main.measureBatch", work)
    return source, binary


def schedule_rows(original):
    for block, pair, letter, sides in original:
        for side in sides:
            yield block, pair, letter, ("left", "right")[side], letter[side]


def collect(runtime, arms, folder, cpu):
    folder.mkdir()
    schedule = list(schedule_rows(runtime.schedule()))
    require(len(schedule) == 120 and len(set(schedule)) == 120, "wrong paired process shape")
    with (folder / "order.jsonl").open("x", buffering=1) as order:
        for index, (block, pair, letters, side, arm) in enumerate(schedule, 1):
            source, binary = arms[arm]
            sample = subprocess.check_output([binary], cwd=source, timeout=45)
            raw = validate_sample(sample, cpu)
            runtime.inventory(raw, NAMES, cpu, PACKAGE)
            record_row = {"process": index, "block": block, "pair": pair, "comparison": letters, "side": side,
                          "arm": arm, "sample": json.loads(sample)}
            print(json.dumps(record_row), file=order)
            with (folder / f"{letters}-{block}.{side}.raw").open("ab") as stream:
                stream.write(raw)
    return len(schedule)


def received_gates(report, codes):
    require(codes.keys() == GATE_KEYS and all(type(value) is int and value in (0, 1) for value in codes.values()),
            "missing strict and same-side gates")
    confirmed = re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M)
    allowed = {"github.com/light-speak/luxo/" + PACKAGE + "/" + name.removeprefix("Benchmark") for name in NAMES}
    require(len(confirmed) == len(set(confirmed)) and
            all(name in allowed and unit in {"sec/op", "B/op", "allocs/op"} for name, unit in confirmed) and
            bool(confirmed) == bool(codes["AH-1.forward"]), "raw strict verdict differs")
    return {"confirmed": confirmed, "noisyControls": sorted(key for key, code in codes.items()
                                                           if key != "AH-1.forward" and code)}


def witness(slot):
    probe = load(HERE.parent / "diagnose-pr83-gateway/probe.py", "signed_gateway")
    binding = probe.bind(INPUT)
    require(binding["appSHA256"] == BASE_APP_SHA, "wrong source for ordinary timings")
    runtime = original_tools(slot["cpu"], binding["revisions"])
    with TemporaryDirectory(prefix="ordinary-time-", dir=OUTPUT.parent) as temporary:
        work = Path(temporary)
        os.environ.update(GOCACHE=str(work / "cache"), TMPDIR=str(work), GOTMPDIR=str(work), GOMAXPROCS="2")
        os.environ.pop("GOEXPERIMENT", None)
        os.environ.pop("GODEBUG", None)
        record(OUTPUT / "binding.json", {"product": binding, "toolchain": toolchain(), "priorCorrectness": PREVIOUS,
                                          "sampleAppSHA256": PROJECTION_SHA, "timingSHA256": TIMING_SHA, "boot": boot()})
        arms = {role: build(role, binding["revisions"], runtime, work) for role in ("A", "H")}
        tools = build_tools(arms["H"][0], work)
        folder = OUTPUT / "samples"
        count = collect(runtime, arms, folder, slot["cpu"])
        expected = folder / "expected.json"
        leaves = [{"Package": PACKAGE, "Name": name} for name in NAMES]
        record(expected, {"Base": leaves, "Head": leaves})
        codes = runtime.gate(tools, expected, arms["H"][0], folder, PACKAGE, NAMES)
        result = received_gates((folder / "AH-1.forward.gate.txt").read_text(), codes)
        require(boot() == slot["boot"], "timing host changed")
    record(OUTPUT / "status.json", {"route": slot, "processes": count, "temporaryRemoved": True,
                                     "gateCodes": codes, "result": result})


def artifact_meta(matches, name, head, run):
    found = [item for item in matches if not item["expired"] and item["name"] == name and
             item["workflow_run"]["head_sha"] == head and item["workflow_run"]["id"] == int(run)]
    require(len(found) == 1, "missing or duplicate signed CPU artifact")
    return found[0]


def artifact_zip(meta):
    raw = call("gh", "api", f"repos/{REPO}/actions/artifacts/{meta['id']}/zip")
    require(len(raw) == meta["size_in_bytes"] and "sha256:" + sha256(raw).hexdigest() == meta["digest"], "bad artifact signature")
    archive = ZipFile(io.BytesIO(raw))
    require(len(archive.namelist()) == len(set(archive.namelist())) and archive.testzip() is None, "bad artifact ZIP")
    return archive


def slot_zip(matches, expected_head, run, attempt, expected_cpu, slot):
    meta = artifact_meta(matches, f"{PREFIX}-{run}-{attempt}-{slot}", expected_head, run)
    with artifact_zip(meta) as archive:
        row = json.loads(archive.read("route.json"))
        require(row["slot"] == slot and row["head"] == expected_head and row["run"] == str(run) and
                row["attempt"] == str(attempt) and row["matched"] == (row["cpu"] == expected_cpu) and row["boot"],
                "wrong authenticated CPU route")
        result = {"artifact": meta["id"], "digest": meta["digest"], "route": row}
        if not row["matched"]:
            require(archive.namelist() == ["route.json"], "unsupported runner ran timing")
            return result
        evidence = json.loads(archive.read("status.json"))
        binding = json.loads(archive.read("binding.json"))
        require(evidence["route"] == row and evidence["temporaryRemoved"] is True and
                archive.read("module-cache-clean.txt") == b"module_cache_removed=true\n" and
                binding["boot"] == row["boot"] and binding["priorCorrectness"] == PREVIOUS and
                binding["sampleAppSHA256"] == PROJECTION_SHA and binding["timingSHA256"] == TIMING_SHA,
                "wrong timing/cleanup binding")
        live_probe = load(HERE.parent / "diagnose-pr83-gateway/probe.py", "verdict_gateway")
        require(binding["product"]["appSHA256"] == BASE_APP_SHA and binding["product"]["revisions"] ==
                {arm: list(pair) for arm, pair in live_probe.PRODUCT.items()}, "candidate archive source changed")
        check_samples(archive, row["cpu"], evidence["processes"])
        verified = received_gates(archive.read("samples/AH-1.forward.gate.txt").decode(), evidence["gateCodes"])
        require(json.loads(json.dumps(verified)) == evidence["result"], "gate verdict changed")
        return {**result, "verdict": verified}


def check_samples(archive, cpu, count):
    rows = [json.loads(row) for row in archive.read("samples/order.jsonl").splitlines()]
    require(count == len(rows) == 120, "incomplete authenticated paired samples")
    order = []
    for block in (1, 2):
        for pair in range(1, 11):
            sides = (0, 1) if (block + pair) % 2 == 0 else (1, 0)
            order.extend((block, pair, key, ("left", "right")[side], key[side]) for key in CONTRASTS for side in sides)
    groups = {}
    for index, (row, key) in enumerate(zip(rows, order), 1):
        require(row["process"] == index and tuple(row[field] for field in ("block", "pair", "comparison", "side", "arm")) == key,
                "recorded comparison order changed")
        block, _, comp, side, _ = key
        groups.setdefault((comp, block, side), []).append(validate_sample(json.dumps(row["sample"]), cpu))
    for (comp, block, side), raw in groups.items():
        require(len(raw) == 10 and b"".join(raw) == archive.read(f"samples/{comp}-{block}.{side}.raw"),
                "raw performance inputs do not match processes")


def artifacts(run):
    return json.loads(call("gh", "api", f"repos/{REPO}/actions/runs/{run}/artifacts?per_page=100"))["artifacts"]


def previous_slots():
    run = json.loads(call("gh", "api", f"repos/{REPO}/actions/runs/{BASE_RUN}/attempts/{BASE_ATTEMPT}"))
    require((run["id"], run["run_attempt"], run["head_sha"], run["conclusion"]) ==
            (BASE_RUN, BASE_ATTEMPT, PARENT, "failure"), "wrong previous two-CPU attempt")
    metas = artifacts(BASE_RUN)
    name = f"{PREFIX}-summary-{BASE_RUN}-{BASE_ATTEMPT}"
    meta = artifact_meta(metas, name, PARENT, BASE_RUN)
    require((meta["id"], meta["digest"]) == BASE_SUMMARY, "previous summary identity changed")
    with artifact_zip(meta) as archive:
        require(archive.namelist() == [PREFIX + "-summary.json"], "wrong prior summary contents")
        old = json.loads(archive.read(PREFIX + "-summary.json"))
    require(old["head"] == PARENT and old["priorCorrectness"] == PREVIOUS and old["onlyOrdinaryPreparedStreamScope"] is True and
            old["missingCPUs"] == [MEASURE_CPU] and old["failedSlots"] == [], "wrong reusable 6975P-C scope")
    slots = [slot_zip(metas, PARENT, BASE_RUN, BASE_ATTEMPT, BASE_CPU, slot) for slot in SLOTS]
    require(slots == old["slots"] and [row["route"]["slot"] for row in slots if row["route"]["matched"]] == list(range(1, 8)),
            "incomplete prior 6975P-C slots")
    return slots


def verify_matrix(rows, prior):
    require(all(sorted(row["route"]["slot"] for row in side) == list(SLOTS) and
            len({row["route"]["boot"] for row in side}) == len(SLOTS) for side in (rows, prior)),
            "missing signed slots or duplicate boot")
    timing = [row for row in rows if row["route"]["matched"]]
    historical = [row for row in prior if row["route"]["matched"]]
    require(len(historical) == 7 and all(row["route"]["cpu"] == BASE_CPU and
            not row["verdict"]["confirmed"] and not row["verdict"]["noisyControls"] for row in historical),
            "prior 6975P-C measurements incomplete or rejected")
    require(all(row["route"]["cpu"] == MEASURE_CPU for row in timing), "another CPU performed the 8573C timing")
    missing = [] if timing else [MEASURE_CPU]
    failed = [row["route"]["slot"] for row in timing
              if row["verdict"]["confirmed"] or row["verdict"]["noisyControls"]]
    return missing, failed


def summarize():
    head = bound_head()
    run = os.environ["GITHUB_RUN_ID"]
    attempt = os.environ["GITHUB_RUN_ATTEMPT"]
    metas = artifacts(run)
    rows = [slot_zip(metas, head, run, attempt, MEASURE_CPU, slot) for slot in SLOTS]
    prior = previous_slots()
    missing, failed = verify_matrix(rows, prior)
    (ROOT / ".tmp").mkdir(exist_ok=True)
    record(ROOT / ".tmp/pr83-gateway-timing-summary.json", {
        "head": head, "priorCorrectness": PREVIOUS, "missingCPUs": missing, "failedSlots": failed,
        "onlyOrdinaryPreparedStreamScope": True, "slots": rows,
        "reused6975P-C": {"run": BASE_RUN, "attempt": BASE_ATTEMPT, "head": PARENT,
                        "summaryArtifact": BASE_SUMMARY[0], "summaryDigest": BASE_SUMMARY[1], "slots": prior},
    })
    require(not missing and not failed, "the combined ordinary prepared-stream gate remains incomplete or failed")


def main():
    if sys.argv[1:] == ["--summarize"]:
        summarize()
        return
    slot = route()
    OUTPUT.mkdir(parents=True, exist_ok=True)
    if sys.argv[1:] == ["--probe"]:
        record(OUTPUT / "route.json", slot)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as out:
            print("matched=" + str(slot["matched"]).lower(), file=out)
        return
    require(not sys.argv[1:] and slot["matched"] and slot == json.loads((OUTPUT / "route.json").read_bytes()),
            "wrong native measurement route")
    witness(slot)


if __name__ == "__main__":
    main()
