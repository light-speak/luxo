#!/usr/bin/env python3
"""Replay the PR 84 BodyReadReverse signal on the original CPU."""
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory


INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
MANIFEST = INPUT / "manifest.json"
MANIFEST_SHA = "2ddb5ea1cd9ad11ce80d86c6b9cf7b5b7289faf93fe78c37b1617947dc528db7"
SHARED = ROOT / ".tmp/pr84-body-reverse-driver/scripts/diagnose-pr83-bc18-native-layout"
HARNESS = ROOT / ".tmp/pr84-body-reverse-harness/scripts/diagnose-pr83-amd"
SHARED_FILES = {
    "run.py": "cd64c21d7861497c3dacaf87e581ee4ef1e8bb796198cf6417d5af5f1377dd00",
    "layout.py": "e4e0f9b7ddf1c8dcfc06e6a7e52bb2daf35c5170534ba6ce8f4749472d502533",
}
CONFIG = json.loads(MANIFEST.read_bytes())
PACKAGE = CONFIG["package"]
MODES = ("stock", "isolated")
REF = "refs/heads/diagnostics/pr84-body-read-reverse"
OUT = ROOT / ".tmp/pr84-body-reverse-evidence"
SIGNAL = [["github.com/light-speak/luxo/pkg/lux/api/BodyReadReverse/0/direct-2", "sec/op"]]
SLOTS = set(range(1, 7))


def need(condition, problem):
    if not condition:
        raise RuntimeError(problem)


def save(path, value):
    with path.open("x") as stream:
        json.dump(value, stream, indent=2, sort_keys=True)
        stream.write("\n")


def load_driver():
    for name, digest in SHARED_FILES.items():
        need(sha256((SHARED / name).read_bytes()).hexdigest() == digest, f"changed shared witness: {name}")
    spec = importlib.util.spec_from_file_location("layout_witness", SHARED / "run.py")
    driver = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(driver)
    driver.CONFIG, driver.OUT = CONFIG, OUT
    driver.CHECKOUT = ROOT / ".tmp/pr84-body-reverse-inputs"
    driver.HARNESS = HARNESS
    return driver


def load_layout():
    layout = runpy.run_path(str(SHARED / "layout.py"))
    normalize = layout["relative_instruction"]

    def normalize_body_read(encoding, mnemonic):
        # The linked io.EOF comparison carries a RIP-relative displacement.
        raw = bytes.fromhex(encoding)
        if len(raw) == 7 and raw[:3] == bytes.fromhex("48391d") and mnemonic == "CMPQ io.EOF(SB), BX":
            return [raw[:3].hex(), mnemonic]
        return normalize(encoding, mnemonic)

    layout["linked_code"].__globals__["relative_instruction"] = normalize_body_read
    return layout


def route():
    def git(*args):
        return subprocess.check_output(["git", "--no-replace-objects", "-C", ROOT, *args]).decode().strip()

    active = git("rev-parse", "HEAD")
    slot = int(os.environ["SLOT"])
    need(slot in SLOTS and os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and
         os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_EVENT_NAME") == "push" and
         os.environ.get("GITHUB_REF") == REF and os.environ.get("GITHUB_SHA") == active, "unexpected diagnostic event")
    parent = CONFIG["H"]["commit"]
    initial = "e5ae31a75daca19cc226d7ccb0b002dc37397798"
    expected = ["A\t.github/workflows/diagnose-pr84-body-read-reverse.yml",
                "A\tscripts/diagnose-pr84-body-read-reverse/manifest.json",
                "A\tscripts/diagnose-pr84-body-read-reverse/run.py"]
    need(git("show", "-s", "--format=%P", "HEAD") == initial and
         git("show", "-s", "--format=%P", initial) == parent and
         git("diff", "--name-status", parent, "HEAD").splitlines() == expected, "unexpected diagnostic parents or paths")
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    need(len(models) == 1, "unknown or mixed CPU model")
    cpu = models.pop()
    matched = cpu in CONFIG["routes"]
    if matched:
        need(subprocess.check_output(["uname", "-sm"]).strip() == b"Linux x86_64" and
             'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
             subprocess.check_output(["getconf", "_NPROCESSORS_ONLN"]).strip() == b"4", "wrong hosted environment")
    result = {"diagnostic": active, "slot": slot, "cpu": cpu, "matched": matched}
    OUT.mkdir(parents=True, exist_ok=True)
    receipt = OUT / "route.json"
    if receipt.exists():
        need(json.loads(receipt.read_bytes()) == result, "CPU or checkout changed after routing")
    else:
        save(receipt, result)
    return result


