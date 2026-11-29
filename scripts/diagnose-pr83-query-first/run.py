#!/usr/bin/env python3
"""Replay the original PR 83 QueryFirstContract leaves against two frozen revisions."""

from hashlib import sha256
import io
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
import tarfile
from typing import NamedTuple
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/pr83-query-first-native"
NAME = "pr83-query-first"
REPO = "light-speak/luxo"
REF = "refs/heads/diagnostics/pr83-query-first"
SLOTS = range(1, 9)
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
HEAD = "4ef1b1a267ab24b35c1e97cdf752756c3ca14196"
SOURCE = {
    "A": {"sha": BASE, "tree": "a19a07dec0b57e1477a34b49971bda58ec4218e7"},
    "H": {"sha": HEAD, "tree": "81f806f21c98c989475de115056dac2042ef751e"},
}
HARNESS = "5376367706e217b18a676dfe932004a0f5419a04"
HARNESS_DIGESTS = {
    "run.py": "c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea",
    "manifest.json": "0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0",
    "go-capture.py": "b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9",
}
FILES = {
    ".github/workflows/diagnose-pr83-query-first.yml",
    "scripts/diagnose-pr83-query-first/run.py",
}
PROFILE_SHA = "91f603ea09eda28dfd60a961f19f1e3376b283789d20d78f4e43b59915d6f7d9"


class Scope(NamedTuple):
    cpu: str
    job: int
    package: str
    profile: str
    selectors: tuple[str, ...]
    symbol: str
    hot: str

    @property
    def stem(self):
        suffix = "" if self.profile == "default" else "-" + self.profile
        return self.package.replace("/", "-") + suffix

    @property
    def leaves(self):
        return [name + "-2" for name in self.selectors]

    @property
    def selector(self):
        return "|".join("/".join(f"^{part}$" for part in name.split("/")) for name in self.selectors)


SCOPES = {
    "07": Scope("AMD EPYC 9V45 96-Core Processor", 141507570205, "pkg/lux/pg", "default",
                ("BenchmarkQueryFirstContract/optional", "BenchmarkQueryFirstContract/required"),
                "BenchmarkQueryFirstContract", r"BenchmarkQueryFirstContract|pg\.\(\*Query\[.*\]\)\.First"),
}
CPUS = {case.cpu for case in SCOPES.values()}
OVERLAY_DIGESTS = {
    "07": "ca3d163bab055381827226140568f3bef7eaac187cebd76878e0b63e9e442356",
}
GO_FIELDS = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN")
NATIVE_GO = ("go1.27.1", "linux", "amd64", "linux", "amd64", "v1", "1", "", "local")
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call("git", "--no-replace-objects", *args, cwd=cwd)


def text(data):
    return data.decode().strip()


def write(path, data):
    with path.open("x") as stream:
        json.dump(data, stream, indent=2, sort_keys=True)
        stream.write("\n")


def sha(data):
    return sha256(data).hexdigest()


def binding():
    need(text(git("merge-base", BASE, HEAD)) == BASE, "formal product revisions are unrelated")
    for row in SOURCE.values():
        need(text(git("rev-parse", row["sha"] + "^{tree}")) == row["tree"], "wrong formal product tree")
    return {"source": SOURCE, "formalRun": 46313958809, "formalAttempt": 1, "harness": HARNESS,
            "scopes": {key: {**case._asdict(), "selectors": list(case.selectors)} for key, case in SCOPES.items()}}


