#!/usr/bin/env python3
"""Qualify the exact final Save source with the published native and strict protocols."""

from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
BRANCH = "refs/heads/diagnostics/atomic-save-s4c"
WORKFLOW = ".github/workflows/diagnose-atomic-save-s4c.yml"
CARRIER_HISTORY = (
    "ff158ba7df32515d8b26605284ae0866a9c1c880",
    "1687be72e605e2f897171a98774d85a15ac011ef",
    "573267113c3d8fe21e7d471434b7adf049106ccc",
    "2efb3cb86f4fe317df7bcccf6402ecdd7ae1ab31",
)
BINDING = "s4c-binding.json"
BINDING_SHA = "69e25cf54c9f6627ca70625eafe3a42ea4aeeb00f95ef9bd2b6beb32ca272bd7"
FLOOR = "s4c-native-coverage.json.gz"
OUT = ROOT / ".tmp/atomic-save-linux-cost-evidence"


def require(condition, explanation):
    if not condition:
        raise ValueError(explanation)


def git(*args):
    return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT)


def verified_binding():
    context = ("RUNNER_ENVIRONMENT", "GITHUB_EVENT_NAME", "GITHUB_REPOSITORY", "GITHUB_REF")
    require(tuple(os.environ.get(key) for key in context) ==
            ("github-hosted", "push", "light-speak/luxo", BRANCH), "wrong hosted workflow")
    ancestry = ("HEAD", "HEAD^", "HEAD^^", "HEAD^^^", "HEAD^^^^")
    require(git("rev-parse", *ancestry).decode().splitlines() == [os.environ["GITHUB_SHA"], *CARRIER_HISTORY],
            "wrong workflow revision or carrier chain")
    added = {WORKFLOW, *(str((HERE / name).relative_to(ROOT)) for name in (
        BINDING, FLOOR, "s4c-platform-link.patch.gz", "s4c-qualify.py"))}
    allowed = {"A\t" + item for item in added} | {"M\t" + str((HERE / "verify-native.py").relative_to(ROOT))}
    require(set(git("diff", "--no-renames", "--name-status", CARRIER_HISTORY[0], "HEAD").decode().splitlines())
            == allowed, "carrier protocol, fixture or unrelated path changed")
    git("diff", "--exit-code", "HEAD", "--")
    raw = (HERE / BINDING).read_bytes()
    require(sha256(raw).hexdigest() == BINDING_SHA, "wrong S4c binding")
    binding = json.loads(raw)
    require(binding["diagnosticParent"] == CARRIER_HISTORY[0], "wrong binding parent")
    for name, expected in binding["carrierInputsSHA256"].items():
        data = (ROOT / name).read_bytes()
        require(data == git("show", f"{CARRIER_HISTORY[0]}:{name}") and sha256(data).hexdigest() == expected,
                "wrong published carrier input " + name)
    return binding


def materialize(anchored, binding, carrier, baseline, work, resources):
    prior = "s2" if baseline == "s4b" else baseline
    arms = anchored["subjects"](carrier, resources, work, prior)
    old_s2, old_s3, s4a, s4b, s4c = binding["sourceLayers"]
    require([old_s2, old_s3] == carrier["sourceLayers"], "wrong original S2/S3 receipt")
    s4 = runpy.run_path(str(HERE / "s4-native.py"))
    layer = s4["apply_layer"]
    if baseline == "s4b":
        layer(anchored, binding, {**old_s3, "product": "S3", "parentTree": old_s2["tree"]}, arms["A"], work)
        for value in (s4a, s4b):
            layer(anchored, binding, value, arms["A"], work)
    for value in (s4a, s4b, s4c):
        layer(anchored, binding, value, arms["C"], work)
    cmd = anchored["cmd"]
    source = binding["source"]
    candidate = arms["C"]
    require(cmd("git", "diff", "--cached", "--name-only", source["main"], cwd=candidate).splitlines()
            == source["proposalPaths"], "wrong complete S4c changed-path inventory")
    require(cmd("git", "rev-parse", ":go.mod", ":go.sum", cwd=candidate).splitlines()
            == source["candidateModuleBlobs"], "wrong S4c module graph")
    return arms


def strict(binding):
    anchored = runpy.run_path(str(HERE / "run.py"))
    engine = anchored["ENGINE"]
    cmd, save = engine["cmd"], engine["save"]
    carrier = json.loads((HERE / "binding.json").read_bytes())
    baseline, suite = (os.environ["ATOMIC_SAVE_COMPARISON"], os.environ["ATOMIC_ANCHORED_SUITE"])
    require(baseline in {"main", "s2", "s4b"} and suite in {"replacement", "fallback"},
            "wrong strict comparison")
    native_go = json.loads(cmd("go", "env", "-json", *binding["go"]))
    require(native_go == binding["go"] and not os.getenv("GOFLAGS") and
            tuple(os.environ.get(key) for key in ("GOMAXPROCS", "GOTOOLCHAIN", "GOWORK")) == ("1", "local", "off"),
            "wrong observed Go environment")
    source = binding["source"]
    s3 = binding["sourceS3"]
    for revision, tree in ((source["main"], source["mainTree"]), (s3["commit"], s3["tree"])):
        cmd("git", "fetch", "--depth=1", "--no-tags", "origin", revision)
        require(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() == [revision, tree],
                "unexpected authenticated source revision")
    # The existing driver retains both same-side directions and both cross-arm samples.
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-s4c-", dir=OUT.parent) as scratch, ExitStack() as resources:
        work = Path(scratch)
        arms = materialize(anchored, binding, carrier, baseline, work, resources)
        disk, tools = work / "measurements", work / "tools"
        disk.mkdir()
        tools.mkdir()
        filesystem = engine["mount_identity"](disk)
        require(filesystem["fstype"] == "ext4" and all(engine["mount_identity"](path) == filesystem
                for path in (*arms.values(), tools, OUT)), "strict samples require the same native ext4 filesystem")
        save(OUT / "source.json", {**binding, "workflow": os.environ["GITHUB_SHA"], "bindingSHA256": BINDING_SHA,
             "baseline": baseline, "suite": suite, "actualGo": native_go, "cpuAffinity": cpu,
             "filesystem": filesystem, "uname": cmd("uname", "-a"), "strictGateUnchanged": True,
             "previousMainToSaveApprovalApplied": False, "arms": {
                 role: cmd("git", "write-tree", cwd=arm) for role, arm in arms.items()}})
        return anchored["performance"](suite, arms, tools, cpu, disk, filesystem, carrier, baseline)


def main():
    mode, = sys.argv[1:]
    require(mode in {"strict", "native"}, "wrong qualification mode")
    if mode == "native":
        binding = verified_binding()
        native = runpy.run_path(str(HERE / "verify-native.py"))
        require(binding["sourceLayers"][-1]["tree"] == binding["source"]["candidateTree"], "wrong native candidate")
        native["main"](BRANCH, BINDING, FLOOR)
        return 0
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        return strict(verified_binding())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise


if __name__ == "__main__":
    sys.exit(main())