def make_binary(runtime, layout, go, tools, work, mode, role, source):
    case = CONFIG["modes"][mode]
    evidence = OUT / mode / role
    evidence.mkdir(parents=True)
    directory = work / f"{mode}-{role}"
    directory.mkdir()
    wrapper = work / "wrapper/go"
    env = dict(os.environ, PATH=str(wrapper.parent) + os.pathsep + os.environ["PATH"],
               LUXO_WITNESS_REAL_GO=go, LUXO_WITNESS_PROFILE_LOG=str(evidence),
               GOWORK=str(source / "go.work"), GOFLAGS="-x")
    command = "compile-performance-baseline" if role == "A" else "compile-performance"
    trace = directory / "go-build.trace"
    with trace.open("xb") as log:
        proc = subprocess.run([tools / "benchrun", command, source, directory, PACKAGE, case["profile"]],
                              cwd=ROOT, env=env, stderr=log)
    if proc.returncode:
        raise RuntimeError(f"benchmark compilation failed: {trace.read_text(errors='replace')[-4000:]}")
    linker = Path(subprocess.check_output([go, "env", "GOTOOLDIR"]).decode().strip()) / "link"
    save(evidence / "link-command.json", layout["link_invocation"](trace, linker, "api.test", False))
    stem = "pkg-lux-api-" + case["profile"]
    binary = directory / (stem + ".test")
    if mode == "stock":
        removed = ("identity_reader_bench_test.go", "identity_reader_fuzz_test.go",
                   "identity_reader_test.go", "identity_value_test.go")
        overlay = {f"{PACKAGE}/{name}": "" for name in removed}
    else:
        overlay = {f"{PACKAGE}/{file.name}": "" for file in (source / PACKAGE).glob("*_test.go")
                   if file.name != "request_body_test.go"}
        roots = subprocess.check_output([binary, "-test.list=^Benchmark"], cwd=source / PACKAGE).decode().splitlines()
        need(roots == ["BenchmarkBodyRead", "BenchmarkBodyReadReverse"], "isolated benchmark roots changed")
    runtime.assert_overlay(evidence, stem, overlay)
    body_selector = "^BenchmarkBodyRead$|^BenchmarkBodyReadReverse$"
    if mode == "stock":
        body_selector += "|^BenchmarkStreamSourceReleaseRecovery$/^64$/^Before$"
    raw = runtime.sample(binary, source, PACKAGE, body_selector, "1x")
    runtime.inventory(raw, case["inventory"], runtime.CONFIG["cpu"], PACKAGE, one_iteration=True)
    (evidence / "inventory.raw").write_bytes(raw)
    runtime.inspect_binary(go, binary, evidence, CONFIG["hot"], work)
    return binary


def measure(runtime, arms, binaries):
    with (OUT / "order.tsv").open("x", buffering=1) as order:
        order.write("block\tpair\tcomparison\tmode\tside\tarm\n")
        for block, pair, comparison, matching in runtime.schedule():
            for mode in MODES if (block + pair) % 2 == 0 else MODES[::-1]:
                case = CONFIG["modes"][mode]
                for side in matching:
                    label, role = ("left", "right")[side], comparison[side]
                    order.write(f"{block}\t{pair}\t{comparison}\t{mode}\t{label}\t{role}\n")
                    raw = runtime.sample(binaries[mode][role], arms[role], PACKAGE, case["selector"], "200ms")
                    runtime.inventory(raw, case["timed"], runtime.CONFIG["cpu"], PACKAGE)
                    with (OUT / mode / f"{comparison}-{block}.{label}.raw").open("ab") as samples:
                        samples.write(raw)


