#!/usr/bin/env python3
"""Verify native discovery and report one-iteration AP measurements as smoke evidence."""

from hashlib import sha256
import json
import math
from pathlib import Path
import re
import subprocess
import sys


PACKAGE = "pkg/lux/api"
PROFILE = "api-non-identity"
ROOTS = ("BenchmarkBinaryListPayload", "BenchmarkCacheResponseIntegrity")
KINDS = ("Int", "Duration", "Float", "DateTime", "String", "Enum", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model")
EXPECTED = {f"{ROOTS[0]}/{kind}/count={count}/version={version}-2"
            for kind in KINDS for count in (0, 1, 128) for version in (0, 1)}
EXPECTED |= {f"{ROOTS[1]}/{kind}/hit={hit}-2"
             for kind in ("bytes4KiB", "int", "void") for hit in ("false", "true")}
UNITS = ("ns/op", "B/op", "allocs/op")
PROJECTION = "c6156066176bf4434082cb50189f404d513c58f09087f943b9f2e2b8aafc4325"


def leaves(path):
    rows = {}
    for line in path.read_text().splitlines():
        if not line.startswith(tuple(root + "/" for root in ROOTS)):
            continue
        case, count, *metrics = line.split()
        assert count == "1" and case not in rows and case in EXPECTED, (path, case, count)
        measurements = dict(zip(metrics[1::2], map(float, metrics[::2])))
        assert len(metrics) % 2 == 0 and all(u in measurements for u in UNITS), (path, case)
        assert all(math.isfinite(value) and value >= 0 for value in measurements.values()), (path, case)
        rows[case] = {unit: measurements[unit] for unit in UNITS}
    assert rows.keys() == EXPECTED, (path, sorted(EXPECTED - rows.keys()))
    return rows


def verify_dispatch(path):
    native = path.read_text()
    name = "TEXT github.com/light-speak/luxo/pkg/lux/api.BenchmarkBinaryListPayload.func1(SB)"
    blocks = [part for part in re.split(r"(?m)(?=^TEXT )", native) if part.startswith(name)]
    assert len(blocks) == 1
    calls = re.findall(r"(?m)\bCALL\s+([^\s]+)\s*$", blocks[0])
    assert calls and all(call.endswith("(SB)") for call in calls)
    assert "testing.(*B).loopSlowPath(SB)" in calls
    assert {call for call in calls if "readBinaryListParam" in call} == {
        "github.com/light-speak/luxo/pkg/lux/api.readBinaryListParam(SB)",
        "github.com/light-speak/luxo/pkg/lux/api.readBinaryListParamBeforePayload(SB)",
    }
    for entry in ("binary.go:1368", "binary_payload_reference_test.go:32"):
        assert re.search(rf"(?m)^\s*{re.escape(entry)}\s.*\bCALL\s+\S+\.readBinaryStringArray\(SB\)", native), entry


def inspect(out):
    axes = {}
    for arm in ("base", "head"):
        folder = out / "inventory" / arm
        leaves(folder / "pkg-lux-api.log")
        axes[arm] = leaves(folder / f"pkg-lux-api.{PROFILE}.log")
        assert json.loads((folder / "pkg-lux-api.overlay.json").read_bytes()) == {}
        assert json.loads((folder / f"pkg-lux-api-{PROFILE}.overlay.json").read_bytes()) == {
            f"{PACKAGE}/binary_payload_bench_test.go": PROJECTION,
            **{f"{PACKAGE}/{name}": "" for name in ("identity_reader_bench_test.go", "identity_reader_fuzz_test.go",
                                                   "identity_reader_test.go", "identity_value_test.go")},
        }
        verify_dispatch(folder / "dispatch.txt")
    return axes


def check_routes(out, benchplan):
    def run(*args):
        subprocess.run([benchplan, *args], check=True)

    routed = set()
    for batch in sorted((out / "plan").glob("shard-*.tsv")):
        plan = batch.with_suffix(".json")
        run("--verify-profile-batch", "primary", plan, batch)
        expected = json.loads(plan.read_bytes())
        sides = [{row["Name"] for row in expected[arm] if row["Package"] == PACKAGE} & EXPECTED for arm in ("Base", "Head")]
        assert sides[0] == sides[1] and not routed & sides[0]
        if not sides[0]:
            continue
        filters = [(pkg, profile, pattern) for pkg, profile, pattern in
                   (line.split("\t") for line in batch.read_text().splitlines()) if pkg == PACKAGE]
        for name in sides[0]:
            assert [profile for _, profile, pattern in filters if re.fullmatch(pattern, name.split("/")[0])] == [PROFILE]
        routed.update(sides[0])
        stem = out / batch.stem
        targets, confirmation, selection = (stem.with_suffix(s) for s in (".targets", ".confirmation.tsv", ".confirmation.json"))
        targets.write_text("".join(f"{PACKAGE}\t{name}\n" for name in sorted(sides[0])))
        run("--confirmation-plan", plan, targets, confirmation, selection)
        run("--verify-profile-batch", "confirmation", selection, confirmation)
        assert confirmation.read_text().split("\t", 2)[:2] == [PACKAGE, PROFILE]
        chosen = [{"Name": name, "Package": PACKAGE} for name in sorted(sides[0])]
        assert json.loads(selection.read_bytes()) == {"Base": chosen, "Head": chosen}
    assert routed == EXPECTED


def main(out, benchplan):
    axes = inspect(out)
    check_routes(out, benchplan)
    delta = {leaf: {unit: {"base": axes["base"][leaf][unit], "head": axes["head"][leaf][unit],
                           "difference": axes["head"][leaf][unit] - axes["base"][leaf][unit]}
                    for unit in UNITS} for leaf in sorted(EXPECTED)}
    report = {"iterations": 1, "timingQualification": False, "routingConfirmed": True, "measurement": delta,
              "underlyingDirectEvidence": {"run": 46252973862, "attempt": 3,
                                           "artifacts": [15307739180, 15307722749]}}
    (out / "one-iteration-deltas.json").write_text(json.dumps(report, indent=2, allow_nan=False) + "\n")


if __name__ == "__main__":
    main(Path(sys.argv[1]), sys.argv[2])
