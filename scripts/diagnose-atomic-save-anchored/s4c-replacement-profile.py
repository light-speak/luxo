#!/usr/bin/env python3
"""Attribute allocations in the strict SaveLoad fixture without changing its gate."""

from collections import defaultdict
from contextlib import ExitStack
from gzip import decompress
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/atomic-save-s4c-load-profile"
BRANCH = "refs/heads/diagnostics/atomic-save-s4c-load-profile"
CARRIER = "a8fba72bc5fd5247b8dd4880e9396e66234e0c57"
WORKFLOW = ".github/workflows/diagnose-atomic-save-s4c-load-profile.yml"
RECEIPT = "s4c-replacement-receipt.json"
RECEIPT_SHA = "2cfaa63062b2749a317548e0789da5c851ec9fc6a01cfc2fc85a230bf6575713"
PACKAGE = "github.com/light-speak/luxo/pkg/lockfile"
ENTRY = PACKAGE + ".BenchmarkSaveLoad"
FIXTURE = PACKAGE + "/lockfile_bench_test.go"
ORDERS = (("A", "C"), ("C", "A"))
SAMPLES = re.compile(r"\s*(\d+)\s+(\d+)\s+\d+\s+\d+:\s*([0-9 ]+)\s*")
LOCATION = re.compile(r"^\s*(\d+):\s+0x[0-9a-f]+(?:\s+M=\d+)?\s*")
FRAME = re.compile(r"^\s*(.+?)\s+(\S+):(\d+):\d+\s+s=\d+\s*$")
SPAWN = ("runtime.newproc", "runtime.malg", "runtime.allocm", "runtime.newm", "runtime.gcBgMarkStartWorkers")
FS = ("os.Open", "os.Read", "os.Write", "os.Remove", "os.Rename", "os.Mkdir", "os.Lstat", "os.Stat",
      "os.open", "os.read", "os.write", "os.(*File)", "os.(*Root)", "os.newFile", "os.splitPath",
      "os.root", "internal/filepathlite.", "path/filepath.", "internal/poll.", "syscall.",
      "golang.org/x/sys/unix.")


def ensure(condition, reason):
    if not condition:
        raise ValueError(reason)


def git(*args):
    return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT)


def checksum(data):
    return sha256(data).hexdigest()


def authenticate():
    expected = ("github-hosted", "push", "light-speak/luxo", BRANCH)
    keys = ("RUNNER_ENVIRONMENT", "GITHUB_EVENT_NAME", "GITHUB_REPOSITORY", "GITHUB_REF")
    ensure(tuple(os.environ.get(key) for key in keys) == expected, "wrong hosted workflow")
    ensure(git("rev-parse", "HEAD", "HEAD^").decode().splitlines() == [os.environ["GITHUB_SHA"], CARRIER],
           "wrong profile workflow parent")
    added = {WORKFLOW, *((HERE / name).relative_to(ROOT).as_posix()
                        for name in (RECEIPT, "s4c-replacement-profile.py"))}
    ensure(set(git("diff", "--no-renames", "--name-status", CARRIER, "HEAD").decode().splitlines())
           == {"A\t" + name for name in added}, "published protocol, source or fixture changed")
    git("diff", "--exit-code", "HEAD", "--")
    raw = (HERE / RECEIPT).read_bytes()
    ensure(checksum(raw) == RECEIPT_SHA, "wrong archived strict and fsync receipt")
    receipt = json.loads(raw)
    ensure(receipt["workflow"] == CARRIER and receipt["strict"]["controlsPassed"]
           and receipt["strict"]["gateExit"] == 1 and not receipt["strict"]["baselineAllowanceApplied"]
           and receipt["independentCandidateFsync"]["outsideStrictGate"], "wrong strict block or fsync scope")
    staging = runpy.run_path(str(HERE / "s4c-qualify.py"))
    manifest = (HERE / staging["BINDING"]).read_bytes()
    ensure(checksum(manifest) == staging["BINDING_SHA"], "wrong product source binding")
    return receipt, staging, json.loads(manifest)


