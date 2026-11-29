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
WORKFLOW_PARENT = "b5be2c90fd9b6cca530608cd61bfe316850e2fbe"
WORKFLOW_PARENT_TREE = "e0058213a887f1934dc99d840da4713622efd02f"
BRANCH = "refs/heads/diagnostics/pr158-prepared-publication"
ANCESTOR = "92d5aa60af9924978a7a917dc8be02c5b7df8679"
ANCESTOR_TREE = "658ba5b1e778c8a091cef4042ed86c33e27c0041"
MAIN = "65ee0850c817c2b50f41c6f955c8b2d63aec7360"
MAIN_TREE = "a9c4cc4793e0167763b7f268a9ffcadcae49a9a6"
HEAD = "fdffbc8dcf74692c30b6598f6ce1fad545017b8d"
HEAD_TREE = "fc77e9d93c4a335d87af8dd887095d4b6b6f19dd"
FORWARD_TREE = "ad89b95fe139ec6450e4f16bfa0f3e0176ce46fd"
TREES = {"A": "db63e9968b1481586efcfc10ef362fd8f5593300", "H": "94a4910856a77e8de73f5c909c3fe910825a3263"}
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


SLOTS = range(1, 5)
PREVIOUS_MAIN = "202058432ac56a93309d00ea00870ac820ab90d4"
PREVIOUS_FORWARD = "3ba98cdd13a2fd0959f502a848c29cb894aa7b69"
SCANNER_FILES = {
    "pkg/lux/pg/scan_value.go": ("55714f60ece08db3e7c8a60a5381bb03eb25a47a", "0942fdb3ba623a245757ae1fe94b2e3748536f03"),
    "pkg/lux/pg/scan_value_test.go": ("b2faed830201da6ff33cb6af8399c3125d350a98", "aad5f611bc30b8a35669d41e3fa86f8e8cae568a"),
}


def route(native=False, require_match=True):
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
            f"M\t.github/workflows/diagnose-pr158-prepared-publication.yml\nM\t{prefix}/{Path(__file__).name}", "unexpected diagnostic paths")
    for path in allowed | {f"{prefix}/{name}" for name in ("run.py", "manifest.json", "prepared_lookup.py",
                         "prepared_lookup_fixture.py", "prepared-lookup.go.txt")}:
        require((ROOT / path).read_bytes() == run("git", "-C", ROOT, "show", f"HEAD:{path}"), f"checkout differs: {path}")
    require(run("uname", "-sm").strip() == b"Linux x86_64", "wrong hosted OS or architecture")
    stamp = {"head": os.environ["GITHUB_SHA"], "run": os.environ["GITHUB_RUN_ID"],
             "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    if native:
        stamp.update(slot=int(os.environ["SLOT"]), cpu=t["cpu_model"](Path("/proc/cpuinfo").read_text()),
                     bootID=Path("/proc/sys/kernel/random/boot_id").read_text().strip())
    if native:
        require(stamp["slot"] in SLOTS, "unexpected native slot")
        stamp["matched"] = stamp["cpu"] == old["CPU"]
    OUT.mkdir(parents=True, exist_ok=True)
    evidence = OUT / "route.json"
    if evidence.exists():
        require(json.loads(evidence.read_bytes()) == stamp, "host or diagnostic identity changed")
    else:
        save(evidence, stamp)
    if native and require_match:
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
        scanner_proof = verify_scanner_scope(lane, forward)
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
                  "patchSHA256": PATCH_SHA, "fixtureSHA256": DIRECT_SHA, "compileProfileSHA256": PROFILE_SHA,
                  "scannerScope": scanner_proof}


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
    direct_targets = old["confirmation_targets"](tools, scope)
    save(scope/"status.json", fixture | {"groupTargets": direct_targets})
    dependencies = {}
    for role in ("A", "H"):
        text = (scope/role/"pkg-lux-schema.dependencies.tsv").read_text()
        require("github.com/light-speak/luxo/pkg/lux/pg" not in text, "scanner entered the schema dependency closure")
        dependencies[role] = sha(text.encode())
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
    app_targets = old["confirmation_targets"](tools, scope)
    save(scope/"status.json", app | {"groupTargets": app_targets})
    require(route(True) == stamp, "runner identity changed")
    return {"host": stamp, "toolchain": dict(zip(t["FIELDS"], values)), "goSHA256": t["file_sha"](Path(go)),
            "direct": fixture, "directGroupTargets": direct_targets, "ordinary": app, "ordinaryGroupTargets": app_targets,
            "schemaDependencySHA256": dependencies, "ordinaryScope": "prepared Int fields, missing and model precedence, JSONToBinary"}


