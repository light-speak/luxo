"""Locate the 128-row page cost with the existing paired native protocol."""

from io import BytesIO
from itertools import product
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

here = Path(__file__).resolve().parent
driver = runpy.run_path(str(here / "run.py"))
root, spec, need, save = (driver[key] for key in ("WORKSPACE", "SPEC", "need", "save"))
diagnostic = spec["pagePhaseDiagnostic"]
scratch = root / ".tmp"
evidence = scratch / "federation-page-phase-evidence"
summary = scratch / "federation-page-phase-summary.json"
fixtures = ("extract-2", "merge/include-key=false-2", "merge/include-key=true-2")
bench = "BenchmarkFederationPage128Phases"
leaves = {bench + "/" + leaf for leaf in fixtures}
tool_keys = ("benchstat", "benchgate")
compiler = ("go1.27.4", "linux", "amd64", "v1", "0")


def capture():
    row = driver["route"]()
    stock = scratch / "federation-after84-evidence"
    old = json.loads((stock / "source.json").read_bytes())
    need(row["cpu"] == diagnostic["cpu"] and old["route"] == row and old["binding"] == spec
         and tuple(old["go"]) == compiler and old["benchtime"] == "200ms", "wrong completed stock witness")
    need((stock / "verdict.json").is_file(), "stock samples must finish before the diagnostic")
    need(tuple(driver["output"](root, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED")
               .split()) == compiler, "wrong phase Go toolchain")
    tools = Path(os.environ["GOBIN"])
    original = scratch / "federation-after84-source"
    fixture = (here / diagnostic["fixture"]).read_bytes()
    need(driver["digest"](fixture) == diagnostic["fixtureSHA256"], "changed phase benchmark fixture")
    evidence.mkdir()
    save(evidence / "route.json", row)
    with TemporaryDirectory(prefix="federation-page-phase-", dir=scratch) as temporary:
        work = Path(temporary)
        source = work / "source"
        driver["git"](original, "worktree", "add", "--detach", str(source), spec["main"])
        try:
            driver["baseline"](source)
            bins = {}
            for arm in spec["arms"]:
                if arm != "A":
                    driver["apply"](source, arm)
                overlay = source / "pkg/lux/luvia/page_phase_diagnostic_test.go"
                with overlay.open("xb") as handle:
                    handle.write(fixture)
                try:
                    binary = work / (arm + ".test")
                    driver["run"](source, "go", "test", "-trimpath", "-buildvcs=false", "-c",
                                  "-o", str(binary), "./pkg/lux/luvia")
                    bins[arm] = binary
                finally:
                    overlay.unlink()
            save(evidence / "source.json", {"binding": spec, "route": row, "affinity": old["affinity"],
                 "go": compiler, "fixtureSHA256": diagnostic["fixtureSHA256"], "leaves": sorted(leaves),
                 "oldStockBinarySHA256": old["binaries"], "benchtime": "200ms", "testCPU": 2,
                 "tools": {name: driver["digest"]((tools / name).read_bytes()) for name in tool_keys},
                 "binaries": {arm: driver["digest"](path.read_bytes()) for arm, path in bins.items()}})
            sampler = lambda arm: driver["sample"](source, old["affinity"], bins[arm], "^" + bench + "$")
            controls, gates = driver["collect_pairs"](source, evidence, tools, leaves, sampler)
            need(driver["route"]() == row, "runner changed during split sampling")
        finally:
            driver["git"](original, "worktree", "remove", "--force", str(source))
    save(evidence / "verdict.json", {"controls": controls, "comparisons": gates,
         "checksums": {path.name: driver["digest"](path.read_bytes()) for path in evidence.iterdir()},
         "releaseAcceptance": False})
    need(not any(controls.values()), "split diagnostic same-side control failed")


def read_diagnostic(archive, row, stock_receipt):
    receipt = json.loads(archive.read("source.json"))
    need(receipt["binding"] == spec and receipt["route"] == row
         and json.loads(archive.read("route.json")) == row and tuple(receipt["go"]) == compiler
         and receipt["oldStockBinarySHA256"] == stock_receipt["binaries"] and receipt["benchtime"] == "200ms"
         and receipt["affinity"] == stock_receipt["affinity"]
         and receipt["testCPU"] == 2 and receipt["leaves"] == sorted(leaves)
         and receipt["fixtureSHA256"] == diagnostic["fixtureSHA256"], "wrong phase source or protocol")
    for field, keys in (("tools", tool_keys), ("binaries", spec["arms"])):
        need(set(receipt[field]) == set(keys)
             and all(re.fullmatch(r"[0-9a-f]{64}", value) for value in receipt[field].values()), "wrong binary inventory")
    need(len(set(receipt["binaries"].values())) == 3 and re.fullmatch(r"\d+,\d+", receipt["affinity"]),
         "wrong split binaries or affinity")
    verdict = json.loads(archive.read("verdict.json"))
    check = verdict["checksums"]
    need(verdict["releaseAcceptance"] is False and len(set(archive.namelist())) == len(archive.namelist())
         and set(check) == set(archive.namelist()) - {"verdict.json"}
         and all(driver["digest"](archive.read(name)) == sha for name, sha in check.items()),
         "split archive checksums do not match")
    need(archive.read("order.tsv").decode() == driver["order"](), "wrong paired split sample order")
    for group, kind, side in product((1, 2), driver["PAIRS"], ("left", "right")):
        raw = archive.read(f"g{group}-{kind}-{side}.txt").decode()
        driver["check_inventory"](raw, leaves, 10)
        need(re.findall(r"(?m)^cpu: (.+?)\s*$", raw) == [row["cpu"]] * 10, "wrong CPU in split samples")
    controls, comparisons = verdict["controls"], verdict["comparisons"]
    expected = {f"{group}-{kind}{direction}" for group, kind, direction in
                product((1, 2), driver["SAME"], ("", "-reverse"))}
    need(set(controls) == expected and set(comparisons) == set(driver["STRICT"])
         and all(type(code) is int and code in (0, 1) for code in (*controls.values(), *comparisons.values())),
         "missing split comparisons or controls")
    for name, code in {**controls, **{f"strict-{kind}": code for kind, code in comparisons.items()}}.items():
        text = archive.read(name + ".gate.txt").decode().splitlines()
        good = text[-1].startswith("performance gate passed: ")
        red = text[-1].startswith(("performance gate rejected ", "performance gate requires confirmation for "))
        need((code == 0 and good) or (code == 1 and red), "wrong split gate receipt")
    return {"controls": controls, "comparisons": comparisons,
            "phases": {name: driver["targeted_stock_merge"](archive.read, name) for name in sorted(leaves)}}


def api_zip(assets, name, event):
    result, = [item for item in assets if item["name"] == name and not item["expired"]]
    bound = result["workflow_run"]
    expected = (event["run"], event["diagnostic"], driver["REPO_ID"], driver["REPO_ID"])
    actual = tuple(bound[key] for key in ("id", "head_sha", "repository_id", "head_repository_id"))
    raw = subprocess.check_output(["gh", "api", f"repos/{driver['REPO']}/actions/artifacts/{result['id']}/zip"], cwd=root)
    need(expected == actual and len(raw) == result["size_in_bytes"]
         and result["digest"] == "sha256:" + driver["digest"](raw), "split artifact provenance differs")
    archive = ZipFile(BytesIO(raw))
    need(archive.testzip() is None, "invalid split archive CRC")
    return archive, result


def summarize():
    event = driver["event"]()
    stock = json.loads((scratch / "federation-after84-summary.json").read_bytes())
    need(stock["event"] == event and stock["binding"] == spec, "missing exact stock summary")
    need({item["route"]["slot"] for item in stock["slots"]} == set(driver["SLOTS"]), "incomplete stock route inventory")
    endpoint = f"repos/{driver['REPO']}/actions/runs/{event['run']}/artifacts?per_page=100"
    assets = json.loads(driver["output"](root, "gh", "api", endpoint))["artifacts"]
    measured, errors = [], []
    for slot in stock["slots"]:
        row = slot["route"]
        if row["cpu"] != diagnostic["cpu"]:
            continue
        try:
            suffix = f"{event['run']}-{event['attempt']}-slot-{row['slot']}"
            stock_zip, stock_meta = api_zip(assets, f"{driver['NAME']}-{suffix}", event)
            with stock_zip:
                need(stock_meta["id"] == slot["artifact"] and stock_meta["digest"] == slot["digest"],
                     "wrong authenticated stock artifact")
                stock_receipt = json.loads(stock_zip.read("source.json"))
            archive, meta = api_zip(assets, f"federation-page-phases-{suffix}", event)
            with archive:
                report = read_diagnostic(archive, row, stock_receipt)
            measured.append({"route": row, "artifact": meta["id"], "digest": meta["digest"], "report": report})
        except (BadZipFile, OSError, RuntimeError, ValueError, KeyError, IndexError, subprocess.SubprocessError) as error:
            errors.append({"route": row, "error": str(error)})
    passed = bool(measured) and not errors and all(not any(item["report"]["controls"].values()) for item in measured)
    save(summary, {"event": event, "candidateTrees": spec["arms"], "stockPassed": stock["passed"],
         "measured": measured, "errors": errors, "diagnosticControlsPassed": passed, "releaseAcceptance": False})
    need(passed, "no clean complete AMD page phase witness")


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--summary"]:
        summarize()
    else:
        need(not sys.argv[1:], "unknown page phase diagnostic command")
        capture()
