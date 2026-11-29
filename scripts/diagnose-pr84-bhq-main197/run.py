"""Compare the #84 Boolean decoder candidate against the original native B and H."""
from base64 import b64decode
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from hashlib import sha256
from zipfile import ZipFile

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / ".tmp/pr84-bhq-main197-evidence"
CHECKOUT = ROOT / ".tmp/pr84-bhq-main197-inputs"
HARNESS = ROOT / ".tmp/pr84-bhq-main197-harness/scripts/diagnose-pr83-amd"
REF = "refs/heads/diagnostics/pr84-boolean-array-main197"
CONFIG = json.loads((INPUT / "manifest.json").read_bytes())
MANIFEST_SHA = "f401ee576c58e53e417ae211fdfcc2650c91d8000d2d03b37130d6325e3e3756"
CANDIDATE = INPUT / "boolean-array.patch.b64"
PATHS = ["M\t.github/workflows/diagnose-pr84-bhq-main197.yml",
         "A\tscripts/diagnose-pr84-bhq-main197/boolean-array.patch.b64",
         "M\tscripts/diagnose-pr84-bhq-main197/manifest.json",
         "M\tscripts/diagnose-pr84-bhq-main197/run.py",
         "D\tscripts/diagnose-pr84-bhq-main197/test-split.patch.b64"]


def require(ok, problem):
    if not ok:
        raise RuntimeError(problem)


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(repo, *args):
    return call("git", "--no-replace-objects", "-C", repo, *args).decode().strip()


def save(path, value):
    with path.open("x") as stream:
        json.dump(value, stream, indent=2, sort_keys=True)
        stream.write("\n")


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def select(names):
    return "|".join("/".join("^" + re.escape(part) + "$" for part in name.removesuffix("-2").split("/"))
                    for name in sorted(names))


def candidate_patch():
    data = b64decode(b"".join(CANDIDATE.read_bytes().split()), validate=True)
    require(sha256(data).hexdigest() == CONFIG["C"]["patchSHA256"], "changed Boolean candidate patch")
    return data


def check_config():
    require(digest(INPUT / "manifest.json") == MANIFEST_SHA, "changed manifest")
    candidate_patch()
    names = {name for case in CONFIG["cases"].values() for name in case["inventory"]}
    collection = CONFIG["cases"]["collections"]
    booleans = {f"BenchmarkBinaryListPayload/Boolean/count={count}/version={version}-2"
                for count in (0, 1, 128) for version in (0, 1)}
    require(len(names) == 80 and CONFIG["routes"] == {CONFIG["required_cpu"]: ["collections", "decoder"]},
            "lost complete original collection or decoder root")
    require({name for name in collection["timed"] if "/Boolean/" in name} == booleans and
            len(collection["timed"]) == 13 and len(collection["original_timed"]) == 7 and
            set(collection["original_timed"]) <= set(collection["timed"]), "lost a Boolean or control leaf")
    tests = CONFIG["C"]["tests"]
    require(len(tests) == len(set(tests)) == 5 and all(re.fullmatch(r"Test\w+", name) for name in tests),
            "lost default-entry Boolean regression tests")
    for case in CONFIG["cases"].values():
        require(len(case["timed"]) == len(set(case["timed"])) and
                set(case["timed"]) <= set(case["inventory"]) and
                all(name.removesuffix("-2").split("/")[0] in case["roots"] for name in case["inventory"]),
                "invalid selector or root")
        require(case["profile"] == ("default" if case["package"] == "pkg/lux/pg" else "api-non-identity"),
                "original compile profile changed")
    selected = {"github.com/light-speak/luxo/" + case["package"] + "/" + name.removeprefix("Benchmark")
                for case in CONFIG["cases"].values() for name in case["timed"]}
    require(len(CONFIG["original_red_leaves"]) == 2 and
            all(row["leaf"] in selected for row in CONFIG["original_red_leaves"]), "lost original failure")
    for row in CONFIG["original_red_leaves"]:
        routed = {"github.com/light-speak/luxo/" + CONFIG["cases"][key]["package"] + "/" + name.removeprefix("Benchmark")
                  for key in CONFIG["routes"].get(row["cpu"], []) for name in CONFIG["cases"][key]["timed"]}
        require(row["leaf"] in routed, "original failure routed to another CPU")
    return {"inventory_leaves": 80, "timed_collection_leaves": 13, "boolean_leaves": 6, "original_red_leaves": 2}


