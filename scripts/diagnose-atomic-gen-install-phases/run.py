"""Run phase instrumentation in its own workflow without acceptance timing."""

from contextlib import ExitStack
from gzip import decompress
from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
FIXTURES = HERE.parent / "diagnose-atomic-gen-incremental-linux-cost"
ENGINE = runpy.run_path(str(HERE.parent / "diagnose-atomic-save-linux-cost" / "run.py"))
OUT = ROOT / ".tmp/atomic-install-phases-evidence"


def digest(data):
    return sha256(data).hexdigest()


def checked(condition, message):
    if not condition:
        raise ValueError(message)


def git(*args, cwd=ROOT):
    return subprocess.check_output(["git", *args], cwd=cwd, text=True).strip()


def apply(worktree, source, spec):
    checked(git("write-tree", cwd=worktree) == spec["before"], "wrong phase source base")
    packed = (HERE / spec["bundle"]).read_bytes()
    data = decompress(packed)
    checked(digest(packed) == spec["bundleSHA256"] and digest(data) == spec["sha256"], "wrong phase patch")
    patch = source / spec["bundle"].removesuffix(".gz")
    patch.write_bytes(data)
    git("apply", "--index", "--whitespace=error-all", patch, cwd=worktree)
    checked(git("write-tree", cwd=worktree) == spec["after"], "wrong phase product tree")


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    checked(os.environ["GITHUB_REPOSITORY"] == "light-speak/luxo" and
            os.environ["GITHUB_EVENT_NAME"] == "push" and os.environ["GITHUB_REF"] == manifest["ref"],
            "wrong diagnostics branch")
    head = os.environ["GITHUB_SHA"]
    checked(git("rev-parse", "HEAD") == head, "wrong diagnostics checkout")
    parent = git("cat-file", "-p", "HEAD").split("\n\n", 1)[0]
    checked([line for line in parent.splitlines() if line.startswith("parent ")] ==
            ["parent " + manifest["diagnosticParent"]], "wrong diagnostics parent")
    for path, checksum in manifest["frozenFixtureAndProbeInputs"].items():
        checked(digest((ROOT / path).read_bytes()) == checksum, f"wrong phase input {path}")
    git("fetch", "--depth=1", "--no-tags", "origin", manifest["main"])
    checked(git("rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() ==
            [manifest["main"], manifest["mainTree"]], "wrong main checkout")
    cpu = min(os.sched_getaffinity(0))
    os.sched_setaffinity(0, {cpu})
    patches = manifest["patches"]
    with TemporaryDirectory(prefix="atomic-install-phases-", dir=ROOT / ".tmp") as temporary, ExitStack() as stack:
        work = Path(temporary)
        measurements = work / "measurements"
        measurements.mkdir()
        mount = ENGINE["mount_identity"](measurements)
        identity = {**manifest, "head": head, "cpu": cpu, "mount": mount}
        (OUT / "source.json").write_text(json.dumps(identity, indent=2) + "\n")
        for role in ("before", "after"):
            source = stack.enter_context(ENGINE["checkout"](work / role, manifest["main"]))
            checked(ENGINE["mount_identity"](source) == mount == ENGINE["mount_identity"](OUT), "phase filesystem changed")
            apply(source, work, patches["save"])
            apply(source, work, patches["old-gen"])
            if role == "after":
                apply(source, work, patches["install-first"])
            checked(git("rev-parse", ":go.mod", ":go.sum", cwd=source).splitlines() == manifest["moduleBlobs"],
                    "unexpected phase module graph")
            subprocess.run(
                ["python3", "-I", "-B", HERE / "run-publication-phases.py", source, FIXTURES, OUT / role],
                cwd=ROOT, env={**os.environ, "TMPDIR": str(measurements)}, check=True,
            )
        checked(ENGINE["mount_identity"](measurements) == mount, "phase filesystem changed")


if __name__ == "__main__":
    OUT.mkdir(parents=True)
    run()
