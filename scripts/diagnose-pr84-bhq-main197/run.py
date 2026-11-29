"""Attribute the frozen Decimal result while retaining the Boolean and original gates."""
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
REF = "refs/heads/diagnostics/pr84-decimal-freeze-main199"
CONFIG = json.loads((INPUT / "manifest.json").read_bytes())
CONFIG["cases"]["direct"] = dict(CONFIG["cases"]["collections"], guard_only=True)
MANIFEST_SHA = "dd18f208a6b89b10409f0acadfa0319bf5de670c9c8bdf95b4ae05964506bb46"
CANDIDATE = INPUT / "boolean-array.patch.b64"
PATHS = ["M\t.github/workflows/diagnose-pr84-bhq-main197.yml",
         "M\tscripts/diagnose-pr84-bhq-main197/manifest.json",
         "M\tscripts/diagnose-pr84-bhq-main197/run.py"]
ARTIFACT_PREFIX = "pr84-decimal-freeze-main199-"
LEGACY_DECIMAL = "github.com/light-speak/luxo/pkg/lux/api/BinaryListPayload/Decimal/count=1/version=0-2"
INDENT = "\t" * 5
STOCK_LOOP = (
    "b.ReportAllocs()",
    "for b.Loop() {",
    "\tpayloadListValue, _, payloadListError = read(data, 0, meta)",
    "}",
)
DIRECT_LOOP = (
    "b.ReportAllocs()",
    "if version == 0 {",
    "\tfor b.Loop() {",
    "\t\tpayloadListValue, _, payloadListError = readBinaryListParamBeforePayload(data, 0, meta)",
    "\t}",
    "\treturn",
    "}",
    "for b.Loop() {",
    "\tpayloadListValue, _, payloadListError = readBinaryListParam(data, 0, meta)",
    "}",
)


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
    require(sha256(data).hexdigest() == CONFIG["P"]["patchSHA256"], "changed Boolean candidate patch")
    return data


def check_config():
    require(digest(INPUT / "manifest.json") == MANIFEST_SHA, "changed manifest")
    candidate_patch()
    names = {name for case in CONFIG["cases"].values() for name in case["inventory"]}
    collection = CONFIG["cases"]["collections"]
    booleans = {f"BenchmarkBinaryListPayload/Boolean/count={count}/version={version}-2"
                for count in (0, 1, 128) for version in (0, 1)}
    require(len(names) == 80 and CONFIG["routes"] == {CONFIG["required_cpu"]: ["collections", "decoder", "direct"]},
            "lost complete original collection or decoder root")
    require({name for name in collection["timed"] if "/Boolean/" in name} == booleans and
            len(collection["timed"]) == 18 and len(collection["original_timed"]) == 7 and
            set(collection["original_timed"]) <= set(collection["timed"]), "lost a Boolean or control leaf")
    decimal = {f"BenchmarkBinaryListPayload/Decimal/count={count}/version={version}-2"
               for count in (0, 1, 128) for version in (0, 1)}
    require(decimal <= set(collection["timed"]), "lost a production or frozen Decimal leaf")
    hot_cache = {"BenchmarkCacheResponseIntegrity/int/hit=true-2",
                 "BenchmarkCacheResponseIntegrity/void/hit=true-2"}
    require(hot_cache <= set(collection["timed"]) and CONFIG["historical"]["isolatedDoesNotClearPriorGates"],
            "lost strict cache controls or historical scope")
    tests = CONFIG["P"]["tests"]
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
    return {"inventory_leaves": 80, "timed_collection_leaves": 18, "decimal_leaves": 6,
            "boolean_leaves": 6, "original_red_leaves": 2}


def projected_fixture(raw):
    spec = CONFIG["direct_fixture"]
    require(sha256(raw).hexdigest() == spec["stockSHA256"], "wrong original collection fixture")
    stock, direct = ("".join(INDENT + line + "\n" for line in lines).encode()
                     for lines in (STOCK_LOOP, DIRECT_LOOP))
    require(raw.count(stock) == 1, "wrong original timed collection loop")
    candidate = raw.replace(stock, direct, 1)
    require(sha256(candidate).hexdigest() == spec["directSHA256"], "wrong direct collection projection")
    return candidate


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
    metadata = json.loads(call("gh", "api", "repos/light-speak/luxo/actions/runs/" + str(CONFIG["historical"]["failedStrictRun"])))
    require(metadata["head_sha"] == CONFIG["historical"]["H"]["commit"] and metadata["run_attempt"] == 1 and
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
                meta["workflow_run"]["head_sha"] == CONFIG["historical"]["H"]["commit"], "wrong original artifact")
        path = OUT / (str(expected["id"]) + ".zip")
        path.write_bytes(call("gh", "api", endpoint + "/zip"))
        require(path.stat().st_size == expected["size_in_bytes"] and
                "sha256:" + digest(path) == expected["digest"], "original artifact digest mismatch")
        with ZipFile(path) as archive:
            require(archive.testzip() is None, "original CRC failure")
            revisions = archive.read("benchmark-revisions.txt").decode()
            require(CONFIG["historical"]["B"]["commit"] in revisions and CONFIG["historical"]["H"]["commit"] in revisions,
                    "original source binding changed")
            for case in CONFIG["cases"].values():
                if case["original_artifact"] == expected["id"]:
                    check_original_case(archive, case)
        save(OUT / (str(expected["id"]) + ".json"), meta)
    authenticate_standalone()


