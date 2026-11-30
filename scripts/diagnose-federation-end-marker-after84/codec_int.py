"""Qualify integer column skipping independently of the Federation merge gates."""

from itertools import product
import json
import os
from pathlib import Path
import runpy
from tempfile import TemporaryDirectory


HERE = Path(__file__).resolve().parent
DRIVER = runpy.run_path(str(HERE / "run.py"))
ROOT = DRIVER["WORKSPACE"]
SPEC = DRIVER["SPEC"]
SCOPE = SPEC["codecScope"]
GO = ["go1.27.4", "linux", "amd64", "v1", "0"]
PACKAGE = "pkg/lux/codec"
FIXTURE = f"{PACKAGE}/columnar_skip_bench_test.go"
FIXTURE_HELPER = f"{PACKAGE}/columnar_skip_test.go"
LEAVES = {f"BenchmarkSkipColumnInt/{kind}/{count}/baseline=false-2"
          for kind, count in product(SCOPE["kinds"], SCOPE["counts"])}
SELECTOR = "^BenchmarkSkipColumnInt$/.*/.*/^baseline=false$"
NEED = DRIVER["need"]
SAVE = DRIVER["save"]
DIGEST = DRIVER["digest"]
GIT = DRIVER["git"]


def compile_codec(source, work, evidence):
    binaries = {}
    declaration = b"\nfunc columnIntSkipFixture("
    for arm in SPEC["arms"]:
        if arm != "A":
            DRIVER["apply"](source, arm)
        content = (source / FIXTURE_HELPER).read_bytes()
        NEED(GIT(source, "rev-parse", f":{FIXTURE}") == SCOPE["benchmarkSourceBlob"]
             and content.count(declaration) == 1
             and DIGEST(declaration + content.partition(declaration)[2].split(b"\nfunc ", 1)[0])
             == SCOPE["fixtureFunctionSHA256"], "integer-column benchmark fixture changed")
        binary = work / f"{arm}.test"
        DRIVER["run"](source, "go", "test", "-trimpath", "-buildvcs=false", "-c", "-o", str(binary), f"./{PACKAGE}")
        disassembly = DRIVER["output"](source, "go", "tool", "objdump", "-s",
                                      r"\(\*ColumnarReader\)\.SkipColumnInt$", str(binary))
        NEED("SkipColumnInt" in disassembly, "missing linked column scanner")
        (evidence / f"{arm}-scanner.asm").write_text(disassembly)
        binaries[arm] = binary
    return binaries


def capture():
    row = DRIVER["route"]()
    scratch = ROOT / ".tmp"
    parent = scratch / "federation-after84-evidence"
    stock = json.loads((parent / "source.json").read_bytes())
    NEED(row["matched"] and stock["route"] == row and stock["binding"] == SPEC
         and stock["go"] == GO and stock["benchtime"] == "200ms"
         and (parent / "verdict.json").is_file(), "codec scope requires the same completed Federation runner")
    NEED(DRIVER["output"](ROOT, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED").split() == GO,
         "wrong integer-column toolchain")
    tools = Path(os.environ["GOBIN"])
    original = scratch / "federation-after84-source"
    evidence = scratch / "federation-int-columns-evidence"
    evidence.mkdir()
    SAVE(evidence / "route.json", row)
    with TemporaryDirectory(dir=scratch, prefix="federation-int-columns-") as folder:
        work = Path(folder)
        source = work / "source"
        GIT(original, "worktree", "add", "--detach", str(source), SPEC["main"])
        try:
            DRIVER["baseline"](source)
            bins = compile_codec(source, work, evidence)
            SAVE(evidence / "source.json", {"binding": SPEC, "route": row, "go": GO, "affinity": stock["affinity"],
                 "leaves": sorted(LEAVES), "benchtime": "200ms", "testCPU": 2,
                 "stockBinarySHA256": stock["binaries"],
                 "tools": {name: DIGEST((tools / name).read_bytes()) for name in ("benchstat", "benchgate")},
                 "binaries": {arm: DIGEST(binary.read_bytes()) for arm, binary in bins.items()}})
            sampler = lambda arm: DRIVER["sample"](source, stock["affinity"], bins[arm], SELECTOR)
            controls, gates = DRIVER["collect_pairs"](source, evidence, tools, LEAVES, sampler)
            NEED(DRIVER["route"]() == row, "runner changed during integer-column sampling")
        finally:
            GIT(original, "worktree", "remove", "--force", str(source))
    passed = not any(controls.values()) and all(gates[comparison] == 0 for comparison in DRIVER["REQUIRED"])
    SAVE(evidence / "verdict.json", {"sameBinaryControls": controls, "strictGates": gates, "passed": passed,
         "federationGateUnchanged": True, "scopeOnly": True,
         "rawSHA256": {path.name: DIGEST(path.read_bytes()) for path in sorted(evidence.iterdir())}})
    if not passed:
        for gate in sorted(evidence.glob("*.gate.txt")):
            print(gate.name, gate.read_text(), flush=True)
    NEED(passed, "integer-column candidate comparison or same-binary control failed")


if __name__ == "__main__":
    capture()
