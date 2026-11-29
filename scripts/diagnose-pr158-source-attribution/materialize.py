"""Reconstruct the four pinned PR 158 trees in a disposable workspace."""

import hashlib
import os
from pathlib import Path
import subprocess


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def git(repo, *args, data=None):
    return subprocess.check_output(
        ["git", "--no-replace-objects", "-C", repo, *args],
        input=data, env=os.environ | {"GIT_NO_LAZY_FETCH": "1"},
    )


def object_directory(repo):
    path = git(repo, "rev-parse", "--path-format=absolute", "--git-path", "objects").decode().strip()
    require("\n" not in path and Path(path).is_dir(), "Invalid Git object store")
    return path


def materialize(base_repo, head_repo, work, partition):
    repo = work / "trees"
    repo.mkdir()
    git(repo, "init", "--quiet", "--bare", "--template=", "--object-format=sha1")
    alternates = sorted({object_directory(base_repo), object_directory(head_repo)})
    (repo / "objects/info/alternates").write_text("\n".join(alternates) + "\n")
    base, head = (partition[key] for key in ("base", "head"))
    stages = partition["sourceArms"]
    require([stage["name"] for stage in stages] == list("AMPH"), "Invalid source stages")
    for commit, stage in ((base, stages[0]), (head, stages[-1])):
        tree = git(repo, "rev-parse", f"{commit}^{{tree}}").decode().strip()
        require(tree == stage["tree"], f"Wrong source tree for {stage['name']}")
    expected_paths = [path for stage in stages for path in stage["changedPaths"]]
    changed_paths = git(repo, "diff", "--no-renames", "--name-only", "-z", base, head)
    require(changed_paths.decode().split("\0")[:-1] == sorted(set(expected_paths))
            and len(expected_paths) == len(set(expected_paths)), "Invalid partition changed paths")
    git(repo, "read-tree", base)
    sources = {}
    for stage in stages:
        name, paths = stage["name"], stage["changedPaths"]
        if paths:
            patch = git(repo, "diff", "--binary", "--full-index", "--no-ext-diff", "--no-renames",
                        base, head, "--", *paths)
            require(sha(patch) == stage["patchSHA256"], f"Wrong {name} patch")
            git(repo, "apply", "--cached", "--whitespace=error-all", "-", data=patch)
        tree = git(repo, "write-tree").decode().strip()
        require(tree == stage["tree"], f"Wrong materialized {name} tree")
        source = work / name
        source.mkdir()
        git(repo, "--work-tree=" + str(source), "checkout-index", "--all",
            "--prefix=" + str(source) + "/")
        sources[name] = source
    return sources