def authenticate_standalone():
    expected = CONFIG["standalone_reference"]
    endpoint = "repos/light-speak/luxo/actions/artifacts/" + str(expected["id"])
    meta = json.loads(call("gh", "api", endpoint))
    content = call("gh", "api", endpoint + "/zip")
    require(not meta["expired"] and all(meta[key] == expected[key] for key in ("id", "digest", "size_in_bytes")) and
            meta["workflow_run"]["head_sha"] == expected["diagnostic"] and meta["workflow_run"]["id"] == expected["run"] and
            len(content) == expected["size_in_bytes"] and "sha256:" + sha256(content).hexdigest() == expected["digest"],
            "wrong prior standalone archive")
    with ZipFile(io.BytesIO(content)) as archive:
        require(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()),
                "invalid prior standalone archive")
        status = json.loads(archive.read("status.json"))
        binding = json.loads(archive.read("binding.json"))["config"]
    require(status["slot"] == 1 and status["cpu"] == CONFIG["required_cpu"] and status["attempt"] == "2" and
            status["diagnostic"] == expected["diagnostic"] and status["private_work_removed"] and
            binding["A"]["commit"] == expected["base"] and binding["P"]["tree"] == expected["candidate"] and
            status["results"]["collections"]["AP"]["confirmed"] == [[LEGACY_DECIMAL, "sec/op"]] and
            all(code == 0 for key, code in status["results"]["collections"]["AP"]["gates"].items() if key != "AH-1.forward"),
            "wrong prior standalone Decimal witness")
    save(OUT / "prior-standalone.json", {"artifact": meta, "status": status, "newMainNotMeasuredByThisArtifact": True})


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
    require(tree == CONFIG["P"]["tree"] and
            git(repo, "diff", "--no-renames", "--name-status", head, tree).splitlines() == CONFIG["P"]["changes"],
            "wrong Boolean candidate tree or scope")
    return tree


def verify_base(original, expected):
    require(git(original, "rev-parse", "HEAD") == expected["commit"] and
            git(original, "rev-parse", "HEAD^{tree}") == expected["tree"] and
            not git(original, "status", "--porcelain"), "changed isolated main input")
    require(not any(Path(name).name == ".gitattributes" for name in
                    git(original, "ls-tree", "-r", "--name-only", "HEAD").splitlines()),
            "archive attributes changed source materialization")


