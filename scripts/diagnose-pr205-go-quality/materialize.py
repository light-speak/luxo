"""Bind the #205 Go quality run to a replayed product tree."""

import argparse
import gzip
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
A = ("eac40330133a7230475fd5239adf671c3866fb10", "4987c612b9711f23bffee4da25ccd106cdfe5cca")
H = ("7ac12dea78a26553304cae22d8e32f961925a8cf", "4e99833a08a4cb9a8fe94a81c1be97231fbd834b")
D = "c988b5e9634c45d2cd2cfebe3c962bdc462bbc45"
PATCH_SHA = "22ea9814f8c8e41ccf147e7bc56e4d7fcc63276fde77e6a9d94663e3f08cbda0"
WORKFLOW = ".github/workflows/diagnose-pr205-go-quality.yml"
FORMAL_WORKFLOW = "71b21a59e52843a3985a34ec589c6770567a2055"
SETUP_MODULES_ACTION = "07740fd2b3ce4a474be4cd0c0839d5c99b265f1d"
REF = "refs/heads/diagnostics/pr205-go-quality"
FILES = {WORKFLOW, "scripts/diagnose-pr205-go-quality/materialize.py",
         "scripts/diagnose-pr205-go-quality/product.patch.gz"}
D_PATHS = {"pkg/lux/h2transport/response.go", "pkg/lux/h2transport/response_test.go", "pkg/lux/h2transport/handler_test.go"}


def need(condition, reason):
    if not condition:
        raise ValueError(reason)


def git(repo, *args, data=None, env=None):
    return subprocess.run(["git", "--no-replace-objects", "-C", str(repo), *args], input=data,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True, env=env).stdout


def rev(repo, selector):
    return git(repo, "rev-parse", selector).decode().strip()


def check_inputs(repo):
    for revision, tree in (A, H):
        need(rev(repo, f"{revision}^{{tree}}") == tree, "product revision tree differs")
    git(repo, "merge-base", "--is-ancestor", A[0], H[0])
    need(rev(repo, f"{H[0]}:.github/workflows/test.yml") == FORMAL_WORKFLOW, "formal Go workflow differs")
    need(rev(repo, f"{H[0]}:.github/actions/setup-modules/action.yml") == SETUP_MODULES_ACTION,
         "workspace setup action differs")
    patch = gzip.decompress((HERE / "product.patch.gz").read_bytes())
    need(sha256(patch).hexdigest() == PATCH_SHA, "product patch differs")
    return patch


def verify_candidate(repo, tree):
    need(tree == D, "replayed product tree differs")
    files = git(repo, "diff", "--name-only", H[0], D).decode().splitlines()
    need(set(files) == D_PATHS, "replayed product paths differ")
    need(rev(repo, f"{D}:go.mod") == rev(repo, f"{H[0]}:go.mod"), "candidate root toolchain differs")
    need(rev(repo, f"{D}:.github/workflows/test.yml") == FORMAL_WORKFLOW, "candidate official workflow differs")


def verify_event(repo):
    active = rev(repo, "HEAD")
    fields = ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT", "GITHUB_SHA")
    want = ("light-speak/luxo", "push", REF, "github-hosted", active)
    need(tuple(os.environ.get(field) for field in fields) == want, "unexpected hosted event")
    parents = git(repo, "show", "-s", "--format=%P", active).decode().split()
    need(parents == [H[0]], "checked diagnostic is not a direct child of H")
    change = git(repo, "diff", "--no-renames", "--name-status", H[0], active).decode().splitlines()
    need(set(change) == {f"A\t{path}" for path in FILES}, "unexpected diagnostic files")
    need(not git(repo, "status", "--porcelain", "--untracked-files=no"), "diagnostic tracked checkout differs")
    return active


def receipt():
    return {"A": {"revision": A[0], "tree": A[1]}, "H": {"revision": H[0], "tree": H[1]},
            "D": {"parent": H[0], "tree": D, "patchSHA256": PATCH_SHA},
            "toolchain": "Go 1.27.4", "formalWorkflowBlob": FORMAL_WORKFLOW,
            "localWorkspaceActionBlob": SETUP_MODULES_ACTION, "checksAreOn": "D"}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--preflight", action="store_true")
    args = parser.parse_args()
    repo = args.repo.resolve()
    patch = check_inputs(repo)
    directory = repo / ".tmp"
    need(directory.resolve().parent == repo, "project scratch root resolves elsewhere")
    directory.mkdir(exist_ok=True)
    if args.preflight:
        with TemporaryDirectory(dir=directory, prefix="pr205-quality-index-") as stage:
            env = {**os.environ, "GIT_INDEX_FILE": str(Path(stage) / "index")}
            git(repo, "read-tree", H[0], env=env)
            git(repo, "apply", "--cached", "--whitespace=error-all", "-", data=patch, env=env)
            verify_candidate(repo, git(repo, "write-tree", env=env).decode().strip())
        print(json.dumps(receipt(), indent=2))
        return
    diagnostic = verify_event(repo)
    candidate = directory / "pr205-go-quality-D"
    evidence = directory / "pr205-go-quality-evidence"
    evidence.mkdir()
    git(repo, "worktree", "add", "--quiet", "--detach", str(candidate), H[0])
    git(candidate, "apply", "--index", "--whitespace=error-all", "-", data=patch)
    verify_candidate(candidate, git(candidate, "write-tree").decode().strip())
    proof = receipt() | {"diagnostic": diagnostic, "run": os.environ["GITHUB_RUN_ID"],
                        "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    (evidence / "source.json").write_text(json.dumps(proof, indent=2) + "\n")


if __name__ == "__main__":
    main()
