#!/usr/bin/env python3
"""Verify the exact native inventory, test-only overlay, and actual planner routing."""

from collections import Counter
import json
from pathlib import Path
import subprocess
import sys


out = Path(sys.argv[1])
benchplan = sys.argv[2]
package = "pkg/semantic"
profile = "semantic-identity-field-lookup"
root = "BenchmarkIdentityInheritedFieldLookup"
leaves = [f"{root}/{site}/{variant}-2" for site in ("Inherited", "Local") for variant in ("Current", "Previous")]
want = Counter(leaves)
projection = "3296dba49d96e77441508efa15c0bf81a40ccfbb00ab956626ff1187f1e2b032"


def inventory(path):
    return Counter(line.split()[0] for line in path.read_text().splitlines() if line.startswith("Benchmark"))


def run(*args):
    subprocess.run([benchplan, *args], check=True)


def omit_leaf(path):
    return "".join(line for line in path.read_text().splitlines(keepends=True)
                   if line.split()[:1] != [leaves[0]])


for arm in ("base", "head"):
    folder = out / "inventory" / arm
    broad = folder / "pkg-semantic.log"
    isolated = folder / f"pkg-semantic.{profile}.log"
    all_leaves = inventory(broad)
    assert Counter({name: n for name, n in all_leaves.items() if name.startswith(root + "/")}) == want
    assert any(name.startswith("BenchmarkAnalyzeLoopScopes/") for name in all_leaves)
    assert inventory(isolated) == want
    assert json.loads((folder / "pkg-semantic.overlay.json").read_bytes()) == {}
    overlay = json.loads((folder / f"pkg-semantic-{profile}.overlay.json").read_bytes())
    assert all(path.startswith("pkg/semantic/") and path.endswith("_test.go") for path in overlay)
    assert {path: digest for path, digest in overlay.items() if digest} == {
        "pkg/semantic/analyzer_bench_test.go": projection,
    }
    # Reject a missing leaf even if both real inventories are reduced identically.
    missing = [folder / "missing-broad.log", folder / "missing-isolated.log"]
    for src, dst in zip((broad, isolated), missing):
        dst.write_text(omit_leaf(src))
    negative = subprocess.run([benchplan, "--verify-profile-inventory", package, profile, *missing],
                              text=True, capture_output=True)
    (folder / "missing-leaf.stderr").write_text(negative.stderr)
    assert negative.returncode == 1 and "four" in negative.stderr and "leaves" in negative.stderr

plan = out / "plan"
expected_route = f"{package}\t{profile}\t^({root})$"
shards = []
for batch in sorted(plan.glob("shard-*.tsv")):
    expected = batch.with_suffix(".json")
    run("--verify-profile-batch", "primary", expected, batch)
    rows = [line for line in batch.read_text().splitlines() if root in line or f"\t{profile}\t" in line]
    if rows:
        assert rows == [expected_route]
        shards.append(expected)
assert len(shards) == 1
primary = json.loads(shards[0].read_bytes())
for arm in ("Base", "Head"):
    assert Counter(row["Name"] for row in primary[arm]
                   if row["Package"] == package and row["Name"].startswith(root + "/")) == want

targets = out / "targets.tsv"
targets.write_text("".join(f"{package}\t{name}\n" for name in leaves))
batch = out / "confirmation.tsv"
expect = out / "confirmation.json"
run("--confirmation-plan", shards[0], targets, batch, expect)
run("--verify-profile-batch", "confirmation", expect, batch)
filters = "|".join("/".join(f"^{part}$" for part in name.removesuffix("-2").split("/")) for name in leaves)
assert batch.read_text() == f"{package}\t{profile}\t{filters}\n"
expected_leaves = [{"Package": package, "Name": name} for name in leaves]
assert json.loads(expect.read_bytes()) == {"Base": expected_leaves, "Head": expected_leaves}
print("Verified four original leaves in both native inventories and formal primary and confirmation plans")