def activation():
    active = text(git("rev-parse", "HEAD"))
    need((os.environ["GITHUB_SHA"], os.environ["GITHUB_REPOSITORY"], os.environ["GITHUB_EVENT_NAME"], os.environ["GITHUB_REF"])
         == (active, REPO, "push", REF), "unexpected diagnostic event")
    need(text(git("merge-base", HEAD, active)) == HEAD, "unexpected diagnostic ancestry")
    need(set(text(git("diff", "--no-renames", "--name-status", HEAD, active)).splitlines())
         == {"A\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


def boot():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def route():
    active, run, attempt = activation()
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    slot = int(os.environ["SLOT"])
    need(len(models) == 1 and slot in SLOTS and os.environ["RUNNER_ENVIRONMENT"] == "github-hosted", "wrong hosted runner")
    cpu = models.pop()
    if cpu in CPUS:
        need(text(call("uname", "-sm")) == "Linux x86_64" and
             'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
             text(call("getconf", "_NPROCESSORS_ONLN")) == "4", "wrong original runner platform")
    return {"slot": slot, "head": active, "run": run, "attempt": attempt, "cpu": cpu, "matched": cpu in CPUS, "boot": boot()}


def harness():
    checkout = Path(os.environ.get("PR83_NATIVE_HARNESS", ROOT / ".tmp/pr83-native-harness")).resolve()
    need(text(git("rev-parse", "HEAD", cwd=checkout)) == HARNESS, "wrong paired harness commit")
    path = checkout / "scripts/diagnose-pr83-amd"
    need(all(sha((path / name).read_bytes()) == value for name, value in HARNESS_DIGESTS.items()), "paired harness source differs")
    runtime = runpy.run_path(str(path / "run.py"))["measure"].__globals__
    runtime["CONFIG"] = {**runtime["CONFIG"], "A": {"commit": BASE}}
    return runtime, path


def archive_source(role, target):
    target.mkdir()
    with tarfile.open(fileobj=io.BytesIO(git("archive", SOURCE[role]["sha"]))) as archive:
        members = archive.getmembers()
        for member in members:
            path = Path(member.name)
            need((member.isfile() or member.isdir()) and not path.is_absolute() and ".." not in path.parts and
                 path.name != ".gitattributes", "unexpected source archive member")
        archive.extractall(target, members=members)
    (target / ".tmp").mkdir()
    call("sh", target / "scripts/setup-modules.sh", target, cwd=target)


def build_tools(go, work, head, native):
    tools = work / "tools"
    tools.mkdir()
    for name in ("benchplan", "benchrun", "benchgate"):
        call(go, "build", "-p", "1", "-o", tools / name, "./scripts/" + name, cwd=head)
    if native:
        call(go, "install", BENCHSTAT, cwd=head, env={**os.environ, "GOBIN": str(tools)})
    profile = call(tools / "benchrun", "performance-profile")
    need(sha(profile) == PROFILE_SHA, "formal compiler profile differs")
    (OUT / "compile-profile.txt").write_bytes(profile)
    return tools


def plan(tools, output, case):
    expected, targets, batch, selected = (output / name for name in ("expected.json", "targets.tsv", "batch.tsv", "confirmation.json"))
    leaves = [{"Package": case.package, "Name": name} for name in case.leaves]
    write(expected, {"Base": leaves, "Head": leaves})
    targets.write_text("".join(f"{case.package}\t{name}\n" for name in case.leaves))
    call(tools / "benchplan", "--confirmation-plan", expected, targets, batch, selected)
    call(tools / "benchplan", "--verify-profile-batch", "confirmation", selected, batch)
    need(batch.read_text() == f"{case.package}\t{case.profile}\t{case.selector}\n", "formal confirmation leaf differs")
    return expected


def compile_arm(go, tools, wrapper, runtime, role, source, work, output, case, native):
    evidence, target = output / role, work / f"binary-{output.name}-{role}"
    evidence.mkdir()
    command = "compile-performance-baseline" if role == "A" else "compile-performance"
    call(tools / "benchrun", command, source, target, case.package, case.profile,
         env={**os.environ, "PATH": str(wrapper.parent) + os.pathsep + os.environ["PATH"],
              "LUXO_WITNESS_REAL_GO": go, "LUXO_WITNESS_PROFILE_LOG": str(evidence)})
    binary = target / (case.stem + ".test")
    info = call(go, "version", "-m", binary)
    need(info.splitlines()[0].endswith(b": go1.27.1") and b"\tbuild\tCGO_ENABLED=1\n" in info, "wrong linked Go compiler or CGO")
    if native:
        runtime["inspect_binary"](go, binary, evidence, case.hot, work)
    else:
        (evidence / "buildinfo.txt").write_bytes(info)
    raw = runtime["sample"](binary, source, case.package, case.selector, "1x")
    headers = {key: value.rstrip() for key, value in (line.split(b": ", 1) for line in raw.splitlines()
               if line.startswith((b"goos: ", b"goarch: ", b"cpu: ")))}
    cpu, platform = (case.cpu, (b"linux", b"amd64")) if native else (headers[b"cpu"].decode(), (headers[b"goos"], headers[b"goarch"]))
    runtime["inventory"](raw, case.leaves, cpu, case.package, platform, one_iteration=True)
    (evidence / "inventory.raw").write_bytes(raw)
    return binary


def run(runtime, harness_path, route_record):
    native = route_record is not None
    proof = binding()
    os.environ.update(GOWORK="off", GOTOOLCHAIN="local", GOFLAGS="")
    if native:
        need(not os.environ.get("GOMAXPROCS"), "runner overrides Go startup CPU count")
    else:
        os.environ["GOMAXPROCS"] = "2"
    go = shutil.which("go")
    need(go is not None, "missing Go compiler")
    values = tuple(call(go, "env", *GO_FIELDS).decode().splitlines())
    need(values == NATIVE_GO if native else values[0] == "go1.27.1" and values[6] == "1", "wrong Go configuration")
    write(OUT / "binding.json", {**proof, "native": native, "go": dict(zip(GO_FIELDS, values)),
          "goSHA256": runtime["digest"](Path(go)), "host": text(call("uname", "-a"))})
    if native:
        (OUT / "lscpu.json").write_bytes(call("lscpu", "--json"))
    with TemporaryDirectory(prefix="pr83-query-first-", dir=OUT.parent) as folder:
        work = Path(folder)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        arms = {role: work / role for role in SOURCE}
        for role, source in arms.items():
            archive_source(role, source)
        need((arms["A"] / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(), "Go workspaces differ")
        tools = build_tools(go, work, arms["H"], native)
        write(OUT / "tools.json", {path.name: runtime["digest"](path) for path in tools.iterdir()})
        wrapper = work / "go-wrapper/go"
        wrapper.parent.mkdir()
        shutil.copyfile(harness_path / "go-capture.py", wrapper)
        wrapper.chmod(0o700)
        results = {}
        for key, case in SCOPES.items():
            if not native or case.cpu == route_record["cpu"]:
                results[key] = execute_scope(go, tools, wrapper, runtime, arms, work, key, case, native)
        if native:
            need(boot() == route_record["boot"], "runner changed during paired samples")
    result = {"native": native, "privateWorkRemoved": True, "scopes": results}
    if native:
        result["route"] = route_record
    write(OUT / ("result.json" if native else "preflight.json"), result)


def execute_scope(go, tools, wrapper, runtime, arms, work, key, case, native):
    output = OUT / key
    output.mkdir()
    expected = plan(tools, output, case)
    binaries = {role: compile_arm(go, tools, wrapper, runtime, role, source, work, output, case, native)
                for role, source in arms.items()}
    for suffix in ("overlay.json", "dependencies.tsv"):
        name = f"{case.stem}.{suffix}"
        a, h = ((output / role / name).read_bytes() for role in SOURCE)
        need(a == h, f"formal benchmark {suffix} differs")
        if suffix == "overlay.json":
            need(sha(a) == OVERLAY_DIGESTS[key], "formal benchmark overlay differs")
    if not native:
        return {"discovered": case.leaves}
    samples = output / "samples"
    samples.mkdir()
    runtime["CONFIG"]["cpu"] = case.cpu
    count = runtime["measure"](arms, binaries, case.package, case.selector, case.leaves, samples)
    codes = runtime["gate"](tools, expected, arms["H"], samples, case.package, case.leaves)
    return {"processes": count, "codes": codes}


def verify_sample(archive, route_record, runtime):
    data = json.loads(archive.read("binding.json"))
    need(all(data[key] == value for key, value in binding().items()) and data["native"] and
         tuple(data["go"][key] for key in GO_FIELDS) == NATIVE_GO, "native inputs differ")
    need(sha(archive.read("compile-profile.txt")) == PROFILE_SHA, "native compile profile differs")
    result = json.loads(archive.read("result.json"))
    scopes = {key: case for key, case in SCOPES.items() if case.cpu == route_record["cpu"]}
    need(result["route"] == route_record and result["privateWorkRemoved"] and result["scopes"].keys() == scopes.keys(),
         "incomplete matched native result")
    need(not any(name.endswith((".test", ".elf", ".exe")) for name in archive.namelist()), "artifact includes full binary")
    return {key: verify_scope(archive, runtime, key, case, result["scopes"][key]) for key, case in scopes.items()}


def verify_scope(archive, runtime, key, case, result):
    def read(name):
        return archive.read(f"{key}/{name}")

    codes = result["codes"]
    need(result["processes"] == 120 and codes.keys() == runtime["CONTROLS"] | {"AH-1.forward"} and
         all(type(code) is int and code in (0, 1) for code in codes.values()), "incomplete paired result")
    order = ["process\tblock\tpair\tcomparison\tside\tarm"]
    for block, pair, comparison, sides in runtime["schedule"]():
        for side in sides:
            point = (len(order), block, pair, comparison, ("left", "right")[side], comparison[side])
            order.append("\t".join(map(str, point)))
    need(read("samples/order.tsv").decode().splitlines() == order, "paired process order differs")
    sections = {}
    for role in SOURCE:
        need(sha(read(f"{role}/{case.stem}.overlay.json")) == OVERLAY_DIGESTS[key], "native fixture differs")
        runtime["inventory"](read(f"{role}/inventory.raw"), case.leaves, case.cpu, case.package, one_iteration=True)
        symbol = case.symbol.encode()
        need(re.search(rb"\]\s+\.text\s+PROGBITS\s+", read(f"{role}/sections.txt")) and
             symbol in read(f"{role}/hot.txt") and symbol in read(f"{role}/symbols.txt"), "linked disassembly absent")
        info = read(f"{role}/buildinfo.txt")
        need(info.splitlines()[0].endswith(b": go1.27.1") and all(field in info for field in (b"\tbuild\tGOOS=linux\n",
             b"\tbuild\tGOARCH=amd64\n", b"\tbuild\tGOAMD64=v1\n", b"\tbuild\tCGO_ENABLED=1\n")), "wrong native ELF")
        sections[role] = json.loads(read(f"{role}/elf.json"))
        need(sections[role].keys() == {"fileSHA256", "text", "rodata"} and
             all(re.fullmatch("[0-9a-f]{64}", value) for value in sections[role].values()), "linked section digest absent")
    deps = case.stem + ".dependencies.tsv"
    need(read(f"A/{deps}") == read(f"H/{deps}"), "native dependency closure differs")
    for comparison in runtime["PAIRS"]:
        for block in (1, 2):
            for side in ("left", "right"):
                raw = read(f"samples/{comparison}-{block}.{side}.raw")
                runtime["inventory"](raw, case.leaves, case.cpu, case.package, repeats=10)
    for gate, code in codes.items():
        report = read(f"samples/{gate}.gate.txt").decode()
        need("performance gate passed:" in report if code == 0 else runtime["rejected_gate"](report, gate.split("-")[0]),
             "gate result and official evaluator disagree")
    return {"codes": codes, "sections": sections, "textIdentical": sections["A"]["text"] == sections["H"]["text"],
            "hotDisassemblyIdentical": read("A/hot.txt") == read("H/hot.txt")}


def summarize(runtime):
    active, run, attempt = activation()
    artifacts = json.loads(call("gh", "api", f"repos/{REPO}/actions/runs/{run}/artifacts?per_page=100"))["artifacts"]
    entries = []
    for slot in SLOTS:
        name = f"{NAME}-{run}-{attempt}-{slot}"
        matches = [item for item in artifacts if item["name"] == name and not item["expired"]]
        need(len(matches) == 1, f"missing or repeated native slot {slot}")
        meta = matches[0]
        raw = call("gh", "api", f"repos/{REPO}/actions/artifacts/{meta['id']}/zip")
        identity = meta["workflow_run"]
        need((identity["head_sha"], identity["id"], identity["repository_id"]) == (active, int(run), 1199679598) and
             len(raw) == meta["size_in_bytes"] and meta["digest"] == "sha256:" + sha(raw), "native artifact identity differs")
        with ZipFile(io.BytesIO(raw)) as archive:
            need(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), "native archive damaged")
            row = json.loads(archive.read("route.json"))
            need((row["slot"], row["head"], row["run"], row["attempt"]) == (slot, active, run, attempt) and
                 row["matched"] == (row["cpu"] in CPUS), "native CPU route differs")
            entry = {"route": row, "artifact": meta["id"], "digest": meta["digest"]}
            if row["matched"]:
                entry["scopes"] = verify_sample(archive, row, runtime)
            else:
                need(archive.namelist() == ["route.json"], "unmatched slot entered the timed path")
            entries.append(entry)
    matched = [entry for entry in entries if entry["route"]["matched"]]
    need(len({entry["route"]["boot"] for entry in entries}) == len(SLOTS), "repeated runner boot")
    missing = sorted(CPUS - {entry["route"]["cpu"] for entry in matched})
    failed = {entry["route"]["slot"]: [key for key, scope in entry["scopes"].items() if any(scope["codes"].values())]
              for entry in matched}
    failed = {slot: keys for slot, keys in failed.items() if keys}
    write(ROOT / ".tmp/pr83-query-first-summary.json", {**binding(), "slots": entries, "matched": len(matched),
          "missingCPU": missing, "failed": failed})
    need(not missing and not failed, "original runner unavailable, unstable controls, or confirmed regression")


def main():
    mode = sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    if mode == ["--probe"]:
        row = route()
        write(OUT / "route.json", row)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
            print("matched=" + str(row["matched"]).lower(), file=stream)
        return
    runtime, path = harness()
    if mode == ["--summarize"]:
        summarize(runtime)
    elif mode == ["--preflight"]:
        need(text(git("rev-parse", "HEAD")) == HEAD, "preflight checkout must be the original product head")
        run(runtime, path, None)
    else:
        need(not mode, "use --probe, --preflight or --summarize")
        row = route()
        need(row["matched"] and json.loads((OUT / "route.json").read_bytes()) == row, "unmatched or changed route")
        run(runtime, path, row)


if __name__ == "__main__":
    main()
