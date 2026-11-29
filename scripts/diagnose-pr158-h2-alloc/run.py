#!/usr/bin/env python3
"""Record native allocation changes for the existing HTTP/2 lifecycle fixture."""

from hashlib import sha256
from pathlib import Path
from statistics import median
import gzip
import json
import os
import subprocess

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / ".tmp/h2-allocation-evidence"
PRODUCT_A = "eac40330133a7230475fd5239adf671c3866fb10"
PRODUCT_H = "892336be56dfa17a97c1c2cfd1d2d39a8fe9ad4d"
PRODUCT_C_TREE = "4e99833a08a4cb9a8fe94a81c1be97231fbd834b"
PATCH_SHA = "945bb341526d28082e97a07a507884fb73bddb30369e905e69a22afcbbf12f58"
PACKAGE = "./pkg/lux/h2transport"
LEAF = "BenchmarkPriorKnowledgeConnectionLifecycle-2"
TEST_COUNT = 1024
PAIRS = ("AA", "HH", "CC", "AH", "HC", "AC")


def run(*args, cwd=ROOT, input=None):
    return subprocess.check_output(args, cwd=cwd, input=input, stderr=subprocess.STDOUT)


def require(ok, message):
    if not ok:
        raise ValueError(message)


def write_json(name, value):
    (OUT / name).write_text(json.dumps(value, indent=2) + "\n")


def checkout_roles():
    active = run("git", "rev-parse", "HEAD").decode().strip()
    expected = ("light-speak/luxo", "push", "refs/heads/diagnostics/pr158-h2-allocation-native", active)
    require(tuple(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "GITHUB_SHA")) == expected,
            "unexpected diagnostic event")
    require(run("git", "rev-list", "--parents", "-1", PRODUCT_H).decode().split() == [PRODUCT_H, PRODUCT_A] and
            run("git", "rev-parse", "HEAD^").decode().strip() == PRODUCT_H, "incorrect product ancestry")
    patch = gzip.decompress((Path(__file__).parent / "response-headers.patch.gz").read_bytes())
    require(sha256(patch).hexdigest() == PATCH_SHA, "incorrect response header patch")
    arms = {}
    identities = {}
    for role, revision, version in (("A", PRODUCT_A, "v0.58.0"), ("H", PRODUCT_H, "v0.63.0"), ("C", PRODUCT_H, "v0.63.0")):
        source = OUT.parent / f"h2-alloc-{role}"
        run("git", "worktree", "add", "--detach", source, revision)
        if role == "C":
            run("git", "apply", "--index", "-", cwd=source, input=patch)
        tree = run("git", "write-tree", cwd=source).decode().strip()
        want = PRODUCT_C_TREE if role == "C" else run("git", "rev-parse", f"{revision}^{{tree}}").decode().strip()
        require(tree == want, f"unexpected product tree for {role}")
        resolved = run("go", "list", "-m", "-f", "{{.Version}}", "golang.org/x/net", cwd=source).decode().strip()
        require(resolved == version, f"unexpected x/net version for {role}")
        arms[role] = source
        identities[role] = dict(revision=revision, tree=tree, netVersion=resolved)
    write_json("source.json", identities)
    return arms


def read_sample(raw):
    rows = [row.split() for row in raw.decode().splitlines() if row.startswith("Benchmark")]
    require(len(rows) == 1 and rows[0][0] == LEAF and int(rows[0][1]) == TEST_COUNT, "incorrect benchmark inventory")
    units = {rows[0][i + 1]: rows[0][i] for i in range(2, len(rows[0]), 2)}
    require(set(units) == {"ns/op", "B/op", "allocs/op"}, "invalid benchmark metrics")
    require(raw.rstrip().endswith(b"PASS"), "benchmark result absent")
    return int(units["B/op"]), int(units["allocs/op"])


def collect(arms, binaries):
    results = []
    for group in range(1, 3):
        for number in range(1, 11):
            rotation = (number + group - 2) % len(PAIRS)
            for pair in PAIRS[rotation:] + PAIRS[:rotation]:
                order = (0, 1) if (number + group) % 2 == 0 else (1, 0)
                values = [None, None]
                for side in order:
                    role = pair[side]
                    raw = run(binaries[role], "-test.run=^$", "-test.bench=^BenchmarkPriorKnowledgeConnectionLifecycle$",
                              "-test.benchmem", f"-test.benchtime={TEST_COUNT}x", "-test.cpu=2", cwd=arms[role])
                    (OUT / f"{group}-{number}-{pair}-{side}.raw").write_bytes(raw)
                    values[side] = read_sample(raw)
                results.append(dict(group=group, pair=number, arms=pair, order=order, values=values,
                                    bytesDelta=values[1][0]-values[0][0], allocsDelta=values[1][1]-values[0][1]))
    return results


def summarize(results):
    pairs = {}
    for pair in PAIRS:
        blocks = []
        for group in range(1, 3):
            rows = [r for r in results if r["group"] == group and r["arms"] == pair]
            require(len(rows) == 10, f"incomplete allocation group {pair}")
            summary = {}
            for key in ("bytesDelta", "allocsDelta"):
                values = [row[key] for row in rows]
                summary[key] = dict(minimum=min(values), median=median(values), maximum=max(values))
            blocks.append(summary)
        pairs[pair] = blocks
    stable = all(block["allocsDelta"]["minimum"] == block["allocsDelta"]["maximum"] == 0
                 for pair in ("AA", "HH", "CC") for block in pairs[pair])
    passed = all(block[key]["maximum"] <= 0 for block in pairs["AC"] for key in ("bytesDelta", "allocsDelta"))
    return dict(allocationOnly=True, sameBinaryCountControlsStable=stable, candidateBoundPassed=passed, groups=pairs)


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    env = json.loads(run("go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED"))
    require(env == dict(GOVERSION="go1.27.4", GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="1"),
            "incorrect native compiler")
    write_json("go-env.json", env)
    (OUT / "cpu.txt").write_bytes(run("lscpu"))
    arms = checkout_roles()
    binaries = {}
    for role, source in arms.items():
        binary = OUT.parent / f"h2-alloc-{role}.test"
        run("go", "test", "-p=2", "-trimpath", "-c", "-o", binary, PACKAGE, cwd=source)
        (OUT / f"{role}-buildinfo.txt").write_bytes(run("go", "version", "-m", binary))
        binaries[role] = binary
    (OUT / "race.log").write_bytes(run("go", "test", "-race", "-cover", "-count=1", PACKAGE, cwd=arms["C"]))
    (OUT / "vet.log").write_bytes(run("go", "vet", PACKAGE, cwd=arms["C"]))
    results = collect(arms, binaries)
    write_json("paired-allocations.json", results)
    report = summarize(results)
    write_json("summary.json", report)
    require(report["sameBinaryCountControlsStable"] and report["candidateBoundPassed"], "allocation-only candidate did not qualify")


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        (OUT / "error.log").write_bytes(error.output)
        raise
