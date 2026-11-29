"""Qualify the exact release fixture and the current #158 application on hosted Linux."""

from base64 import b64decode
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import sys
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
old = runpy.run_path(str(HERE / "prepared_lookup_fixture.py"))
t, p, ROOT, run, require, git, sha, save = (old[key] for key in ("t", "p", "ROOT", "run", "require", "git", "sha", "save"))
PARENT = "91a56fade31ddfee4157d736a35e354bc744ff28"
WORKFLOW_PARENT = "186763184c0bff440fdf109cbc3488e5a5be6e9a"
WORKFLOW_PARENT_TREE = "bb21c4fe14a981adbea6dad058c79f0584c4d8cd"
BRANCH = "refs/heads/diagnostics/pr158-prepared-publication"
ANCESTOR = "92d5aa60af9924978a7a917dc8be02c5b7df8679"
ANCESTOR_TREE = "658ba5b1e778c8a091cef4042ed86c33e27c0041"
MAIN = "202058432ac56a93309d00ea00870ac820ab90d4"
MAIN_TREE = "d91c6d7ac6705afcde7be3e335706be9da5736ee"
HEAD = "fdffbc8dcf74692c30b6598f6ce1fad545017b8d"
HEAD_TREE = "fc77e9d93c4a335d87af8dd887095d4b6b6f19dd"
FORWARD_TREE = "3ba98cdd13a2fd0959f502a848c29cb894aa7b69"
TREES = {"A": "8b37847b41d29296b132e514168d69729b5274e2", "H": "49b4936fcc14c27e059b36ffd5d4c6c8cffda166"}
PATCH = HERE / "prepared-lookup-publication.b64"
PATCH_SHA = "cf5140f9a07755a9fbb92159987214e57e1b20b439c7d18428db7cdad7cf0204"
DIRECT_SHA = "755b1b61adfbb47336458226a854f850c03f6c90620c19f998d3b9341d5ebd7a"
PROFILE_SHA = "554ccdce7cf84f8997495d820569c3216a5efb76741aa0df0cdd7a94d65db341"
NATIVE_HISTORY = (15292410829, 46215490834, PARENT, 325062,
                  "e070ee6dcf564cf67bc2d7de845fce3bda7916ef1456faffbd8bca8d88c925c1")
ORDINARY_HISTORY = (15291337242, 46213842373, "ada8ce5df91892d3bddb43d70bea946fe666fae7", 75493,
                    "820f900fdbca71c2d84d66427d029eabc7ca7e0709556da7090b8be614f27faf")
OUT = ROOT / ".tmp/pr158-prepared-publication-report"
INPUTS = ROOT / ".tmp/pr158-prepared-publication-inputs"