def sources(go, work):
    original = CHECKOUT / "A"
    verify_base(original, CONFIG["A"])
    arms = {role: work / role for role in ("A", "P")}
    archive_source(original, "HEAD", arms["A"])
    archive_source(original, candidate_tree(original, work, CONFIG["A"]["commit"]), arms["P"])
    for role, source in arms.items():
        for item in CONFIG["unchanged_sources"]:
            require(digest(source / item["path"]) == item["sha256_both"], "changed timed source")
        require(digest(source / "pkg/lux/api/trace_encoding_test.go") ==
                CONFIG["A"]["trace_test_sha256"],
                "wrong trace test background")
        if role == "P":
            for path, expected in CONFIG["P"]["sources"].items():
                require(digest(source / path) == expected, "changed Boolean candidate source")
        else:
            require(digest(source / "pkg/lux/api/binary.go") == CONFIG["P"]["priorBinarySHA256"],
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
    command = "compile-performance-baseline" if role == "A" else "compile-performance"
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


def dispatch_record(code, direct):
    blocks = [part for part in re.split(r"(?m)(?=^TEXT )", code)
              if part.startswith("TEXT github.com/light-speak/luxo/pkg/lux/api.BenchmarkBinaryListPayload.func1(SB)")]
    require(len(blocks) == 1, "missing collection benchmark closure")
    calls = re.findall(r"(?m)\bCALL\s+([^\s]+)\s*$", blocks[0])
    indirect = [name for name in calls if not name.endswith("(SB)")]
    dispatchers = {name for name in calls if re.search(r"\.readBinaryListParam(?:BeforePayload)?\(SB\)$", name)}
    require("testing.(*B).loopSlowPath(SB)" in calls and
            (not indirect and len(dispatchers) == 2 if direct else len(indirect) == 1 and not dispatchers),
            "wrong native collection loop dispatch")
    for source in ("binary.go:1368", "binary_payload_reference_test.go:32"):
        require(re.search(rf"(?m)^\s*{re.escape(source)}\s.*\bCALL\s+\S+\.readBinaryStringArray\(SB\)", code),
                f"missing native Decimal path through {source}")
    return {"direct": direct, "indirectCalls": indirect, "dispatcherCalls": sorted(dispatchers),
            "liveDecimalCall": "binary.go:1368", "frozenDecimalCall": "binary_payload_reference_test.go:32"}


def switch_fixture(arms):
    relative = CONFIG["direct_fixture"]["path"]
    sources = [(source / relative, (source / relative).read_bytes()) for source in arms.values()]
    require(len(sources) == 2 and sources[0][1] == sources[1][1], "asymmetric stock fixture")
    direct = projected_fixture(sources[0][1])
    for path, _ in sources:
        path.write_bytes(direct)
    save(OUT / "direct-fixture.json", {"path": relative, "SHA256": sha256(direct).hexdigest(), "arms": sorted(arms)})
    return sources


COMPARISONS = {"AP": ("A", "P")}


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
    if key != "decoder":
        for role in binaries:
            evidence = directory / role
            save(evidence / "dispatch.json", dispatch_record((evidence / "hot.txt").read_text(), key == "direct"))
    expected = {label: plan_case(tools, case, directory / label) for label in COMPARISONS}
    measure_cases(runtime, case, arms, binaries, directory)
    result = {}
    for label, (left, right) in COMPARISONS.items():
        path = directory / label
        cpu = runtime.CONFIG["cpu"]
        runtime.CONFIG = {**CONFIG, "cpu": cpu, "A": {"commit": CONFIG[left].get("commit", CONFIG[left]["tree"])}}
        approval_root = work / "strict-unapproved"
        gates = runtime.gate(tools, expected[label], approval_root, path, case["package"], case["timed"])
        report = (path / "AH-1.forward.gate.txt").read_text()
        result[label] = {"left": left, "right": right, "processes": 120, "gates": gates,
                         "confirmed": re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M)}
    return result


def boolean_tests(raw):
    expected = set(CONFIG["P"]["tests"])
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
    selector = "^(" + "|".join(CONFIG["P"]["tests"]) + ")$"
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
            if key == "collections":
                require(confirmed == [[LEGACY_DECIMAL, "sec/op"]],
                        "stock did not reproduce exactly the known frozen Decimal regression")
            else:
                require(not confirmed, "direct or decoder regressed a measured leaf")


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
            tools = runtime.build_tools(go, arms["A"], work)
            approval = work / "strict-unapproved/scripts/benchgate"
            approval.mkdir(parents=True)
            save(approval / "approved-costs.json", {"version": 1, "approvals": []})
            status["candidate_tests"] = test_candidate(go, arms["P"])
            for key in ("collections", "decoder"):
                status["results"][key] = case_result(runtime, go, tools, arms, key, work)
            originals = switch_fixture(arms)
            try:
                status["results"]["direct"] = case_result(runtime, go, tools, arms, "direct", work)
            finally:
                for path, raw in originals:
                    path.write_bytes(raw)
            require(json.loads((OUT / "binding.json").read_bytes())["boot_id"] == host["boot_id"],
                    "runner rebooted before measurement")
            require(route() == host, "runner changed during measurement")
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
        name = ARTIFACT_PREFIX + os.environ["GITHUB_RUN_ID"] + "-" + os.environ["GITHUB_RUN_ATTEMPT"] + "-slot-" + str(slot)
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
                require(sha256(archive.read("compile-profile.txt")).hexdigest() == CONFIG["compileProfileSHA256"],
                        "same-run compiler profile differs")
                for case in ("collections", "direct"):
                    for role in COMPARISONS["AP"]:
                        prefix = f"{case}/{role}/"
                        actual = dispatch_record(archive.read(prefix+"hot.txt").decode(), case == "direct")
                        require(actual == json.loads(archive.read(prefix+"dispatch.json")), "same-run native dispatch differs")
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
              "historical": CONFIG["historical"], "doesNotClearHistoricalPR84": True,
              "attributionOnly": True, "stockAndOrdinaryGatesStillRequired": True}
    (ROOT / ".tmp").mkdir(exist_ok=True)
    save(ROOT / ".tmp/pr84-bhq-main197-summary.json", report)
    print(json.dumps(report, indent=2))
    require(CONFIG["required_cpu"] in covered, "missing exact required EPYC 7763 CPU route")
    for status in statuses:
        verify_results(status["results"])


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