def outcome(driver, runtime, tools, head):
    reports = {}
    for mode in MODES:
        names = CONFIG["modes"][mode]["timed"]
        rows = [{"Package": PACKAGE, "Name": name} for name in names]
        expected = OUT / mode / "expected.json"
        save(expected, {"Base": rows, "Head": rows})
        gates = runtime.gate(tools, expected, head, OUT / mode, PACKAGE, names)
        need(gates.keys() == driver.PAIRS | {"AH-1.forward"}, "wrong gate inventory")
        transcript = (OUT / mode / "AH-1.forward.gate.txt").read_text()
        confirmed = [list(match) for match in re.findall(r"^confirmed performance regression: (\S+) (\S+) ", transcript, re.M)]
        need(bool(confirmed) == bool(gates["AH-1.forward"]), "invalid gate receipt")
        reports[mode] = {"controlsGreen": all(gates[key] == 0 for key in driver.PAIRS),
                         "confirmed": confirmed, "gates": gates}
    return reports


def combine_layout(layout):
    result = {}
    for mode in MODES:
        read = {role: layout["linked_code"](OUT / mode / role, CONFIG) for role in ("A", "H")}
        a, h = (read[role] for role in ("A", "H"))
        need(a[1] == h[1], "different required benchmark symbols")
        result[mode] = {"symbols": {role: read[role][0] for role in ("A", "H")},
                        "required": sorted(a[1]),
                        "hotCodeStable": all(a[0][name]["normalizedSHA256"] == h[0][name]["normalizedSHA256"]
                                             for name in a[1])}
    save(OUT / "linked-code.json", result)
    return all(value["hotCodeStable"] for value in result.values())


def summarize(folder, diagnostic):
    receipts = [json.loads(path.read_bytes()) for path in folder.glob("*/status.json")]
    need(len(receipts) == len(SLOTS) and {row["slot"] for row in receipts} == SLOTS, "incomplete slot receipts")
    matched = []
    for row in receipts:
        need(row["diagnostic"] == diagnostic and row["matched"] == (row["cpu"] in CONFIG["routes"]),
             "not the requested run or CPU")
        if row["matched"]:
            need(row["processes"] == 240 and row["hotCodeStable"] and row["reports"].keys() == set(MODES),
                 "incomplete native timing or unstable hot code")
            stock, isolated = (row["reports"][mode] for mode in MODES)
            need(stock["controlsGreen"] and isolated["controlsGreen"] and stock["confirmed"] in ([], SIGNAL) and
                 not isolated["confirmed"], "invalid controls, unexpected stock result, or isolated regression")
            matched.append(row)
    need(any(row["reports"]["stock"]["confirmed"] == SIGNAL for row in matched),
         "original stock regression was not reproduced on EPYC 7763")
    print(json.dumps(matched, sort_keys=True))


def main():
    need(sha256(MANIFEST.read_bytes()).hexdigest() == MANIFEST_SHA, "changed native manifest")
    args = sys.argv[1:]
    if len(args) == 3 and args[0] == "--summarize":
        summarize(Path(args[1]), args[2])
        return
    host = route()
    if args == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
            output.write(f"matched={str(host['matched']).lower()}\n")
        if not host["matched"]:
            save(OUT / "status.json", host)
        return
    need(not args and host["matched"], "wrong CPU to execute measurements")
    driver = load_driver()
    need(driver.git(HARNESS, "rev-parse", "HEAD") == driver.HARNESS_REVISION, "changed base sampler commit")
    runtime, layout = driver.native_harness(HARNESS, host["cpu"]), load_layout()
    go = shutil.which("go")
    need(go, "Go executable not found")
    with TemporaryDirectory(prefix="pr84-body-reverse.", dir=OUT.parent) as workspace:
        work = Path(workspace)
        arms = driver.arm_sources(go, work)
        try:
            tools = runtime.build_tools(go, arms["H"], work)
            driver.plan_route(tools, OUT, {"package": PACKAGE, **CONFIG["modes"]["stock"]})
            binaries = {mode: {role: make_binary(runtime, layout, go, tools, work, mode, role, source)
                               for role, source in arms.items()} for mode in MODES}
            stable = combine_layout(layout)
            measure(runtime, arms, binaries)
            reports = outcome(driver, runtime, tools, arms["H"])
        finally:
            for name in ("go.work", "go.work.sum"):
                (arms["A"] / name).unlink(missing_ok=True)
            (arms["A"] / ".tmp").rmdir()
    save(OUT / "status.json", {**host, "hotCodeStable": stable, "reports": reports, "processes": 240})


if __name__ == "__main__":
    main()
