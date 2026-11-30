"""Verify the native scope for the exact archived #216 event and selector."""

from gzip import decompress
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/benchscope-indirect-native-evidence"
REPO = "light-speak/luxo"
BRANCH = "refs/heads/diagnostics/ci-benchscope-indirect-native"
WORKFLOW = ".github/workflows/diagnose-benchscope-indirect-native.yml"
BASE = "6856d6fadc8e19f72b9e05d554e9ee2e565c0085"
BASE_TREE = "6b7fe8ae79f3f168e261a13405cca9f61a94e38c"
PR_HEAD = "0c2fe3393e0ab561ad826f27b143abcc316b8eca"
MERGE = "b1be2e6f37a4ccbb7eba1974b485081782645f74"
PRODUCT_TREE = "4a027a9b653d212860f06d76cc5ffd62ce3da7ab"
SELECTOR_TREE = "1875b8e52453bb39b969b7254af2192074b12d8d"
PATCH_SHA = "5d6fbc7259f653115e461a33c4fea9c492d82183a180886f7f4eb4768223d82b"
PLAN_RUN = 46503858470
PLAN_ID = 15420965128
PLAN_SHA = "58cd8eb652fdd750cc99c17d79773e93ab20d3f4ec6b9cfd130c72f7a5b9d948"
WANTED_SCOPE = b"pkg/codegen\npkg/lockfile\npkg/lsp\n"


def require(ok, detail):
    if not ok:
        raise ValueError(detail)


def sha(content):
    return sha256(content).hexdigest()


def call(*args, cwd=ROOT, workspace="off", env=None):
    if env is None:
        env = {name: value for name, value in os.environ.items() if name != "GH_TOKEN"}
        env["GOWORK"] = str(workspace)
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call("git", "--no-replace-objects", *args, cwd=cwd)


def save(name, value):
    (OUT / name).write_text(json.dumps(value, indent=2) + "\n")


def authenticate():
    keys = ("RUNNER_ENVIRONMENT", "GITHUB_EVENT_NAME", "GITHUB_REPOSITORY", "GITHUB_REF")
    require(tuple(os.environ[key] for key in keys) == ("github-hosted", "push", REPO, BRANCH), "wrong hosted event")
    require(git("rev-parse", "HEAD", "HEAD^").decode().splitlines() == [os.environ["GITHUB_SHA"], BASE],
            "wrong diagnostic parent")
    allowed = {WORKFLOW, *(str((HERE / name).relative_to(ROOT)) for name in ("check.py", "benchscope.patch.gz"))}
    require(set(git("diff", "--no-renames", "--name-status", BASE, "HEAD").decode().splitlines())
            == {"A\t" + name for name in allowed}, "diagnostic modified existing source, fixture or gate")
    git("diff", "--exit-code", "HEAD", "--")
    go = json.loads(call("go", "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS"))
    require(go == {"GOVERSION": "go1.27.4", "GOHOSTOS": "linux", "GOHOSTARCH": "amd64", "GOOS": "linux",
                   "GOARCH": "amd64", "CGO_ENABLED": "1", "GOFLAGS": ""}, "wrong native Go environment")
    return go


def official_plan():
    endpoint = f"repos/{REPO}/actions/artifacts/{PLAN_ID}"
    meta = json.loads(call("gh", "api", endpoint, env=os.environ))
    raw = call("gh", "api", endpoint + "/zip", env=os.environ)
    run = meta["workflow_run"]
    require(meta["id"] == PLAN_ID and meta["name"] == "benchmark-plan-1" and not meta["expired"]
            and meta["size_in_bytes"] == len(raw) and meta["digest"] == "sha256:" + PLAN_SHA and sha(raw) == PLAN_SHA
            and (run["repository_id"], run["head_repository_id"], run["id"], run["head_sha"])
            == (1199679598, 1199679598, PLAN_RUN, PR_HEAD), "wrong official benchmark plan")
    with ZipFile(BytesIO(raw)) as archive:
        names = archive.namelist()
        require(len(set(names)) == len(names) and archive.testzip() is None, "damaged plan archive")
        require(archive.read("benchmark-revisions.txt") == f"base_sha={BASE}\ntested_sha={MERGE}\n".encode(),
                "archived plan tested another merge")
        common = archive.read("common-benchmark-packages.txt")
        old = archive.read("benchmark-packages.txt")
        changed = archive.read("changed-files.txt")
        require(old == common and len(set(common.splitlines())) == len(common.splitlines()) == 33
                and sum(name.startswith("benchmark-plan/shard-") and name.endswith(".json") for name in names) == 15,
                "wrong original benchmark scope")
    save("official-plan.json", {"run": PLAN_RUN, "artifact": PLAN_ID, "sha256": PLAN_SHA, "archiveMetadata": meta})
    return common, changed