def check_original_case(archive, case):
    inventory = json.loads(archive.read("benchmark-expected.json"))["Base"]
    names = [row["Name"] for row in inventory if row["Package"] == case["package"] and
             row["Name"].removesuffix("-2").split("/")[0] in case["roots"]]
    require(sorted(names) == sorted(case["inventory"]), "original root inventory changed")
    if not case.get("guard_only"):
        original = case.get("original_timed", case["timed"])
        lines = archive.read("benchmark-confirmation-targets.tsv").decode().splitlines()
        require(lines == [case["package"] + "\t" + name for name in original],
                "lost or altered original confirmation companion")
        batch = case["package"] + "\t" + case["profile"] + "\t" + select(original)
        require(archive.read("benchmark-confirmation-batch.tsv").decode().splitlines() == [batch],
                "original selector or compile profile changed")


def bind_diagnostic():
    active = git(ROOT, "rev-parse", "HEAD")
    require(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == REF and
            os.environ.get("GITHUB_SHA") == active, "unexpected diagnostic event")
    require(git(ROOT, "show", "-s", "--format=%P", active) == CONFIG["parent"] and
            git(ROOT, "diff", "--name-status", CONFIG["parent"], active).splitlines() ==
            PATHS, "unexpected diagnostic parent or paths")
    return active


