#!/usr/bin/env python3
"""Attribute allocations only; process profiles include fixture setup and priming."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ORIGINAL = HERE.parent / "diagnose-atomic-gen-incremental-linux-cost"
D = runpy.run_path(str(ORIGINAL / "run.py"))
ROOT = D["ROOT"]
OUT = ROOT / ".tmp/atomic-gen-linux-allocation-evidence"
PPROF = None
require, checksum, cmd, save = (D[name] for name in ("require", "checksum", "cmd", "save"))


def profile_argv(binary, case, snapshot, cpu):
    pattern = "/".join("^" + re.escape(part) + "$" for part in case.split("/"))
    return ["taskset", "-c", str(cpu), str(binary), "-test.run=^$", "-test.bench=" + pattern,
            "-test.benchtime=1x", "-test.memprofilerate=1", "-test.memprofile=" + str(snapshot),
            "-test.count=1", "-test.cpu=1", "-test.benchmem", "-test.timeout=5m"]


def validate_profile(raw, root):
    require(re.search(r"(?m)^Period: 1$", raw) is not None, "profile sampling period changed")
    require("alloc_objects/count" in raw and "alloc_space/bytes" in raw, "missing allocation sample types")
    require(re.search(root.removesuffix("$") + r"(?=\s|$)", raw, re.MULTILINE) is not None, "profile lacks encoded production Go symbols")


def pprof(arguments, output):
    require(PPROF is not None, "pprof tool was not bound")
    result = subprocess.run([str(PPROF), "-symbolize=none", *arguments],
                            cwd=ROOT, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    output.write_text(result.stdout)
    output.with_suffix(output.suffix + ".stderr").write_text(result.stderr)
    require(result.returncode == 0, "pprof analysis failed: " + output.name)
    return result.stdout


def capture(role, suite, binary, source, disk, cpu, manifest):
    folder = OUT / role / suite
    folder.mkdir(parents=True)
    snapshot = folder / "process.pprof"
    require(not snapshot.exists(), "profile would overwrite an existing file")
    case = manifest["profileProtocol"]["cases"][suite]["benchmark"]
    arguments = profile_argv(binary, case, snapshot, cpu)
    environment = {**os.environ, "TMPDIR": str(disk), "GODEBUG": "profstackdepth=256"}
    result = subprocess.run(arguments, cwd=source / "cmd/luxo", env=environment,
                            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (folder / "benchmark.raw.txt").write_text(result.stdout)
    require(result.returncode == 0, "profile process failed: " + role + "/" + suite)
    D["configure_profile"](manifest, manifest["comparisonScopes"]["release"], suite)
    D["parse_output"](result.stdout, suite, 1)
    require(snapshot.is_file() and 0 < snapshot.stat().st_size <= 16777216, "missing or excessive profile")
    root = manifest["profileProtocol"]["cases"][suite]["rootRegex"]
    raw = pprof(["-raw", str(snapshot)], folder / "profile.raw.txt")
    validate_profile(raw, root)
    for metric in ("alloc_objects", "alloc_space"):
        prefix = ["-sample_index=" + metric, "-nodecount=80", "-top"]
        pprof([*prefix, str(snapshot)], folder / (metric + ".whole-flat.txt"))
        pprof([*prefix, "-focus=" + root, str(snapshot)], folder / (metric + ".root-flat.txt"))
        pprof([*prefix, "-cum", "-focus=" + root, str(snapshot)], folder / (metric + ".root-cum.txt"))
        pprof(["-sample_index=" + metric, "-nodecount=100", "-top", "-cum", "-lines",
               "-focus=" + root, str(snapshot)], folder / (metric + ".root-lines-cum.txt"))
        if role == "Gen":
            pprof(["-sample_index=" + metric, "-traces", "-lines",
                   "-focus=(checkedGenerationDestination|generationPathInfo|checkGenerationParents)$", str(snapshot)],
                  folder / (metric + ".observation-traces.txt"))
        else:
            (folder / (metric + ".observation-traces.txt")).write_text("Not applicable: these Gen transaction symbols do not exist in main223." + chr(10))
    save(folder / "contract.json", {"role": role, "suite": suite, "benchmark": case,
         "argv": list(map(str, arguments)), "binarySHA256": checksum(binary.read_bytes()),
         "profileSHA256": checksum(snapshot.read_bytes()), "profileBytes": snapshot.stat().st_size,
         "samplingRate": 1, "stackDepth": 256, "expectedBenchmarkN": 1,
         "boundary": manifest["profileProtocol"]["boundary"], "fixtureContract": manifest["fixtureCallSites"][suite],
         "timeInferencePermitted": False, "formalAllocationAcceptance": False})
    return snapshot


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    require(checksum(Path(__file__).read_bytes()) == manifest["profileRunnerSHA256"], "wrong profile runner")
    require(checksum((ORIGINAL / "run.py").read_bytes()) == manifest["diagnosticRunnerSHA256"], "wrong original driver")
    go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(go == manifest["go"] and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS") and not os.getenv("GODEBUG"),
            "wrong native allocation environment")
    require(os.environ.get("ATOMIC_TIMING_PROFILE") == "short", "wrong allocation case selection")
    revision = D["event"](manifest)
    go_tool = Path(shutil.which("go")).resolve()
    identities = {str(go_tool): checksum(go_tool.read_bytes())}
    cpu = min(os.sched_getaffinity(0))
    scope = manifest["comparisonScopes"]["release"]
    with TemporaryDirectory(prefix="atomic-gen-alloc-", dir=ROOT / ".tmp") as tmp, ExitStack() as resources:
        work = Path(tmp)
        sources = D["checkout_layer"](manifest, scope, resources, work)
        tools, disk = work / "tools", work / "scratch"
        tools.mkdir()
        disk.mkdir()
        global PPROF
        PPROF = tools / "pprof"
        cmd("go", "build", "-p=1", "-trimpath", "-o", PPROF, "cmd/pprof", cwd=sources["Main"])
        pprof_tool = PPROF
        identities[str(pprof_tool)] = checksum(pprof_tool.read_bytes())
        mount = D["ENGINE"]["mount_identity"](disk)
        require(all(D["ENGINE"]["mount_identity"](path) == mount for path in (*sources.values(), tools, OUT)), "profile disk changed")
        save(OUT / "source.json", {**manifest, "workflow": revision, "runID": os.environ["GITHUB_RUN_ID"],
              "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "allocationAttributionOnly": True,
              "cpuAffinity": cpu, "filesystem": mount, "toolSHA256": identities})
        programs = {role: D["compile_cli"](source, role, tools, manifest, "gen") for role, source in sources.items()}
        binaries = {role: checksum(binary.read_bytes()) for role, binary in programs.items()}
        require(len(set(binaries.values())) == 2, "profile arms have identical binaries")
        save(OUT / "binary-sha256.json", binaries)
        profiles = {}
        for suite, order in (("gen", ("Main", "Gen")), ("compose", ("Gen", "Main"))):
            for role in order:
                require(D["ENGINE"]["mount_identity"](disk) == mount, "profile mount changed")
                profiles[role, suite] = capture(role, suite, programs[role], sources[role], disk, cpu, manifest)
        for suite in ("gen", "compose"):
            root = manifest["profileProtocol"]["cases"][suite]["rootRegex"]
            for metric in ("alloc_objects", "alloc_space"):
                pprof(["-sample_index=" + metric, "-top", "-cum", "-lines", "-nodecount=100", "-focus=" + root,
                       "-diff_base=" + str(profiles["Main", suite]), str(profiles["Gen", suite])],
                      OUT / (suite + "." + metric + ".root-diff.txt"))
        require(binaries == {role: checksum(binary.read_bytes()) for role, binary in programs.items()}, "profile binaries changed")
        require(identities == {str(path): checksum(path.read_bytes()) for path in (go_tool, pprof_tool)}, "Go tools changed")
        save(OUT / "result.json", {"profileProcesses": 4, "cases": manifest["profileProtocol"]["cases"],
              "profiles": {role + "/" + suite: checksum(path.read_bytes()) for (role, suite), path in profiles.items()},
              "boundary": manifest["profileProtocol"]["boundary"], "timeInferencePermitted": False,
              "formalAllocationAcceptance": False, "success": True})
    return 0


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