def route(native=False):
    require(os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == BRANCH and
            os.environ.get("GITHUB_SHA") == git(ROOT, "rev-parse", "HEAD") and
            git(ROOT, "show", "-s", "--format=%P", "HEAD") == WORKFLOW_PARENT and
            git(ROOT, "rev-parse", f"{WORKFLOW_PARENT}^{{tree}}") == WORKFLOW_PARENT_TREE,
            "unexpected hosted event")
    prefix = HERE.relative_to(ROOT).as_posix()
    allowed = {".github/workflows/diagnose-pr158-prepared-publication.yml",
               *(f"{prefix}/{name}" for name in (Path(__file__).name, PATCH.name, "prepared_lookup_quality.sh"))}
    require(git(ROOT, "diff", "--no-renames", "--name-status", WORKFLOW_PARENT, "HEAD") ==
            f"M\t{prefix}/{Path(__file__).name}", "unexpected diagnostic paths")
    for path in allowed | {f"{prefix}/{name}" for name in ("run.py", "manifest.json", "prepared_lookup.py",
                         "prepared_lookup_fixture.py", "prepared-lookup.go.txt")}:
        require((ROOT / path).read_bytes() == run("git", "-C", ROOT, "show", f"HEAD:{path}"), f"checkout differs: {path}")
    require(run("uname", "-sm").strip() == b"Linux x86_64", "wrong hosted OS or architecture")
    stamp = {"head": os.environ["GITHUB_SHA"], "run": os.environ["GITHUB_RUN_ID"],
             "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    if native:
        stamp.update(cpu=t["cpu_model"](Path("/proc/cpuinfo").read_text()),
                     bootID=Path("/proc/sys/kernel/random/boot_id").read_text().strip())
    OUT.mkdir(parents=True, exist_ok=True)
    evidence = OUT / "route.json"
    if evidence.exists():
        require(json.loads(evidence.read_bytes()) == stamp, "host or diagnostic identity changed")
    else:
        save(evidence, stamp)
    if native:
        require(stamp["cpu"] == old["CPU"] and run("getconf", "_NPROCESSORS_ONLN").strip() == b"4" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines(),
                "original native Xeon 6975P-C host unavailable")
    return stamp


def verify_input(checkout, tree, commit=None):
    actual = git(checkout, "rev-parse", "HEAD")
    require((commit is None or actual == commit) and git(checkout, "rev-parse", "HEAD^{tree}") == tree,
            f"unexpected {checkout.name} revision or tree")
    require(git(checkout, "remote", "get-url", "origin").removesuffix(".git") == "https://github.com/light-speak/luxo" and
            git(checkout, "rev-parse", "--show-toplevel") == str(checkout) and
            not git(checkout, "status", "--porcelain"), f"unexpected {checkout.name} source")
    return actual


def verify_tree(checkout, tree):
    require(git(checkout, "write-tree") == tree and not git(checkout, "diff", "--name-only") and
            not git(checkout, "ls-files", "--others", "--exclude-standard"), "verified source changed")


def materialize(work, roles, inputs=INPUTS):
    main = verify_input(inputs/"main", MAIN_TREE, MAIN)
    verify_input(inputs/"head", HEAD_TREE, HEAD)
    verify_input(inputs/"ancestor", ANCESTOR_TREE, ANCESTOR)
    data = patch_bytes()
    require(sha(data) == PATCH_SHA, "wrong publication fixture patch")
    patch = work / "fixture.patch"
    patch.write_bytes(data)
    arms = {}
    for role in roles:
        lane = arms[role] = work / role
        run("git", "clone", "--shared", "--no-checkout", inputs/"main", lane)
        with (lane/".git/objects/info/alternates").open("a") as access:
            for name in ("head", "ancestor"):
                access.write(str(inputs/name/".git/objects") + "\n")
        git(lane, "checkout", "--detach", main)
        forward = git(lane, "merge-tree", "--write-tree", f"--merge-base={ANCESTOR}", HEAD, main)
        require(forward == FORWARD_TREE, "latest product projection changed")
        changed_tools = git(lane, "diff", "--name-only", MAIN_TREE, forward, "--",
                            "scripts/benchrun/", "scripts/benchplan/", "scripts/benchgate/", "internal/benchlayout/")
        require(all(name.endswith("_test.go") for name in changed_tools.splitlines()), "production gate tool inputs differ")
        base_tree = MAIN_TREE if role == "A" else forward
        git(lane, "read-tree", "--reset", "-u", base_tree)
        original = (lane / old["FIXTURE"]).read_bytes()
        require(sha(old["direct_fixture"](original)) == DIRECT_SHA, "direct fixture provenance differs")
        git(lane, "apply", "--index", "--whitespace=error-all", patch)
        require(git(lane, "diff", "--cached", "--name-status", base_tree) == "M\t" + old["FIXTURE"] and
                sha((lane / old["FIXTURE"]).read_bytes()) == DIRECT_SHA, "wrong fixture publication scope")
        verify_tree(lane, TREES[role])
    return arms, {"main": main, "mainTree": MAIN_TREE, "head": HEAD, "ancestor": ANCESTOR,
                  "forwardTree": FORWARD_TREE, "testedTrees": {role: TREES[role] for role in roles},
                  "patchSHA256": PATCH_SHA, "fixtureSHA256": DIRECT_SHA, "compileProfileSHA256": PROFILE_SHA}


def patch_bytes():
    return b64decode(PATCH.read_bytes().strip(), validate=True)


def historical_archive(identity):
    artifact, job_run, head, size, digest = identity
    endpoint = f"repos/light-speak/luxo/actions/artifacts/{artifact}"
    meta = json.loads(run("gh", "api", endpoint))
    data = run("gh", "api", endpoint + "/zip")
    require(meta["id"] == artifact and not meta["expired"] and meta["workflow_run"]["id"] == job_run and
            meta["workflow_run"]["head_sha"] == head and meta["workflow_run"]["repository_id"] == 1199679598 and
            len(data) == meta["size_in_bytes"] == size and meta["digest"] == "sha256:" + sha(data) == "sha256:" + digest,
            "historical archive differs")
    with ZipFile(io.BytesIO(data)) as archive:
        require(archive.testzip() is None and len(archive.namelist()) == len(set(archive.namelist())),
                "invalid historical archive")
        return {"artifact": meta, "status": json.loads(archive.read("status.json"))}


def check_history():
    fixture, application = map(historical_archive, (NATIVE_HISTORY, ORDINARY_HISTORY))
    fixtures = fixture["status"]
    old["ready"](fixtures)
    for entry in (fixtures, application["status"]):
        require(entry["binding"]["A"] == old["CONFIG"]["A"] and entry["binding"]["H"] == old["CONFIG"]["H"] and
                entry["route"]["cpu"] == old["CPU"] and entry["originalFormalGateRemains"], "different historical scope")
    require(fixtures["binding"]["directSHA256"] == {"A": DIRECT_SHA, "H": DIRECT_SHA} and
            application["status"]["ordinary"]["processes"] == 120 and
            not any(application["status"]["ordinary"]["gates"].values()), "historical controls differ")
    save(OUT / "history.json", {"stockAndDirect": fixture, "ordinaryApplication": application,
                                "appliesOnlyToHistoricalRevisions": True})


def native(work, arms):
    stamp = route(True)
    go = shutil.which("go")
    values = run(go, "env", *t["FIELDS"]).decode().splitlines()
    t["validate_compiler"](values)
    require(t["file_sha"](t["MANIFEST"]) == t["MANIFEST_SHA"] and t["file_sha"](t["CAPTURE"]) == t["CAPTURE_SHA"] and
            git(t["HARNESS"], "rev-parse", "HEAD") == "5376367706e217b18a676dfe932004a0f5419a04",
            "paired native capture inputs differ")
    check_history()
    for source in arms.values():
        run("sh", source/"scripts/setup-modules.sh", source, cwd=source)
    rt = t["runtime"](old["CPU"])
    rt.OUT = OUT
    arm_a = dict(old["CONFIG"]["A"]) | {"commit": git(arms["A"], "rev-parse", "HEAD"), "tree": TREES["A"]}
    rt.CONFIG.update({"A": arm_a, "compileProfileSHA256": PROFILE_SHA})
    tool_config = t["setup_tools"].__globals__["CONFIG"]
    tool_config.update({"A": arm_a, "profileSHA256": PROFILE_SHA})
    tools = t["setup_tools"](go, arms["H"], work, OUT)
    scope = OUT/"direct"
    scope.mkdir()
    fixture = t["stock"](rt, go, tools, arms, work, scope, old["CASE"], lambda path: old["inspect_elf"](path, "direct"))
    require(not any(fixture["gates"].values()) and not fixture["confirmed"] and
            old["confirmation_targets"](tools, scope) == [[], []], "release direct groups did not pass the original gate")
    app_elf = OUT/"application-elf"
    app_elf.mkdir()
    p["application"].__globals__["OUT"] = app_elf
    bins = p["application"](rt, go, work, arms)
    rt.sample = lambda binary, source, _pkg, _selector, duration: run(binary, old["CPU"], duration, cwd=source, timeout=45)
    case = dict(old["CASE"], timed=p["NAMES"])
    scope = OUT/"application"
    scope.mkdir()
    plan, selector = t["expected"](tools, scope, case)
    count = rt.measure(arms, bins, case["package"], selector, case["timed"], scope)
    app = t["qualification"](rt, tools, arms["H"], scope, plan, case, count)
    require(not any(app["gates"].values()) and not app["confirmed"] and old["confirmation_targets"](tools, scope) == [[], []],
            "release ordinary application groups did not pass the original gate")
    require(route(True) == stamp, "runner identity changed")
    return {"host": stamp, "toolchain": dict(zip(t["FIELDS"], values)), "goSHA256": t["file_sha"](Path(go)),
            "direct": fixture, "ordinary": app, "ordinaryScope": "prepared Int fields, missing and model precedence, JSONToBinary"}


def main(options):
    mode, = options
    require(mode in {"probe", "native", "quality-A", "quality-H"}, "unexpected verification mode")
    native_mode = mode in {"probe", "native"}
    route(native_mode)
    if mode == "probe":
        return
    roles = ("A", "H") if native_mode else (mode[-1],)
    with TemporaryDirectory(prefix="pr158-prepared-qualification-", dir=OUT.parent) as temporary:
        work = Path(temporary)
        arms, binding = materialize(work, roles)
        save(OUT/"binding.json", binding)
        if native_mode:
            result = native(work, arms)
        else:
            role, = roles
            run("bash", HERE/"prepared_lookup_quality.sh", arms[role], work, OUT, role, timeout=6300)
            result = {"verifiedGoTree": TREES[role]}
        for role, source in arms.items():
            verify_tree(source, TREES[role])
    require(not work.exists(), "private scratch remains")
    save(OUT/"status.json", result | {"privateScratchRemoved": True, "strictReleaseGateStillRequired": True})


if __name__ == "__main__":
    main(sys.argv[1:])