def authenticate_products(changed, repository):
    repository.mkdir()
    git("init", "-q", cwd=repository)
    git("remote", "add", "origin", f"https://github.com/{REPO}.git", cwd=repository)
    # Resolve the exact event in a single fetch without inheriting a shallow checkout's graph.
    git("fetch", "--depth=1", "--no-tags", "origin", BASE, PR_HEAD, MERGE, cwd=repository)
    for commit, tree in ((BASE, BASE_TREE), (PR_HEAD, PRODUCT_TREE), (MERGE, PRODUCT_TREE)):
        require(git("rev-parse", commit + "^{tree}", cwd=repository).decode().strip() == tree, "wrong product tree")
    commit_headers = git("cat-file", "commit", MERGE, cwd=repository).split(b"\n\n", 1)[0].splitlines()
    require([line[7:].decode() for line in commit_headers if line.startswith(b"parent ")] == [BASE, PR_HEAD],
            "synthetic merge does not bind exact baseline and PR head")
    require(git("diff", "--no-renames", "--name-only", BASE, MERGE, cwd=repository) == changed,
            "changed paths differ from the plan")
    require(git("diff", "--no-renames", "--name-only", BASE, MERGE, "--", "go.mod", "go.sum", cwd=repository)
            == b"go.mod\n", "root Go sum or dependency file changed")
    setup = "scripts/setup-modules.sh"
    require(git("show", f"{BASE}:{setup}") == git("show", f"{MERGE}:{setup}", cwd=repository), "changed workspace setup")
    patch = decompress((HERE / "benchscope.patch.gz").read_bytes())
    require(sha(patch) == PATCH_SHA, "wrong source selector patch")
    return patch


def archive_revision(repository, commit, target):
    target.mkdir()
    data = git("archive", commit, cwd=repository)
    env = {name: value for name, value in os.environ.items() if name != "GH_TOKEN"}
    subprocess.run(("tar", "-xf", "-", "-C", target), input=data, cwd=ROOT, env=env, check=True)


def files(root):
    names = {"go.mod", "go.sum", "go.work", "go.work.sum"}
    return {str(path.relative_to(root)): sha(path.read_bytes()) for path in root.rglob("go.*")
            if path.name in names and path.is_file()}


def workspace_check(roots, args, label):
    snapshots, results = {}, {}
    for role, root in roots.items():
        before = files(root)
        raw = call("go", *args, cwd=root, workspace=root / "go.work")
        require(bool(raw.strip()), label + " returned no evidence")
        results[role] = sorted(raw.splitlines())
        snapshots[role] = {"before": before, "after": files(root)}
        (OUT / f"{label}-{role}.txt").write_bytes(raw)
    require(results["base"] == results["head"], label + " differed between exact products")
    return {"rows": len(results["base"]), "sortedSHA256": sha(b"\n".join(results["base"]) + b"\n"),
            "workspaceMetadata": snapshots}