def fixture_sites(fixture):
    starts = {
        "setupSave": b"\tif err := lf.Save(path); err != nil {",
        "timedLoad": b"\t\tloaded, err := Load(path)",
        "timedSave": b"\t\tif err := loaded.Save(path); err != nil {",
    }
    rows = fixture.splitlines()
    reset, = (i for i, row in enumerate(rows, 1) if row == b"\tfor range b.N {" and
              i > rows.index(b"func BenchmarkSaveLoad(b *testing.B) {") + 1)
    sites = {}
    for phase, marker in starts.items():
        sites[phase], = (i for i, row in enumerate(rows, 1) if row == marker)
    ensure(sites["setupSave"] < reset < sites["timedLoad"] < sites["timedSave"], "fixture call-site order changed")
    return reset, sites


def parse_locations(section):
    locations = {}
    for line in section.splitlines():
        match = LOCATION.match(line)
        if match:
            number = int(match[1])
            ensure(number not in locations, "duplicate heap profile location")
            locations[number] = []
            line = line[match.end():]
        frame = FRAME.fullmatch(line)
        if frame:
            locations[number].append((frame[1], frame[2], int(frame[3])))
    ensure(locations, "profile has no stack locations")
    return locations


def classify(frames, reset, sites):
    entry = [(i, line) for i, (function, path, line) in enumerate(frames) if function == ENTRY and path == FIXTURE]
    exact = {line: phase for phase, line in sites.items()}
    ensure(len(entry) <= 1, "ambiguous SaveLoad stack")
    if entry:
        at, line = entry[0]
        phase = exact.get(line, "setupOther" if line < reset else "timedOther")
        functions = [frame[0] for frame in frames[:at]]
    else:
        phase = "outsideFixture"
        functions = [frame[0] for frame in frames]
    for component, prefixes in (
        ("profileWriter", ("runtime/pprof.",)),
        ("goroutineOrThread", SPAWN),
        ("osAndFilesystemStack", FS),
        ("codec", ("encoding/json",)),
        ("publisher", ("github.com/light-speak/luxo/internal/filepublish.",)),
        ("testFramework", ("testing.", "testing/")),
        ("otherGoRuntime", ("runtime.",)),
    ):
        if any(name.startswith(prefixes) for name in functions):
            return phase, component
    return phase, "other"


def parse_profile(raw, reset, sites):
    samples, body = raw.split("\nLocations\n", 1)
    locations, _ = body.split("\nMappings\n", 1)
    lines = samples.splitlines()
    ensure("Period: 1" in lines and
           "alloc_objects/count alloc_space/bytes[dflt] inuse_objects/count inuse_space/bytes" in lines,
           "wrong profile rate or allocation sample types")
    frames_by_id = parse_locations(locations)
    totals = defaultdict(lambda: [0, 0])
    stacks = defaultdict(lambda: [0, 0])
    for line in lines[lines.index("Samples:") + 2:]:
        if not line.strip() or re.fullmatch(r"\s+[\w.]+:\[.*\]", line):
            continue
        sample = SAMPLES.fullmatch(line)
        ensure(sample is not None, "unrecognized profile sample row")
        count, size = map(int, sample.groups()[:2])
        if not count and not size:
            continue
        ensure(count > 0 and size > 0, "wrong allocation sample")
        frames = [frame for node in sample[3].split() for frame in frames_by_id[int(node)]]
        phase, component = classify(frames, reset, sites)
        bucket = f"{phase}/{component}"
        key = f"{bucket}: " + " <- ".join(frame[0] for frame in frames)
        for group in (totals[bucket], stacks[key]):
            group[0] += count
            group[1] += size
    for phase in ("setupSave", "timedLoad", "timedSave"):
        ensure(any(bucket.startswith(phase + "/") for bucket in totals), "missing stack at " + phase)
    return {name: dict(sorted(values.items())) for name, values in (("totals", totals), ("stacks", stacks))}


def capture(role, pair, program, cpu, disk, engine, sites):
    prefix = OUT / f"{pair:02}-{role}"
    stdout, profile, raw = (prefix.with_suffix(suffix) for suffix in (".raw.txt", ".pb.gz", ".pprof.txt"))
    measured, values = engine["measure"](program, cpu, disk, stdout, profile=profile)
    cpu_model, = (line.split(":", 1)[1].strip() for line in measured.splitlines() if line.startswith("cpu:"))
    ensure(bool(decompress(profile.read_bytes())), "empty runtime heap profile")
    rendered = engine["cmd"]("go", "tool", "pprof", "-raw", "-symbolize=none", profile)
    raw.write_text(rendered + "\n")
    buckets = parse_profile(rendered, *sites)
    return {"cpuModel": cpu_model, "instrumentedBenchOutput": values, "classifications": buckets,
            "filesSHA256": {file.name: checksum(file.read_bytes()) for file in (stdout, profile, raw)}}


