"""Compare the actual Federation page merge with wide and mixed integer columns."""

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
SCOPE = SPEC["pageIntScope"]
GO = ["go1.27.4", "linux", "amd64", "v1", "0"]
LEAVES = {f"BenchmarkFederationIntPage/{kind}/include-key={key}-2"
          for kind, key in product(SCOPE["kinds"], ("false", "true"))}
SELECTOR = "^BenchmarkFederationIntPage$"
NEED = DRIVER["need"]
SAVE = DRIVER["save"]
DIGEST = DRIVER["digest"]
GIT = DRIVER["git"]


def compile_pages(source, work, evidence):
    fixture = source / "pkg/lux/luvia/federation_int_page_diagnostic_test.go"
    payload = (HERE / "page_int_bench_test.go.txt").read_bytes()
    NEED(DIGEST(payload) == SCOPE["fixtureSHA256"], "integer page fixture changed")
    binaries = {}
    for arm in SPEC["arms"]:
        if arm != "A":
            DRIVER["apply"](source, arm)
        binary = work / f"{arm}.test"
        with fixture.open("xb") as stream:
            stream.write(payload)
        try:
            DRIVER["run"](source, "go", "test", "-trimpath", "-buildvcs=false", "-c",
                          "-o", str(binary), "./pkg/lux/luvia")
        finally:
            fixture.unlink()
        binaries[arm] = binary
    return binaries


def capture():
    row = DRIVER["route"]()
    scratch = ROOT / ".tmp"
    parent = scratch / "federation-after84-evidence"
    stock = json.loads((parent / "source.json").read_bytes())
    NEED(row["matched"] and stock["route"] == row and stock["binding"] == SPEC
         and stock["go"] == GO and stock["benchtime"] == "200ms"
         and (parent / "verdict.json").is_file(), "integer pages require the same completed Federation runner")
    NEED(DRIVER["output"](ROOT, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED").split() == GO,
         "wrong integer-page toolchain")
    tools = Path(os.environ["GOBIN"])
    original = scratch / "federation-after84-source"
    evidence = scratch / "federation-page-int-evidence"
    evidence.mkdir()
    SAVE(evidence / "route.json", row)
    with TemporaryDirectory(dir=scratch, prefix="federation-page-int-") as folder:
        work = Path(folder)
        source = work / "source"
        GIT(original, "worktree", "add", "--detach", str(source), SPEC["main"])
        try:
            DRIVER["baseline"](source)
            bins = compile_pages(source, work, evidence)
            SAVE(evidence / "source.json", {"binding": SPEC, "route": row, "go": GO, "affinity": stock["affinity"],
                 "leaves": sorted(LEAVES), "benchtime": "200ms", "testCPU": 2,
                 "stockBinarySHA256": stock["binaries"],
                 "tools": {name: DIGEST((tools / name).read_bytes()) for name in ("benchstat", "benchgate")},
                 "binaries": {arm: DIGEST(binary.read_bytes()) for arm, binary in bins.items()}})
            sampler = lambda arm: DRIVER["sample"](source, stock["affinity"], bins[arm], SELECTOR)
            controls, gates = DRIVER["collect_pairs"](source, evidence, tools, LEAVES, sampler)
            NEED(DRIVER["route"]() == row, "runner changed during integer page sampling")
        finally:
            GIT(original, "worktree", "remove", "--force", str(source))
    passed = not any(controls.values()) and all(gates[arm] == 0 for arm in DRIVER["REQUIRED"])
    SAVE(evidence / "verdict.json", {"sameBinaryControls": controls, "strictGates": gates, "passed": passed,
         "federationGateUnchanged": True, "scopeOnly": True,
         "rawSHA256": {path.name: DIGEST(path.read_bytes()) for path in sorted(evidence.iterdir())}})
    if not passed:
        for gate in sorted(evidence.glob("*.gate.txt")):
            print(gate.name, gate.read_text(), flush=True)
    NEED(passed, "integer page candidate comparison or same-binary control failed")


if __name__ == "__main__":
    capture()