def main(options):
    mode, = options
    if mode == "summary":
        summarize()
        return
    require(mode in {"probe", "native", "quality-A", "quality-H"}, "unexpected verification mode")
    native_mode = mode in {"probe", "native"}
    stamp = route(native_mode, mode != "probe")
    if mode == "probe":
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
            print("matched=" + str(stamp["matched"]).lower(), file=output)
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
    if native_mode:
        require(native_passed(result), "release direct or application groups did not pass the original gate")


def verify_scanner_scope(repo, forward):
    previous = git(repo, "merge-tree", "--write-tree", f"--merge-base={ANCESTOR}", HEAD, PREVIOUS_MAIN)
    require(previous == PREVIOUS_FORWARD, "previous product projection changed")
    expected = sorted(SCANNER_FILES)
    for before, after in ((PREVIOUS_MAIN, MAIN), (PREVIOUS_FORWARD, forward)):
        require(git(repo, "diff", "--name-only", before, after).splitlines() == expected,
                "new main changed outside the two scanner files")
    for path, (before, after) in SCANNER_FILES.items():
        for ref, value in ((PREVIOUS_MAIN, before), (PREVIOUS_FORWARD, before), (MAIN, after), (forward, after)):
            require(git(repo, "rev-parse", f"{ref}:{path}") == value, "scanner overlap resolution changed")
    return {"previousMain": PREVIOUS_MAIN, "previousForward": PREVIOUS_FORWARD,
            "changedFiles": expected, "blobs": SCANNER_FILES, "schemaDependencyUnaffected": True}


def native_passed(result):
    return all(not any(result[name]["gates"].values()) and not result[name]["confirmed"] and
               result[name + "GroupTargets"] == [[], []] for name in ("direct", "ordinary"))


