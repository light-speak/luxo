#!/usr/bin/env python3
"""Measure exact Save variants, then separately capture fsync and allocation evidence."""
from contextlib import ExitStack, contextmanager
import gzip
import hashlib
import json
import math
import os
from pathlib import Path
import statistics
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/atomic-save-linux-cost-evidence"
FIXTURE = "pkg/lockfile/lockfile_bench_test.go"
PUBLISHER = "internal/filepublish/filepublish.go"
PACKAGE = "github.com/light-speak/luxo/pkg/lockfile"
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"
UNITS = ("ns/op", "B/op", "allocs/op")
PAIRS = 10
ARGS = ("-test.run=^$", "-test.bench=^BenchmarkSaveLoad$", "-test.benchtime=100x",
        "-test.count=1", "-test.cpu=1", "-test.benchmem")
PROFILE_PAIRS = 4
PROFILE_ITERATIONS = 1000
PROFILE_METRICS = ("alloc_objects", "alloc_space")


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def checksum(data):
    return hashlib.sha256(data).hexdigest()


def save(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def cmd(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True).strip()


@contextmanager
def checkout(dest, revision):
    cmd("git", "worktree", "add", "--detach", dest, revision)
    try:
        yield dest
    finally:
        cmd("git", "worktree", "remove", "--force", dest)


def replace_once(source, old, new):
    require(source.count(old) == 1, f"ambiguous diagnostic overlay: {old!r}")
    return source.replace(old, new)


def fsync_overlay(publisher, fixture):
    publisher = replace_once(publisher, b'\t"syscall"\n', b'\t"sync/atomic"\n\t"syscall"\n\t"time"\n')
    publisher = replace_once(publisher, b"\t\terr = file.Sync()\n", b"""\t\tstarted := time.Now()
		err = file.Sync()
		diagnosticSyncNanoseconds.Add(time.Since(started).Nanoseconds())
		diagnosticSyncCalls.Add(1)
""")
    publisher += b"""
var diagnosticSyncCalls atomic.Int64
var diagnosticSyncNanoseconds atomic.Int64

func DiagnosticSyncMetrics() (int64, int64) {
	return diagnosticSyncCalls.Load(), diagnosticSyncNanoseconds.Load()
}
"""
    fixture = replace_once(fixture, b'\t"github.com/light-speak/luxo/pkg/ast"\n',
                           b'\t"github.com/light-speak/luxo/internal/filepublish"\n\t"github.com/light-speak/luxo/pkg/ast"\n')
    prefix, tail = fixture.split(b"func BenchmarkSaveLoad(", 1)
    tail = replace_once(tail, b"\tb.ResetTimer()\n",
                        b"\tstartCalls, startNs := filepublish.DiagnosticSyncMetrics()\n\tb.ResetTimer()\n")
    require(tail.endswith(b"\t}\n}\n"), "unexpected SaveLoad benchmark boundary")
    tail = tail[:-2] + b"""\tb.StopTimer()
	calls, ns := filepublish.DiagnosticSyncMetrics()
	b.ReportMetric(float64(calls-startCalls)/float64(b.N), "fsync/op")
	b.ReportMetric(float64(ns-startNs)/float64(b.N), "fsync-ns/op")
}
"""
    return publisher, prefix + b"func BenchmarkSaveLoad(" + tail


def compile_benchmark(source, label, build, overlays):
    files = {}
    for number, (target, data) in enumerate(overlays.items()):
        content = build / f"{label}-{number}.go"
        content.write_bytes(data)
        files[str(source / target)] = str(content)
    overlay = build / f"{label}-overlay.json"
    save(overlay, {"Replace": files})
    binary = build / label
    cmd("go", "test", "-c", "-p=1", "-trimpath", "-overlay", overlay, "-o", binary,
        "./pkg/lockfile", cwd=source)
    return binary


def mount_identity(path):
    info = json.loads(cmd("findmnt", "-J", "-T", path, "-o", "TARGET,SOURCE,FSTYPE,MAJ:MIN"))
    (mount,) = info["filesystems"]
    require(mount["fstype"] not in {"tmpfs", "ramfs", "devtmpfs"}, "require a disk-backed filesystem")
    return {**mount, "device": path.stat().st_dev}


def measure(binary, cpu, scratch, output, diagnostic=False, *, profile=None):
    env = {**os.environ, "TMPDIR": str(scratch)}
    arguments = ARGS
    iterations = 100
    if profile is not None:
        require(not diagnostic, "allocation profiling requires an unmodified measurement binary")
        iterations = PROFILE_ITERATIONS
        arguments = tuple(f"-test.benchtime={iterations}x" if flag == "-test.benchtime=100x" else flag
                          for flag in ARGS)
        arguments += ("-test.memprofilerate=1", f"-test.memprofile={profile}")
    sample = subprocess.run(["taskset", "-c", str(cpu), binary, *arguments], cwd=ROOT, env=env,
                            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    raw = sample.stdout.strip()
    output.write_text(raw + "\n")
    require(sample.returncode == 0, f"benchmark process failed: {output.name}")
    require("goos: linux" in raw.splitlines() and "goarch: amd64" in raw.splitlines() and
            f"pkg: {PACKAGE}" in raw.splitlines() and "PASS" in raw.splitlines(), "wrong benchmark identity")
    rows = [line.split() for line in raw.splitlines() if line.startswith("Benchmark")]
    require(len(rows) == 1, "missing or duplicate benchmark result")
    row = rows[0]
    allowed = set(UNITS) | ({"fsync/op", "fsync-ns/op"} if diagnostic else set())
    require(row[0] in ("BenchmarkSaveLoad", "BenchmarkSaveLoad-1") and row[1] == str(iterations),
            "wrong benchmark sample")
    require(len(row) == 2 + 2 * len(allowed) and set(row[3::2]) == allowed, "wrong metric columns")
    values = {unit: float(value) for unit, value in zip(row[3::2], row[2::2])}
    require(all(math.isfinite(value) and value >= 0 for value in values.values()) and values["ns/op"] > 0,
            "invalid measured costs")
    if diagnostic:
        require(values["fsync/op"] == 1 and 0 < values["fsync-ns/op"] <= values["ns/op"], "unexpected fsync attribution")
    return raw, values


def measure_pairs(label, first, second, cpu, scratch, filesystem):
    require(mount_identity(scratch) == filesystem, "sample filesystem changed")
    directory = OUT / label
    directory.mkdir()
    paths = [directory / "first.txt", directory / "second.txt"]
    pairs = []
    for pair in range(1, PAIRS + 1):
        order = (0, 1) if pair % 2 else (1, 0)
        evidence = {}
        for arm in order:
            raw, row = measure((first, second)[arm], cpu, scratch, directory / f"{pair:02}-{arm}.raw.txt")
            with paths[arm].open("a") as stream:
                stream.write(raw + "\n")
            evidence[arm] = row
        pairs.append({"order": order, "first": evidence[0], "second": evidence[1],
                      "delta": {unit: evidence[1][unit] - evidence[0][unit] for unit in UNITS}})
    require(mount_identity(scratch) == filesystem, "sample filesystem changed")
    save(directory / "paired.json", pairs)
    return paths, {unit: {"median": statistics.median(row["delta"][unit] for row in pairs),
                          "maxPositive": max(0, *(row["delta"][unit] for row in pairs))} for unit in UNITS}


def report_allocations(output, metric, profiles, baselines=()):
    args = ["go", "tool", "pprof", "-top", "-symbolize=none", "-nodecount=60",
            "-nodefraction=0", "-edgefraction=0", f"-sample_index={metric}"]
    args.extend(f"-base={profile}" for profile in baselines)
    args.extend(profiles)
    with output.open("w") as stream, output.with_suffix(".stderr.txt").open("w") as errors:
        subprocess.run(args, cwd=ROOT, text=True, check=True, stdout=stream, stderr=errors)


def capture_allocations(a, candidate, cpu, scratch, filesystem):
    directory = OUT / "allocation-profile"
    directory.mkdir()
    pairs = []
    arms = {"A": a, "Save": candidate}
    profiles = {arm: [] for arm in arms}
    for pair in range(1, PROFILE_PAIRS + 1):
        order = tuple(arms) if pair % 2 else tuple(reversed(arms))
        capture = {"order": order, "profiles": {}}
        for arm in order:
            require(mount_identity(scratch) == filesystem, "allocation-profile filesystem changed")
            label = f"{pair:02}-{arm}"
            path = directory / f"{label}.pb.gz"
            raw = directory / f"{label}.raw.txt"
            measure(arms[arm], cpu, scratch, raw, profile=path)
            require(bool(gzip.decompress(path.read_bytes())), f"empty allocation profile: {path.name}")
            profiles[arm].append(path)
            capture["profiles"][arm] = {"path": path.name, "sha256": checksum(path.read_bytes()),
                                        "stdout": raw.name, "stdoutSHA256": checksum(raw.read_bytes())}
        pairs.append(capture)
    require(mount_identity(scratch) == filesystem, "allocation-profile filesystem changed")

    for metric in PROFILE_METRICS:
        for arm, paths in profiles.items():
            report_allocations(directory / f"{arm}.{metric}.txt", metric, paths)
        for pair, (before, after) in enumerate(zip(profiles["A"], profiles["Save"]), 1):
            report_allocations(directory / f"{pair:02}-Save-minus-A.{metric}.txt", metric, [after], [before])
        report_allocations(directory / f"Save-minus-A.{metric}.txt", metric, profiles["Save"], profiles["A"])

    save(directory / "profile.json", {
        "rate": 1,
        "iterationsPerArm": PROFILE_ITERATIONS,
        "pairs": pairs,
        "sampleTypes": PROFILE_METRICS,
        "cumulativeProcessScopeIncludesSetup": True,
        "normalizationApplied": False,
        "appliesToStrictGate": False,
        "binarySHA256": {arm: checksum(binary.read_bytes()) for arm, binary in arms.items()},
        "sourceSHA256": checksum((OUT / "source.json").read_bytes()),
        "strictResultSHA256": checksum((OUT / "exact-save.json").read_bytes()),
        "fsyncResultSHA256": checksum((OUT / "result.json").read_bytes()),
        "reportSHA256": {path.name: checksum(path.read_bytes()) for path in sorted(directory.glob("*.txt"))
                         if not path.name.endswith(".raw.txt")},
    })


def gate(tools, label, paths):
    path = OUT / f"{label}.csv"
    with path.open("w") as output, (OUT / f"{label}.warnings.txt").open("w") as errors:
        subprocess.run([tools / "benchstat", "-alpha", "0.01", "-filter",
                        ".unit:(sec/op OR B/op OR allocs/op)", "-format", "csv",
                        f"base={paths[0]}", f"head={paths[1]}"], text=True,
                       check=True, stdout=output, stderr=errors)
    return path


def evaluate(tools, label, *paths):
    result = subprocess.run([tools / "benchgate", *paths], text=True, capture_output=True)
    (OUT / f"{label}.gate.txt").write_text(result.stdout + result.stderr)
    require(result.returncode in (0, 1), "benchgate terminated unexpectedly")
    return result.returncode


def run():
    bound = json.loads((HERE / "binding.json").read_text())
    evidence = json.loads(cmd("go", "env", "-json", *bound["go"]))
    require(evidence == bound["go"] and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS"),
            "wrong native profiling environment")
    require(cmd("git", "rev-parse", "HEAD") == os.environ["GITHUB_SHA"], "wrong diagnostic checkout")
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", bound["base"])
    require(cmd("git", "rev-parse", "FETCH_HEAD") == bound["base"], "wrong baseline SHA")
    require(cmd("git", "rev-parse", "FETCH_HEAD^{tree}") == bound["baseTree"], "wrong baseline tree")
    fixture = (HERE / "checked-save-bench.go.txt").read_bytes()
    patch = gzip.decompress((HERE / "save.patch.gz").read_bytes())
    require(checksum(patch) == bound["savePatchSHA256"] and checksum(fixture) == bound["checkedFixtureSHA256"],
            "bad diagnostic input hash")
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-work-", dir=ROOT / ".tmp") as scratch_dir, ExitStack() as resources:
        work = Path(scratch_dir)
        base = resources.enter_context(checkout(work / "base", bound["base"]))
        save_source = resources.enter_context(checkout(work / "candidate", bound["base"]))
        disk = work / "measurement-files"
        disk.mkdir()
        filesystem = mount_identity(disk)
        require(all(mount_identity(path) == filesystem for path in (base, save_source, work)),
                "benchmark arms do not share the same filesystem")
        source_patch = work / "save.patch"
        source_patch.write_bytes(patch)
        cmd("git", "apply", "--index", "--whitespace=error-all", source_patch, cwd=save_source)
        require(cmd("git", "write-tree", cwd=save_source) == bound["saveTree"], "wrong Save product tree")
        require(all(checksum((arm / FIXTURE).read_bytes()) == bound["originalFixtureSHA256"]
                    for arm in (base, save_source)), "benchmarked source fixture differs")
        publisher = (save_source / PUBLISHER).read_bytes()
        require(checksum(publisher) == bound["publisherSHA256"], "wrong candidate publisher")
        timed_publisher, timed_fixture = fsync_overlay(publisher, fixture)
        tools = work / "tools"
        tools.mkdir()
        save(OUT / "source.json", {
            **bound,
            "workflow": os.environ["GITHUB_SHA"],
            "version": (base / "VERSION").read_text().strip(),
            "filesystem": filesystem,
            "cpuAffinity": cpu,
            "uname": cmd("uname", "-a"),
            "attributionOverlaySHA256": [checksum(timed_publisher), checksum(timed_fixture)],
        })
        cmd("go", "build", "-p=1", "-o", tools / "benchgate", "./scripts/benchgate", cwd=base)
        cmd("go", "install", BENCHSTAT, cwd=base, env={**os.environ, "GOBIN": str(tools)})
        a = compile_benchmark(base, "A", tools, {FIXTURE: fixture})
        s = compile_benchmark(save_source, "Save", tools, {FIXTURE: fixture})
        instrumented = compile_benchmark(save_source, "fsync-attribution", tools,
                                         {FIXTURE: timed_fixture, PUBLISHER: timed_publisher})
        products = (a, s, instrumented)
        binaries = {binary.name: checksum(binary.read_bytes()) for binary in products}
        require(len(set(binaries.values())) == 3, "expected three different builds")
        save(OUT / "binary-sha256.json", binaries)
        controls, comparisons = {}, {}
        for label, first, second in (("AA", a, a), ("primary", a, s), ("SS", s, s), ("confirmation", a, s)):
            paths, report = measure_pairs(label, first, second, cpu, disk, filesystem)
            csv = gate(tools, label, paths)
            if first == second:
                controls[label] = {
                    "forward": evaluate(tools, label, csv),
                    "reverse": evaluate(tools, label+"-reverse", gate(tools, label+"-reverse", paths[::-1])),
                }
            else:
                comparisons[label] = {"csv": csv, "paired": report}
        code = evaluate(tools, "exact-save", comparisons["primary"]["csv"], comparisons["confirmation"]["csv"])
        require(binaries == {binary.name: checksum(binary.read_bytes()) for binary in products}, "benchmark binary changed")
        passed_controls = not any(control for pair in controls.values() for control in pair.values())
        result = {
            "exactGateExit": code,
            "controls": controls,
            "controlsPassed": passed_controls,
            "exactPairDeltas": {key: value["paired"] for key, value in comparisons.items()},
            "priorApprovalApplied": False,
        }
        save(OUT / "exact-save.json", result)
        require(mount_identity(disk) == filesystem, "attribution filesystem changed")
        attribution = [
            measure(instrumented, cpu, disk, OUT / f"fsync-{sample}.raw.txt", diagnostic=True)[1]
            for sample in range(1, 4)
        ]
        require(mount_identity(disk) == filesystem, "attribution filesystem changed")
        require(binaries[instrumented.name] == checksum(instrumented.read_bytes()), "attribution binary changed")
        result["fsyncAttribution"] = {
            "separateInstrumentedBenchmark": True,
            "doesNotAlterStrictGate": True,
            "samples": attribution,
        }
        save(OUT / "result.json", result)
        capture_allocations(a, s, cpu, disk, filesystem)
        require(binaries == {binary.name: checksum(binary.read_bytes()) for binary in products},
                "benchmark binary changed during allocation profiling")
        return 0 if code == 0 and passed_controls else 1


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