def measure(arms, tools, disk, engine, binding, receipt, fixture):
    mount = engine["mount_identity"]
    disk_id = mount(disk)
    ensure(disk_id["fstype"] == "ext4" and all(mount(path) == disk_id for path in (*arms.values(), tools, OUT)),
           "expected shared native ext4 source, executable and data filesystem")
    cpu = min(os.sched_getaffinity(0))
    sites = fixture_sites(fixture)
    programs = {role: engine["compile_benchmark"](arm, role, tools, {engine["FIXTURE"]: fixture})
                for role, arm in arms.items()}
    fingerprints = {role: checksum(path.read_bytes()) for role, path in programs.items()}
    ensure(len(set(fingerprints.values())) == 2, "expected distinct arm executables")
    engine["save"](OUT / "source.json", {"workflow": os.environ["GITHUB_SHA"], "carrier": CARRIER, "binding": binding["source"],
                   "strictReceiptSHA256": RECEIPT_SHA, "actualGo": binding["go"], "cpuAffinity": cpu, "filesystem": disk_id,
                   "fixtureSHA256": checksum(fixture), "benchmarkStartLine": sites[0], "fixtureCallLines": sites[1],
                   "arguments": engine["ARGS"], "binarySHA256": fingerprints,
                   "binaryBuildIDs": {role: engine["cmd"]("go", "tool", "buildid", path) for role, path in programs.items()}})
    pairs = []
    for i, order in enumerate(ORDERS, 1):
        samples = {}
        for role in order:
            ensure(mount(disk) == disk_id, "profile mount changed")
            samples[role] = capture(role, i, programs[role], cpu, disk, engine, sites)
        base, head = [samples[role]["classifications"]["totals"] for role in ("A", "C")]
        deltas = {key: [c - a for a, c in zip(base.get(key, (0, 0)), head.get(key, (0, 0)))]
                  for key in sorted(base.keys() | head.keys())}
        pairs.append({"order": order, "captures": samples, "candidateMinusMain": deltas})
    cpus = {sample["cpuModel"] for pair in pairs for sample in pair["captures"].values()}
    ensure(len(cpus) == 1 and mount(disk) == disk_id, "profile CPU or mount changed")
    ensure(fingerprints == {key: checksum(path.read_bytes()) for key, path in programs.items()}, "profile executable changed")
    engine["save"](OUT / "profile.json", {"allocationUnits": ("objects", "bytes"), "rate": 1,
                   "nominalIterationsPerCapture": engine["PROFILE_ITERATIONS"], "pairs": pairs,
                   "includesRuntimeStartupAndUnattributableGoroutines": True, "normalizedToOp": False,
                   "sameCPUModelAsStrictArtifact": cpus == {receipt["cpuModel"]}, "strictGateChanged": False})


def run():
    receipt, staging, binding = authenticate()
    anchored = runpy.run_path(str(HERE / "run.py"))
    engine = anchored["ENGINE"]
    cmd = engine["cmd"]
    original = json.loads((HERE / "binding.json").read_bytes())
    go = json.loads(cmd("go", "env", "-json", *binding["go"]))
    ensure(go == binding["go"] == receipt["go"] and not os.getenv("GOFLAGS") and
           tuple(os.environ.get(key) for key in ("GOMAXPROCS", "GOTOOLCHAIN", "GOWORK")) == ("1", "local", "off"),
           "wrong native Go environment")
    base = binding["source"]["main"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", base)
    ensure(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() ==
           [base, binding["source"]["mainTree"]], "source main identity changed")
    (OUT / "strict-and-fsync.json").write_bytes((HERE / RECEIPT).read_bytes())
    with TemporaryDirectory(prefix="atomic-save-replacement-profile-", dir=OUT.parent) as scratch, ExitStack() as clean:
        work = Path(scratch)
        arms = staging["materialize"](anchored, binding, original, "main", work, clean)
        ensure({role: cmd("git", "write-tree", cwd=arm) for role, arm in arms.items()} == receipt["sourceTrees"],
               "profile arms differ from archived strict receipt")
        paths = tools, disk = work / "tools", work / "workload"
        for directory in paths:
            directory.mkdir()
        fixture = anchored["input_bytes"](original, anchored["SHARED"] / "checked-save-bench.go.txt")
        measure(arms, tools, disk, engine, binding, receipt, fixture)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        run()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise
