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
BRANCH = "refs/heads/diagnostics/atomic-save-s4c-windows"
WINDOWS_WORKFLOW = ".github/workflows/diagnose-atomic-save-s4c-windows.yml"
PUBLISHED_S4C = "a8fba72bc5fd5247b8dd4880e9396e66234e0c57"
WORKFLOW = ".github/workflows/diagnose-atomic-save-s4c.yml"
CARRIER_HISTORY = (
    "ff158ba7df32515d8b26605284ae0866a9c1c880",
    "1687be72e605e2f897171a98774d85a15ac011ef",
    "573267113c3d8fe21e7d471434b7adf049106ccc",
    "2efb3cb86f4fe317df7bcccf6402ecdd7ae1ab31",
)
BINDING = "s4c-binding.json"
BINDING_SHA = "dcef8b9bdbd723bfed256df8d28e40716d8911c237f225005dec739209824786"
FLOOR = "s4c-native-coverage.json.gz"
OUT = ROOT / ".tmp/atomic-save-linux-cost-evidence"


def require(condition, explanation):
    if not condition:
        raise ValueError(explanation)


def git(*args):
    return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT)


def original_paths(root, here):
    original_additions = {WORKFLOW, *((here / name).relative_to(root).as_posix() for name in (
        BINDING, FLOOR, "s4c-platform-link.patch.gz", "s4c-qualify.py"))}
    return {"A\t" + item for item in original_additions} | {"M\t" + (here / "verify-native.py").relative_to(root).as_posix()}


def verified_binding():
    context = ("RUNNER_ENVIRONMENT", "GITHUB_EVENT_NAME", "GITHUB_REPOSITORY", "GITHUB_REF")
    require(tuple(os.environ.get(key) for key in context) ==
            ("github-hosted", "push", "light-speak/luxo", BRANCH), "wrong hosted workflow")
    ancestry = ("HEAD", "HEAD^", "HEAD^^", "HEAD^^^", "HEAD^^^^", "HEAD^^^^^")
    require(git("rev-parse", *ancestry).decode().splitlines() ==
            [os.environ["GITHUB_SHA"], PUBLISHED_S4C, *CARRIER_HISTORY], "wrong workflow revision or carrier chain")
    names = "--no-renames", "--name-status"
    require(set(git("diff", *names, CARRIER_HISTORY[0], PUBLISHED_S4C).decode().splitlines())
            == original_paths(ROOT, HERE), "original S4c carrier protocol, fixture or path changed")
    script, binding_path = ((HERE / name).relative_to(ROOT).as_posix() for name in ("s4c-qualify.py", BINDING))
    retry_paths = {"A\t" + WINDOWS_WORKFLOW, "M\t" + script, "M\t" + binding_path}
    require(set(git("diff", *names, PUBLISHED_S4C, "HEAD").decode().splitlines()) == retry_paths,
            "Windows replay changed its native driver, payload, floor or unrelated path")
    git("diff", "--exit-code", "HEAD", "--")
    raw = (HERE / BINDING).read_bytes()
    require(sha256(raw).hexdigest() == BINDING_SHA, "wrong S4c binding")
    binding = json.loads(raw)
    previous = json.loads(git("show", f"{PUBLISHED_S4C}:{binding_path}"))
    require(previous["diagnosticParent"] == CARRIER_HISTORY[0] and
            binding == {**previous, "diagnosticParent": PUBLISHED_S4C}, "Windows replay altered the exact S4c binding")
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