def route():
    active = bind_diagnostic()
    slot = int(os.environ["SLOT"])
    require(slot in CONFIG["slots"] and os.environ.get("RUNNER_KIND") == "github-hosted", "unexpected witness slot")
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    require(len(models) == 1, "mixed or unknown CPU models")
    cpu = models.pop()
    cases = CONFIG["routes"].get(cpu, [])
    if cases:
        require(call("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                call("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "unexpected native host")
    row = {"slot": slot, "cpu": cpu, "cases": cases, "diagnostic": active,
           "boot_id": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
           "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    OUT.mkdir(parents=True, exist_ok=True)
    if (OUT / "route.json").exists():
        require(json.loads((OUT / "route.json").read_bytes()) == row, "route changed after probe")
    else:
        save(OUT / "route.json", row)
    return row


def authenticated_originals():
    metadata = json.loads(call("gh", "api", "repos/light-speak/luxo/actions/runs/46198652699"))
    require(metadata["head_sha"] == CONFIG["H"]["commit"] and metadata["run_attempt"] == 1 and
            metadata["status"] == "completed" and metadata["conclusion"] == "failure" and
            metadata["actor"]["login"] == "light-speak", "wrong original strict run")
    save(OUT / "original-run.json", {key: metadata[key] for key in
         ("id", "head_sha", "run_attempt", "status", "conclusion", "actor")})
    for expected in CONFIG["original_artifacts"]:
        endpoint = "repos/light-speak/luxo/actions/artifacts/" + str(expected["id"])
        meta = json.loads(call("gh", "api", endpoint))
        require(not meta["expired"] and all(meta[key] == expected[key] for key in
                ("id", "name", "digest", "size_in_bytes")) and
                meta["workflow_run"]["id"] == expected["run"] and
                meta["workflow_run"]["head_sha"] == CONFIG["H"]["commit"], "wrong original artifact")
        path = OUT / (str(expected["id"]) + ".zip")
        path.write_bytes(call("gh", "api", endpoint + "/zip"))
        require(path.stat().st_size == expected["size_in_bytes"] and
                "sha256:" + digest(path) == expected["digest"], "original artifact digest mismatch")
        with ZipFile(path) as archive:
            require(archive.testzip() is None, "original CRC failure")
            revisions = archive.read("benchmark-revisions.txt").decode()
            require(CONFIG["B"]["commit"] in revisions and CONFIG["H"]["commit"] in revisions,
                    "original source binding changed")
            for case in CONFIG["cases"].values():
                if case["original_artifact"] == expected["id"]:
                    check_original_case(archive, case)
        save(OUT / (str(expected["id"]) + ".json"), meta)


def runtime_for(cpu):
    require(git(HARNESS, "rev-parse", "HEAD") == CONFIG["harness_revision"], "wrong witness checkout")
    for name, expected in CONFIG["harness_sha256"].items():
        require(digest(HARNESS / name) == expected, "changed witness " + name)
    spec = importlib.util.spec_from_file_location("original_native_witness", HARNESS / "run.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    module.OUT = OUT
    module.CONFIG = {**CONFIG, "cpu": cpu}
    return module


def archive_source(repo, tree, target):
    target.mkdir()
    with tarfile.open(fileobj=io.BytesIO(call("git", "--no-replace-objects", "-C", repo, "archive", tree))) as archive:
        archive.extractall(target, filter="data")


def candidate_tree(repo, work, head):
    env = dict(os.environ, GIT_INDEX_FILE=str(work / "boolean-array.index"))
    patch = work / "boolean-array.patch"
    patch.write_bytes(candidate_patch())
    for command in (("read-tree", head), ("apply", "--cached", "--check", "--binary", patch),
                    ("apply", "--cached", "--binary", patch)):
        call("git", "--no-replace-objects", "-C", repo, *command, env=env)
    tree = call("git", "--no-replace-objects", "-C", repo, "write-tree", env=env).decode().strip()
    require(tree == CONFIG["C"]["tree"] and
            git(repo, "diff", "--no-renames", "--name-status", head, tree).splitlines() == CONFIG["C"]["changes"],
            "wrong Boolean candidate tree or scope")
    return tree


def sources(go, work):
    arms = {}
    for role in ("B", "H"):
        original = CHECKOUT / role
        require(git(original, "rev-parse", "HEAD") == CONFIG[role]["commit"] and
                git(original, "rev-parse", "HEAD^{tree}") == CONFIG[role]["tree"] and
                not git(original, "status", "--porcelain"), "changed input " + role)
        require(not any(Path(name).name == ".gitattributes" for name in
                        git(original, "ls-tree", "-r", "--name-only", "HEAD").splitlines()),
                "archive attributes changed source materialization")
        arms[role] = work / role
        archive_source(original, "HEAD", arms[role])
    require(git(CHECKOUT / "H", "diff", "--name-status", CONFIG["B"]["commit"], "HEAD").splitlines() ==
            ["M\tpkg/lux/api/trace.go", "M\tpkg/lux/api/trace_encoding_test.go"], "unexpected product scope")
    require(git(CHECKOUT / "H", "show", "-s", "--format=%P", "HEAD").split() ==
            [row["sha"] for row in CONFIG["H"]["parents"]], "unexpected head merge provenance")
    arms["C"] = work / "C"
    archive_source(CHECKOUT / "H", candidate_tree(CHECKOUT / "H", work, CONFIG["H"]["commit"]), arms["C"])
    for role, source in arms.items():
        for item in CONFIG["unchanged_sources"]:
            require(digest(source / item["path"]) == item["sha256_both"], "changed timed source")
        require(digest(source / "pkg/lux/api/trace_encoding_test.go") ==
                CONFIG["B" if role == "B" else "H"]["trace_test_sha256"],
                "wrong trace test background")
        if role == "C":
            for path, expected in CONFIG["C"]["sources"].items():
                require(digest(source / path) == expected, "changed Boolean candidate source")
        else:
            require(digest(source / "pkg/lux/api/binary.go") == CONFIG["C"]["priorBinarySHA256"],
                    "changed unchanged Boolean decoder input")
        (source / ".tmp").mkdir()
        call("sh", source / "scripts/setup-modules.sh", source, cwd=source)
    require(len({(source / "go.work").read_bytes() for source in arms.values()}) == 1, "workspace differs")
    fields = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN")
    actual = call(go, "env", *fields)
    require(actual == b"go1.27.1\nlinux\namd64\nlinux\namd64\nv1\n1\n\nlocal\n", "wrong Go or flags")
    save(OUT / "binding.json", {"config": CONFIG, "Go": dict(zip(fields, actual.decode().splitlines())),
         "go_sha256": digest(Path(go)), "boot_id": Path("/proc/sys/kernel/random/boot_id").read_text().strip()})
    return arms


def compile_case(runtime, go, tools, source, role, case, work, evidence):
    evidence.mkdir(parents=True)
    binary_root = work / (evidence.parent.name + "-" + case["package"].replace("/", "-") + "-" + case["profile"] + "-" + role)
    binary_root.mkdir()
    environment = dict(os.environ, PATH=str(work / "wrapper") + os.pathsep + os.environ["PATH"],
                       GOWORK=str(source / "go.work"), LUXO_WITNESS_REAL_GO=go,
                       LUXO_WITNESS_PROFILE_LOG=str(evidence))
    command = "compile-performance-baseline" if role == "B" else "compile-performance"
    call(tools / "benchrun", command, source, binary_root, case["package"], case["profile"], env=environment)
    stem = case["package"].replace("/", "-")
    if case["profile"] != "default":
        stem += "-" + case["profile"]
    binary = binary_root / (stem + ".test")
    expected = {} if case["profile"] == "default" else {case["package"] + "/" + name: "" for name in
        ("identity_reader_bench_test.go", "identity_reader_fuzz_test.go", "identity_reader_test.go", "identity_value_test.go")}
    runtime.assert_overlay(evidence, stem, expected)
    raw = runtime.sample(binary, source, case["package"], "^(" + "|".join(case["roots"]) + ")$", "1x")
    runtime.inventory(raw, case["inventory"], runtime.CONFIG["cpu"], case["package"], one_iteration=True)
    (evidence / "full-inventory.raw").write_bytes(raw)
    runtime.inspect_binary(go, binary, evidence, case["hot"], work)
    return binary


COMPARISONS = {"BH": ("B", "H"), "BC": ("B", "C"), "HC": ("H", "C")}


def plan_case(tools, case, path):
    path.mkdir()
    leaves = [{"Package": case["package"], "Name": name} for name in case["timed"]]
    expected = path / "expected.json"
    save(expected, {"Base": leaves, "Head": leaves})
    targets, batch, checked = (path / name for name in ("targets.tsv", "batch.tsv", "confirmation.json"))
    targets.write_text("".join(case["package"] + "\t" + name + "\n" for name in case["timed"]))
    call(tools / "benchplan", "--confirmation-plan", expected, targets, batch, checked)
    call(tools / "benchplan", "--verify-profile-batch", "confirmation", checked, batch)
    require(batch.read_text().splitlines() == [case["package"] + "\t" + case["profile"] + "\t" + select(case["timed"])],
            "wrong timed profile")
    return expected


def sample_order(schedule):
    labels = tuple(COMPARISONS)
    for block, index, comparison, matching in schedule:
        for label in labels if (block + index) % 2 == 0 else labels[::-1]:
            for side in matching:
                role = COMPARISONS[label][0 if comparison[side] == "A" else 1]
                yield block, index, comparison, label, ("left", "right")[side], role


def measure_cases(runtime, case, arms, binaries, directory):
    counts = dict.fromkeys(COMPARISONS, 0)
    with (directory / "order.tsv").open("x", buffering=1) as log:
        log.write("process\tblock\tpair\tcomparison\tcontrast\tside\tactual_arm\n")
        for number, row in enumerate(sample_order(runtime.schedule()), 1):
            block, index, comparison, label, side, role = row
            log.write("\t".join(map(str, (number, *row))) + "\n")
            raw = runtime.sample(binaries[role], arms[role], case["package"], select(case["timed"]), "200ms")
            runtime.inventory(raw, case["timed"], runtime.CONFIG["cpu"], case["package"])
            with (directory / label / f"{comparison}-{block}.{side}.raw").open("ab") as stream:
                stream.write(raw)
            counts[label] += 1
    require(all(count == 120 for count in counts.values()), "missing native samples")


def case_result(runtime, go, tools, arms, key, work):
    case = CONFIG["cases"][key]
    directory = OUT / key
    directory.mkdir()
    binaries = {role: compile_case(runtime, go, tools, source, role, case, work, directory / role)
                for role, source in arms.items()}
    expected = {label: plan_case(tools, case, directory / label) for label in COMPARISONS}
    measure_cases(runtime, case, arms, binaries, directory)
    result = {}
    for label, (left, right) in COMPARISONS.items():
        path = directory / label
        cpu = runtime.CONFIG["cpu"]
        runtime.CONFIG = {**CONFIG, "cpu": cpu, "A": {"commit": CONFIG[left].get("commit", CONFIG[left]["tree"])}}
        approval_root = arms["H"] if label == "BH" else work / "strict-unapproved"
        gates = runtime.gate(tools, expected[label], approval_root, path, case["package"], case["timed"])
        report = (path / "AH-1.forward.gate.txt").read_text()
        result[label] = {"left": left, "right": right, "processes": 120, "gates": gates,
                         "confirmed": re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M)}
    return result


def boolean_tests(raw):
    expected = set(CONFIG["C"]["tests"])
    started, passed, package_passed = set(), set(), 0
    for line in raw.splitlines():
        event = json.loads(line)
        if event["Action"] == "build-output":
            continue
        require(event.get("Package") == "github.com/light-speak/luxo/pkg/lux/api" and
                event["Action"] not in {"fail", "skip"}, "candidate test failed, skipped or ran in another package")
        name = event.get("Test")
        if name and event["Action"] in {"run", "pass"}:
            require(name.split("/", 1)[0] in expected, "unexpected candidate test")
            if name in expected:
                states = started if event["Action"] == "run" else passed
                require(name not in states, "duplicate candidate test event")
                states.add(name)
        elif not name and event["Action"] == "pass":
            package_passed += 1
    require(started == passed == expected and package_passed == 1, "missing Boolean candidate test result")
    return sorted(passed)


def test_candidate(go, source):
    env = dict(os.environ, GOWORK=str(source / "go.work"), GOFLAGS="")
    selector = "^(" + "|".join(CONFIG["C"]["tests"]) + ")$"
    raw = OUT / "candidate-tests.jsonl"
    with raw.open("xb") as log, (OUT / "candidate-tests.stderr").open("xb") as errors:
        subprocess.run([go, "test", "-json", "-count=1", "-timeout=90s", "-run", selector, "./pkg/lux/api"],
                       cwd=source, env=env, stdout=log, stderr=errors, timeout=360, check=True)
    return boolean_tests(raw.read_bytes())


def verify_results(results):
    for key, case in results.items():
        require(set(case) == COMPARISONS.keys(), "missing comparison")
        target = CONFIG["cases"][key]
        leaves = {"github.com/light-speak/luxo/" + target["package"] + "/" + name.removeprefix("Benchmark")
                  for name in target["timed"]}
        for label, result in case.items():
            keys = {f"{pair}-{block}.{direction}" for pair in ("AA", "HH") for block in (1, 2)
                    for direction in ("forward", "reverse")} | {"AH-1.forward"}
            gates, confirmed = result["gates"], result["confirmed"]
            require((result["left"], result["right"]) == COMPARISONS[label] and
                    result["processes"] == 120 and set(gates) == keys and
                    all(type(code) is int and code in (0, 1) for code in gates.values()) and
                    bool(gates["AH-1.forward"]) == bool(confirmed) and
                    len(confirmed) == len(set(map(tuple, confirmed))) and
                    all(name in leaves and unit in {"sec/op", "B/op", "allocs/op"} for name, unit in confirmed),
                    "invalid sample/gate receipt")
            require(all(code == 0 for name, code in gates.items() if name != "AH-1.forward"),
                    "a same-binary gate remains red")
            if label == "HC":
                require(not confirmed, "the Boolean candidate regressed H")
            if label == "BC":
                prior = {tuple(row) for row in case["BH"]["confirmed"] if "/Boolean/" not in row[0]}
                require(set(map(tuple, confirmed)) <= prior,
                        "candidate red in Boolean or a previously green control")

def reproduced_original_boolean(status):
    if status["cpu"] != CONFIG["required_cpu"]:
        return False
    original = {row["leaf"] for row in CONFIG["original_red_leaves"]}
    return original <= {name for name, unit in status["results"]["collections"]["BH"]["confirmed"] if unit == "sec/op"}



def replay(host):
    authenticated_originals()
    runtime = runtime_for(host["cpu"])
    go = shutil.which("go")
    require(go, "Go not found")
    status = {**host, "state": "incomplete", "results": {}}
    try:
        with TemporaryDirectory(prefix="pr84-bhq-main197.", dir=OUT.parent) as temporary:
            work = Path(temporary)
            preparation = work / "setup-tmp"
            preparation.mkdir()
            os.environ.update(TMPDIR=str(preparation), GOTMPDIR=str(preparation))
            arms = sources(go, work)
            tools = runtime.build_tools(go, arms["H"], work)
            approval = work / "strict-unapproved/scripts/benchgate"
            approval.mkdir(parents=True)
            save(approval / "approved-costs.json", {"version": 1, "approvals": []})
            for key in host["cases"]:
                status["results"][key] = case_result(runtime, go, tools, arms, key, work)
            status["candidate_tests"] = test_candidate(go, arms["C"])
            require(json.loads((OUT / "binding.json").read_bytes())["boot_id"] == host["boot_id"],
                    "runner rebooted before measurement")
        status["state"] = "complete"
        status["private_work_removed"] = not work.exists()
    finally:
        save(OUT / "status.json", status)
    verify_results(status["results"])


def summarize():
    bind_diagnostic()
    rows = json.loads(call("gh", "api", "repos/light-speak/luxo/actions/runs/" + os.environ["GITHUB_RUN_ID"] + "/artifacts?per_page=100"))["artifacts"]
    covered, boots, statuses, authenticated = set(), set(), [], []
    for slot in CONFIG["slots"]:
        name = "pr84-boolean-array-main197-" + os.environ["GITHUB_RUN_ID"] + "-" + os.environ["GITHUB_RUN_ATTEMPT"] + "-slot-" + str(slot)
        found = [row for row in rows if row["name"] == name and not row["expired"] and
                 row["workflow_run"]["head_sha"] == os.environ["GITHUB_SHA"] and
                 row["workflow_run"]["id"] == int(os.environ["GITHUB_RUN_ID"])]
        require(len(found) == 1, "missing or duplicate authenticated slot")
        raw = call("gh", "api", "repos/light-speak/luxo/actions/artifacts/" + str(found[0]["id"]) + "/zip")
        require(len(raw) == found[0]["size_in_bytes"] and
                "sha256:" + sha256(raw).hexdigest() == found[0]["digest"], "same-run digest mismatch")
        authenticated.append({key: found[0][key] for key in ("id", "name", "digest", "size_in_bytes")})
        with ZipFile(io.BytesIO(raw)) as archive:
            names = archive.namelist()
            require(len(names) == len(set(names)) and archive.testzip() is None, "same-run CRC mismatch")
            status = json.loads(archive.read("status.json"))
            require(json.loads(archive.read("route.json")) ==
                    {name: status[name] for name in ("slot", "cpu", "cases", "diagnostic", "boot_id", "run", "attempt")},
                    "native route and status differ")
            if status["cases"]:
                binding = json.loads(archive.read("binding.json"))
                require(binding["config"] == CONFIG and binding["boot_id"] == status["boot_id"] and
                        boolean_tests(archive.read("candidate-tests.jsonl")) == status["candidate_tests"],
                        "missing native candidate test or source evidence")
        require(status["diagnostic"] == os.environ["GITHUB_SHA"] and status["run"] == os.environ["GITHUB_RUN_ID"] and
                status["attempt"] == os.environ["GITHUB_RUN_ATTEMPT"] and status["slot"] == slot and
                status["cases"] == CONFIG["routes"].get(status["cpu"], []) and
                status["boot_id"] and status["boot_id"] not in boots, "wrong same-run scope")
        boots.add(status["boot_id"])
        require(status["state"] == ("complete" if status["cases"] else "unsupported-cpu") and
                set(status["results"]) == set(status["cases"]), "incomplete route")
        if status["cases"]:
            require(status["private_work_removed"] is True, "private work not cleaned")
            covered.add(status["cpu"])
        statuses.append(status)
    report = {"authenticated_artifacts": authenticated, "authenticated_slots": statuses,
              "covered_cpu_routes": sorted(covered), "missing_cpu_routes": sorted(set(CONFIG["routes"]) - covered),
              "reproduced_original_7763_slots": [row["slot"] for row in statuses if reproduced_original_boolean(row)]}
    (ROOT / ".tmp").mkdir(exist_ok=True)
    save(ROOT / ".tmp/pr84-bhq-main197-summary.json", report)
    print(json.dumps(report, indent=2))
    require(CONFIG["required_cpu"] in covered, "missing exact required EPYC 7763 CPU route")
    for status in statuses:
        verify_results(status["results"])
    require(report["reproduced_original_7763_slots"], "no matched EPYC 7763 reproduced both original Boolean rejections")


def main():
    check_config()
    if sys.argv[1:] == ["--check"]:
        print(json.dumps(check_config(), sort_keys=True))
        return
    if sys.argv[1:] == ["--summarize"]:
        summarize()
        return
    require(sys.argv[1:] in ([], ["--probe"]), "unknown mode")
    host = route()
    if sys.argv[1:] == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
            stream.write("matched=" + str(bool(host["cases"])).lower() + "\n")
        if not host["cases"]:
            save(OUT / "status.json", {**host, "state": "unsupported-cpu", "results": {}})
        return
    require(host["cases"], "unmatched native CPU")
    replay(host)


if __name__ == "__main__":
    main()