def verify_native_archive(archive, row):
    result = json.loads(archive.read("status.json"))
    binding = json.loads(archive.read("binding.json"))
    require(result["host"] == row and result["privateScratchRemoved"] and result["strictReleaseGateStillRequired"] and
            binding["main"] == MAIN and binding["mainTree"] == MAIN_TREE and binding["head"] == HEAD and
            binding["testedTrees"] == TREES and binding["forwardTree"] == FORWARD_TREE and
            binding["fixtureSHA256"] == DIRECT_SHA and binding["compileProfileSHA256"] == PROFILE_SHA,
            "wrong complete native binding")
    require(sha(archive.read("compile-profile.txt")) == PROFILE_SHA, "native compile profile differs")
    scanner = {"previousMain": PREVIOUS_MAIN, "previousForward": PREVIOUS_FORWARD,
               "changedFiles": sorted(SCANNER_FILES), "blobs": SCANNER_FILES, "schemaDependencyUnaffected": True}
    require(binding["scannerScope"] == json.loads(json.dumps(scanner)), "scanner source scope differs")
    for role in ("A", "H"):
        dependency = archive.read(f"direct/{role}/pkg-lux-schema.dependencies.tsv")
        require(b"github.com/light-speak/luxo/pkg/lux/pg" not in dependency and
                sha(dependency) == result["schemaDependencySHA256"][role], "native dependency scope differs")
    runtime = t["runtime"](old["CPU"])
    for name, case in (("direct", old["CASE"]), ("ordinary", dict(old["CASE"], timed=p["NAMES"]))):
        folder = "direct" if name == "direct" else "application"
        t["validate_results"](case, result[name])
        for key, code in result[name]["gates"].items():
            log = archive.read(f"{folder}/{key}.gate.txt").decode()
            require(code == 0 and "performance gate passed:" in log or
                    code == 1 and runtime.rejected_gate(log, key.split("-")[0]), "native gate log differs")
        targets = [archive.read(f"{folder}/group-{group}-targets.tsv").decode().splitlines() for group in (1, 2)]
        require(targets == result[name + "GroupTargets"], "native group targets differ")
        partial = json.loads(archive.read(folder + "/status.json"))
        require(partial == result[name] | {"groupTargets": result[name + "GroupTargets"]}, "scope status differs")
        rows = ["process\tblock\tpair\tcomparison\tside\tarm"]
        count = 0
        for block, pair, comparison, sides in runtime.schedule():
            for side in sides:
                count += 1
                rows.append(f"{count}\t{block}\t{pair}\t{comparison}\t{('left', 'right')[side]}\t{comparison[side]}")
        require(archive.read(folder + "/order.tsv").decode().splitlines() == rows, "native scope order differs")
        for comparison in ("AA", "HH", "AH"):
            for group in (1, 2):
                for side in ("left", "right"):
                    raw = archive.read(f"{folder}/{comparison}-{group}.{side}.raw")
                    runtime.inventory(raw, case["timed"], old["CPU"], old["PACKAGE"], repeats=10)
    return result


def summarize():
    route(False)
    run_id, attempt = os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]
    docs = json.loads(run("gh", "api", f"repos/light-speak/luxo/actions/runs/{run_id}/artifacts?per_page=100"))["artifacts"]
    records = []
    for slot in SLOTS:
        name = f"pr158-prepared-qualification-native-{run_id}-{attempt}-{slot}"
        selected = [item for item in docs if item["name"] == name and not item["expired"]]
        require(len(selected) == 1, "missing native slot artifact")
        meta = selected[0]
        data = run("gh", "api", f"repos/light-speak/luxo/actions/artifacts/{meta['id']}/zip")
        require(meta["workflow_run"]["head_sha"] == os.environ["GITHUB_SHA"] and
                meta["workflow_run"]["id"] == int(run_id) and meta["workflow_run"]["repository_id"] == 1199679598 and
                len(data) == meta["size_in_bytes"] and meta["digest"] == "sha256:" + sha(data), "native artifact binding differs")
        with ZipFile(io.BytesIO(data)) as archive:
            require(archive.testzip() is None and len(archive.namelist()) == len(set(archive.namelist())), "invalid native ZIP")
            row = json.loads(archive.read("route.json"))
            require((row["head"], row["run"], row["attempt"], row["slot"]) ==
                    (os.environ["GITHUB_SHA"], run_id, attempt, slot) and row["matched"] == (row["cpu"] == old["CPU"]),
                    "native route identity differs")
            record = {"route": row, "artifact": meta["id"], "sha256": sha(data)}
            if row["matched"]:
                record["result"] = verify_native_archive(archive, row)
                record["passed"] = native_passed(record["result"])
            else:
                require(archive.namelist() == ["route.json"], "unmatched CPU generated measurement")
            records.append(record)
    require(len({record["route"]["bootID"] for record in records}) == len(SLOTS), "duplicate native boot")
    matched = [record for record in records if record["route"]["matched"]]
    failed = [record["route"]["slot"] for record in matched if not record["passed"]]
    save(OUT/"summary.json", {"slots": records, "matched": len(matched), "failed": failed,
                              "main": MAIN, "testedTrees": TREES, "strictReleaseGateStillRequired": True})
    require(matched and not failed, "native CPU missing or unchanged original gates failed")


if __name__ == "__main__":
    main(sys.argv[1:])
