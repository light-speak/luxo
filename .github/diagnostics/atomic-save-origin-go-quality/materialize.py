"""Replay only the Windows module path fix before running the main Go checks."""
from gzip import decompress
from hashlib import sha256
from pathlib import Path
import argparse
import json
import os
import subprocess


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
WORKFLOW = ".github/workflows/diagnose-atomic-save-origin-go-quality.yml"
INPUTS = {
    WORKFLOW,
    ".github/diagnostics/atomic-save-origin-go-quality/materialize.py",
    ".github/diagnostics/atomic-save-origin-go-quality/source.json",
}
TARGET = ROOT / ".tmp/origin-go-quality-product"
EVIDENCE = ROOT / ".tmp/origin-go-quality-evidence"
BRANCH = "refs/heads/diagnostics/atomic-save-4cf644e"
PREVIOUS = ".github/diagnostics/atomic-save-windows-origin"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def git(*args, directory=ROOT, data=None):
    command = ["git", "--no-replace-objects", "-C", str(directory), *args]
    return subprocess.run(command, input=data, check=True, stdout=subprocess.PIPE).stdout


def text(*args, directory=ROOT):
    return git(*args, directory=directory).decode().strip()


def digest(data):
    return sha256(data).hexdigest()


def check_event(spec):
    head = text("rev-parse", "HEAD")
    environment = ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT", "GITHUB_SHA")
    require(tuple(os.environ.get(name) for name in environment)
            == ("light-speak/luxo", "push", BRANCH, "github-hosted", head), "unexpected diagnostic source")
    parent = spec["windows"]["head"]
    require(text("show", "-s", "--format=%P", "HEAD") == parent
            and text("rev-parse", f"{parent}^{{tree}}") == spec["windows"]["tree"], "Windows diagnostic ancestry")
    change = text("diff", "--no-renames", "--name-status", parent, head).splitlines()
    require(set(change) == {f"A\t{path}" for path in INPUTS}, "unexpected diagnostics in workflow head")
    require(not text("status", "--porcelain", "--untracked-files=no"), "diagnostic checkout drift")
    return head


def check_inputs(spec):
    main = spec["main"]
    require(text("rev-parse", f"{main}^{{tree}}") == spec["mainTree"], "main tree mismatch")
    require(all(text("rev-parse", f"{main}:{path}") == blob for path, blob in spec["mainInputs"].items()),
            "official workflow or workspace source drift")
    prior = spec["windows"]
    require(digest(git("show", f'{prior["head"]}:{PREVIOUS}/manifest.json')) == prior["manifestSHA256"],
            "Windows diagnostic manifest drift")
    prior_source = json.loads(git("show", f'{prior["head"]}:{PREVIOUS}/manifest.json'))
    require(prior_source["main"] == main and prior_source["trees"]["origin"] == spec["productTree"]
            and prior_source["fixPaths"] == spec["productPaths"], "Windows product source drift")
    bundle = git("show", f'{prior["head"]}:{PREVIOUS}/windows-origin-paths.patch.gz')
    require(digest(bundle) == prior_source["windowsProductBundleSHA256"], "Windows product bundle drift")
    patch = decompress(bundle)
    require(digest(patch) == spec["productPatchSHA256"] == prior_source["windowsProductPatchSHA256"],
            "unexpected product patch")
    return patch


def check_candidate(spec):
    require(TARGET.resolve() == TARGET and text("rev-parse", "HEAD", directory=TARGET) == spec["main"]
            and text("write-tree", directory=TARGET) == spec["productTree"], "wrong candidate tree")
    changed = text("diff", "--cached", "--no-renames", "--name-status", directory=TARGET).splitlines()
    require(changed == [f"M\t{path}" for path in spec["productPaths"]]
            and not text("diff", "--name-only", directory=TARGET), "unexpected candidate changes")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("prepare", "seal"))
    args = parser.parse_args()
    spec = json.loads((HERE / "source.json").read_bytes())
    head = check_event(spec)
    require((ROOT / ".tmp").resolve() == ROOT / ".tmp" and EVIDENCE.resolve() == EVIDENCE, "scratch path redirected")
    if args.phase == "prepare":
        patch = check_inputs(spec)
        require(TARGET.resolve() == TARGET and not TARGET.exists() and not EVIDENCE.exists(), "scratch path already used")
        EVIDENCE.mkdir(parents=True)
        git("worktree", "add", "--quiet", "--detach", str(TARGET), spec["main"])
        git("apply", "--index", "--whitespace=error-all", "--check", "-", directory=TARGET, data=patch)
        git("apply", "--index", "--whitespace=error-all", "-", directory=TARGET, data=patch)
        check_candidate(spec)
        receipt = {"source": spec, "head": head, "phase": "started",
                   "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
        (EVIDENCE / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")
        return
    check_candidate(spec)
    receipt = json.loads((EVIDENCE / "receipt.json").read_bytes())
    require(receipt["head"] == head and receipt["source"] == spec and receipt["phase"] == "started", "receipt drift")
    records = ("coverage.out", "codegen-coverage.out", "s3-coverage.out", "redis-coverage.out",
               "nats-coverage.out", "pg-coverage.out", "go.json", "coverage.txt", "packages.txt",
               "container-images.txt", "cli-window-path.txt", "s3.log", "redis.log", "nats.log", "pg.log")
    receipt["evidenceSHA256"] = {name: digest((EVIDENCE / name).read_bytes()) for name in records}
    receipt["phase"] = "passed"
    (EVIDENCE / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