def scope_tests(source):
    raw = call("go", "test", "-json", "-count=1", "-coverprofile=" + str(OUT/"benchscope.cover"), "./scripts/benchscope", cwd=source)
    (OUT/"tests.jsonl").write_bytes(raw)
    required = {"TestIndirectMarkerProofDoesNotWriteWorkspaceSums",
                "TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers",
                "TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers/changed_graph_at_same_selected_versions",
                "TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers/malformed_go.mod",
                "TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers/nested_module_changed",
                "TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers/version_changed"}
    passes = {event.get("Test") for event in map(json.loads, raw.splitlines()) if event.get("Action") == "pass"}
    require(required <= passes, "a required scope regression did not pass")
    (OUT/"vet.txt").write_bytes(call("go", "vet", "./scripts/benchscope", cwd=source))
    return sorted(required)


def replay(work, repository, base, head, tool, plan, changed, patch):
    archive_revision(repository, BASE, base)
    archive_revision(repository, MERGE, head)
    git("worktree", "add", "--detach", tool, BASE)
    try:
        bundle = work / "candidate.patch"
        bundle.write_bytes(patch)
        git("apply", "--index", "--whitespace=error-all", bundle, cwd=tool)
        require(git("write-tree", cwd=tool).decode().strip() == SELECTOR_TREE, "wrong selector tree")
        require(git("diff", "--cached", "--no-renames", "--name-only", BASE, cwd=tool).decode().splitlines()
                == ["scripts/benchscope/main.go", "scripts/benchscope/main_test.go", "scripts/benchscope/module.go"],
                "wrong selector patch paths")
        tests = scope_tests(tool)
        old, new = work / "old", work / "new"
        for source, binary in ((base, old), (tool, new)):
            call("go", "build", "-o", binary, "./scripts/benchscope", cwd=source)
        for arm in (base, head):
            call("sh", ROOT / "scripts/setup-modules.sh", arm)
        roots = {"base": base, "head": head}
        require((base/"go.work").read_bytes() == (head/"go.work").read_bytes(), "different generated workspaces")
        proof = workspace_check(roots, ("mod", "graph"), "graph")
        require(all(info["before"] == info["after"] for info in proof["workspaceMetadata"].values()),
                "go mod graph changed source metadata")
        package_file, changed_file, ordinary_file = (work / name for name in ("packages", "changed", "ordinary"))
        package_file.write_bytes(plan)
        changed_file.write_bytes(changed)
        ordinary_file.write_bytes(b"".join(line for line in changed.splitlines(keepends=True) if line != b"go.mod\n"))
        full = call(old, base, head, changed_file, package_file)
        affected = call(new, base, head, changed_file, package_file)
        closure = call(new, base, head, ordinary_file, package_file)
        require(full == plan and affected == closure == WANTED_SCOPE, "exact unaffected or production scope changed")
        for name, raw in (("old-scope.txt", full), ("new-scope.txt", affected), ("ordinary-closure.txt", closure)):
            (OUT / name).write_bytes(raw)
        # Run the potentially writing command last in the disposable source archives.
        selected = workspace_check(roots, ("list", "-mod=readonly", "-m", "all"), "selected")
        return {"moduleGraph": proof, "selectedModules": selected, "namedTestsPassed": tests,
                "oldPackageCount": len(full.splitlines()), "newPackages": affected.decode().splitlines(),
                "newScopeMatchesOriginalProductionClosure": True}
    finally:
        git("worktree", "remove", "--force", tool)


def main():
    go = authenticate()
    plan, changed = official_plan()
    with TemporaryDirectory(dir=OUT.parent, prefix="benchscope-indirect-") as folder:
        work = Path(folder)
        repository = work / "products"
        patch = authenticate_products(changed, repository)
        report = replay(work, repository, work/"base", work/"tested-merge", work/"selector", plan, changed, patch)
    save("receipt.json", {"run": int(os.environ["GITHUB_RUN_ID"]), "workflow": os.environ["GITHUB_SHA"],
                          "go": go, "base": BASE, "baseTree": BASE_TREE, "testedMerge": MERGE, "prHead": PR_HEAD,
                          "prHeadAndMergeTree": PRODUCT_TREE, "selectorTree": SELECTOR_TREE,
                          "selectorPatchSHA256": PATCH_SHA, "evidenceScope": "benchmark planning only", **report})


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise
