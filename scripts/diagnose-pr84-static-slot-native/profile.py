"""Qualify both original StaticParamSlot leaves in the compact sampling binary."""
from gzip import decompress
from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import subprocess
from types import SimpleNamespace


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PARENT = "3f2481c221e20c85c19e700df67adc56e1571b95"
PARENT_TREE = "05b7d643f48f9628ca75ac74dce924cb1a424500"
WORKFLOW = ".github/workflows/diagnose-pr84-static-slot-native.yml"
SCRIPT = "scripts/diagnose-pr84-static-slot-native/profile.py"
PATCH = "scripts/diagnose-pr84-static-slot-native/slot-profile.patch.gz"
BASE = "790c845895713857b1bdd635a3f1763f309fe1aa"
BASE_TREE = "f576c9cfedd4287db8f1590d615da261d03b51b6"
TOOL_TREE = "5baefae0fb29c4c68132c289aeceab4e6584b722"
TOOL_PATCH_SHA = "5aba112442258c1b2c3d4fa673b9422afaf20c778f5a63fbbfe3f027bf595676"
GATE_TREE = "c0cfa2c9fbe059b6b2a598be6f016988535f509b"
PATHS = (
    "internal/benchlayout/layout_test.go", "internal/benchlayout/profile.go",
    "scripts/benchplan/compact_fixtures_test.go", "scripts/benchplan/inventory.go",
    "scripts/benchrun/compact_fixtures.go", "scripts/benchrun/compact_fixtures_test.go",
    "scripts/benchrun/linked_fixtures_test.go",
)
PACKAGE = "pkg/lux/api"
PROFILE = "api-static-param-slot"
STEM = "pkg-lux-api-" + PROFILE
BENCHMARK = "BenchmarkStaticParamSlot"
LEAVES = [BENCHMARK + name for name in ("/previous-2", "/static-2")]
INPUTS = {
    "request_value_bench_test.go": "2ea96ad21f5f589de2c05897c969c1e6c7d21a854654f84b3d27b5a9b337406b",
    "request_value_reference_test.go": "4ef82704e6ff1bc55e7ceae464a6ba91ab7af2c238dcb6ca9e670fac1475a027",
}
PROJECTION = {**INPUTS, "request_value_bench_test.go": "21c8c795c292baf7ef5447f4db33fb9d2df71e0732e7256b13b8560a29463320"}
FINGERPRINT_SHA = "17ea991ef8c71e661c27a793dd9ae235640075ca5ed4195a22c15cab8e501768"
PRIOR_EVENT = {"diagnostic": PARENT, "run": 46374799089, "attempt": 2}
PRIOR = {
    "summary": (15355968563, "e799ad96330f5f715ae7ec971a65abee43d05afba2cae987abca1885e475738a"),
    "2": (15356836157, "799087570eba2ee3d4c06df63ccebfc62bfa5168d88a5825274fbbd3647d7697"),
    "6": (15356807117, "6d2021b11301b8ae9a3c7007486791371a60003fa904d6554150bfec4512cc1b"),
}
TOOLING = {"main": BASE, "mainTree": BASE_TREE, "tree": TOOL_TREE, "patchSHA256": TOOL_PATCH_SHA,
           "gateTree": GATE_TREE, "profile": PROFILE, "leaves": LEAVES, "projection": PROJECTION,
           "profileFingerprintSHA256": FINGERPRINT_SHA}
TOOL_PACKAGES = ("./internal/benchlayout", "./scripts/benchplan", "./scripts/benchrun")


def digest(raw):
    return sha256(raw).hexdigest()


def need(ok, message):
    if not ok:
        raise RuntimeError(message)


def configure():
    engine = runpy.run_path(str(HERE / "run.py"))["configure"]()
    git, call, write = (engine[name] for name in ("git", "call", "write"))
    work_inputs, out, quality = (engine[name] for name in ("INPUTS", "OUT", "CORRECTNESS"))
    old_correctness, old_quality, old_engines = (engine[name] for name in
                                                ("run_correctness", "verify_correctness", "engines"))
    product_inputs = (
        "scripts/diagnose-pr84-static-slot-native/run.py",
        "scripts/diagnose-pr84-upgrade-native/run.py",
        "scripts/diagnose-pr84-upgrade-native/manifest.json",
        "scripts/diagnose-pr84-upgrade-native/candidate.patch.gz",
    )

    def bind(revision, parent):
        need(parent == PARENT and git("rev-parse", PARENT + "^{tree}").decode().strip() == PARENT_TREE
             and git("rev-parse", engine["HEAD"] + "^{tree}").decode().strip() == engine["HEAD_TREE"],
             "wrong diagnostic parent or pinned product")
        changed = git("diff", "--no-renames", "--name-status", PARENT, revision).decode().splitlines()
        need(set(changed) == {f"M\t{WORKFLOW}", f"A\t{SCRIPT}", f"A\t{PATCH}"},
             "unexpected isolated diagnostic paths")
        need(all((ROOT / path).read_bytes() == git("show", f"{revision}:{path}")
                 for path in (WORKFLOW, SCRIPT, PATCH))
             and all((ROOT / path).read_bytes() == git("show", f"{PARENT}:{path}") for path in product_inputs),
             "event or original diagnostic input differs")
        need(digest(decompress((ROOT / PATCH).read_bytes())) == TOOL_PATCH_SHA, "tooling patch source differs")

    def apply_tools():
        source = work_inputs / "tooling"
        need(git("rev-parse", "HEAD", "HEAD^{tree}", cwd=source).decode().splitlines() == [BASE, BASE_TREE]
             and not git("status", "--porcelain", cwd=source), "wrong tooling checkout")
        patch = source.parent / "slot-profile.patch"
        patch.write_bytes(decompress((ROOT / PATCH).read_bytes()))
        git("apply", "--index", "--whitespace=error-all", str(patch), cwd=source)
        need(git("write-tree", cwd=source).decode().strip() == TOOL_TREE
             and tuple(git("diff", "--cached", "--name-only", "--no-renames", cwd=source).decode().splitlines()) == PATHS
             and git("rev-parse", f"{TOOL_TREE}:scripts/benchgate", cwd=source).decode().strip() == GATE_TREE
             and git("rev-parse", f'{engine["HEAD"]}:scripts/benchgate').decode().strip() == GATE_TREE,
             "wrong candidate tooling scope or original gate evaluator")
        git("diff", "--cached", "--check", cwd=source)
        return source

    def original_artifacts(stock, pairing, runtime, case):
        def receive(key):
            artifact, checksum = PRIOR[key]
            meta = json.loads(call("gh", "api", f'repos/{engine["REPO"]}/actions/artifacts/{artifact}'))
            suffix = "summary-" if key == "summary" else ""
            expected = f'{engine["NAME"]}-{suffix}{PRIOR_EVENT["run"]}-{PRIOR_EVENT["attempt"]}'
            if key != "summary":
                expected += "-" + key
            need((meta["id"], meta["name"], meta["digest"]) == (artifact, expected, "sha256:" + checksum),
                 "wrong prior stock artifact")
            return stock["verify_zip"](meta, stock["get_artifact"](meta), PRIOR_EVENT["run"], PARENT)

        with receive("summary") as archive:
            summary = json.loads(archive.read(engine["NAME"] + "-summary.json"))
        prior_failures = {"controls/AC/AH-1.forward": 1, "controls/HC/AH-1.forward": 1}
        need(summary["event"] == PRIOR_EVENT and summary["candidate"] == engine["CANDIDATE"]
             and not summary["scope08Passed"] and not summary["errors"]
             and summary["failedCandidateOrSameSideGates"] == {"2": prior_failures, "6": prior_failures},
             "prior stock failure outcome differs")
        boots = set()
        for slot in ("2", "6"):
            with receive(slot) as archive:
                row = json.loads(archive.read("route.json"))
                stock["verify_route"](row, PRIOR_EVENT, int(slot))
                need(row["scope"] == "08" and row["boot"] not in boots, "wrong prior 8573C route")
                boots.add(row["boot"])
                result = json.loads(archive.read("result.json"))
                need(result["route"] == row and result["workRemoved"], "wrong prior stock sample metadata")
                for group, leaves in stock["groups"](case).items():
                    expected = f'{PACKAGE}\tapi-non-identity\t{stock["selector"](leaves)}\n'.encode()
                    need(archive.read(group + "/batch.tsv") == expected, "prior stock leaves changed")
                    selection = SimpleNamespace(cpu=case["cpu"], package=PACKAGE, leaves=leaves)
                    sample = pairing["verify_samples"](lambda name: archive.read(group + "/" + name), runtime,
                                                       selection, result["groups"][group])
                    failures = {f'{group}/{name}': code for name, code in sample["codes"].items() if code}
                    need(failures == (prior_failures if group == "controls" else {}),
                         "prior 8573C raw controls or comparison changed")
        return {"event": PRIOR_EVENT, "artifacts": PRIOR, "stockPreviousGate": "failed",
                "stockStaticPlusSameArmGates": "passed"}

    def engines():
        stock, pairing, runtime, harness, case = old_engines()
        original = {name: stock[name] for name in ("PROFILE", "STEM", "PROFILE_SHA")}
        official = stock["official"]

        def verify_prior(scope):
            isolated = {name: stock[name] for name in original}
            stock.update(original)
            try:
                return {"formal": official(scope), "stockAttempt2": original_artifacts(stock, pairing, runtime, case)}
            finally:
                stock.update(isolated)

        stock.update(PROFILE=PROFILE, STEM=STEM, PROFILE_SHA=FINGERPRINT_SHA,
                     official=verify_prior, verify_elf=verify_isolated)
        return stock, pairing, runtime, harness, case

    def compile_isolated(stock, runtime, harness, go, work, arms, case):
        tools = stock["build_tools"](go, work, apply_tools(), runtime)
        wrapper = work / "wrapper/go"
        wrapper.parent.mkdir()
        wrapper.write_bytes((harness / "go-capture.py").read_bytes())
        wrapper.chmod(0o700)
        need(len({(root / "go.work").read_bytes() for root in arms.values()}) == 1, "Go workspace differs")
        binaries = {}
        for role, source in arms.items():
            need(all(digest((source / PACKAGE / name).read_bytes()) == checksum for name, checksum in INPUTS.items()),
                 "original slot benchmark or reference changed")
            evidence = out / "stock" / role
            evidence.mkdir(parents=True)
            target = work / ("bin-" + role)
            call(tools / "benchrun", "compile-performance-baseline" if role == "A" else "compile-performance",
                 source, target, PACKAGE, PROFILE, env={**os.environ,
                     "PATH": str(wrapper.parent) + os.pathsep + os.environ["PATH"],
                     "LUXO_WITNESS_REAL_GO": go, "LUXO_WITNESS_PROFILE_LOG": str(evidence)})
            binary = target / (STEM + ".test")
            runtime["inspect_binary"](go, binary, evidence, case["hot"], work)
            (evidence / "roots.txt").write_bytes(call(binary, "-test.list=.*", cwd=source / PACKAGE))
            raw = runtime["sample"](binary, source, PACKAGE, "^" + BENCHMARK + "$", "1x")
            (evidence / "inventory.raw").write_bytes(raw)
            binaries[role] = binary
        return tools, binaries

    def quality_run():
        # The original correctness verifier runs inside run_correctness before the tooling receipt exists.
        engine["verify_correctness"] = old_quality
        try:
            old_correctness()
        finally:
            engine["verify_correctness"] = verify_quality
        work_dir = quality.parent
        with engine["TemporaryDirectory"](prefix="slot-tooling-", dir=work_dir) as name:
            work = Path(name)
            os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
            source = apply_tools()
            go = engine["shutil"].which("go")
            revision = engine["replay"](work)
            product = work / "D"
            engine["archive_source"](ROOT, revision, product)
            with (quality / "tools-test.jsonl").open("xb") as log:
                subprocess.run([go, "test", "-json", "-count=1", *TOOL_PACKAGES], cwd=source, stdout=log, check=True)
            with (quality / "tools-vet.log").open("xb") as log:
                subprocess.run([go, "vet", *TOOL_PACKAGES], cwd=source, stdout=log, stderr=subprocess.STDOUT, check=True)
            need(not call("gofmt", "-s", "-l", *PATHS, cwd=source), "tooling Go formatting changed")
            tools = work / "tools"
            tools.mkdir()
            for tool in ("benchrun", "benchplan"):
                call(go, "build", "-p", "1", "-o", tools / tool, "./scripts/" + tool, cwd=source)
            need(digest(call(tools / "benchrun", "performance-profile")) == FINGERPRINT_SHA,
                 "wrong qualified compiler profile")
            examples = (("default", "."), ("api-non-identity", "."), (PROFILE, "^" + BENCHMARK + "$"))
            bins = work / "bin"
            for profile, selector in examples:
                call(tools / "benchrun", "compile-performance", product, bins, PACKAGE, profile)
                args = (tools / "benchrun", "run-performance", product, bins, PACKAGE, profile)
                raw = call(*args, "-test.run=^$", "-test.bench=" + selector, "-test.benchmem",
                           "-test.benchtime=1x", "-test.count=1", "-test.cpu=2", "-test.timeout=180s")
                raw_file, normalized = work / (profile + ".raw"), quality / (profile + ".log")
                raw_file.write_bytes(raw)
                call(tools / "benchplan", "--normalize", raw_file, normalized)
                if profile != "default":
                    call(tools / "benchplan", "--verify-profile-inventory", PACKAGE, profile,
                         quality / "default.log", normalized)
            args = (tools / "benchrun", "run-performance", product, bins, PACKAGE, PROFILE)
            (quality / "roots.txt").write_bytes(call(*args, "-test.list=.*"))
        write(quality / "tooling.json", TOOLING)
        verify_quality(lambda path: (quality / path).read_bytes(), engine["activation"]())

    def verify_quality(read, event):
        confirmed = old_quality(read, event)
        need(json.loads(read("tooling.json")) == TOOLING, "tooling result does not bind the candidate")
        read("tools-vet.log")
        rows = [json.loads(line) for line in read("tools-test.jsonl").splitlines()]
        passed = {row.get("Package") for row in rows if row.get("Action") == "pass" and "Test" not in row}
        wanted = {"github.com/light-speak/luxo/" + pkg[2:] for pkg in TOOL_PACKAGES}
        need(passed == wanted and not any(row.get("Action") == "fail" for row in rows), "tool tests incomplete")
        need(read("roots.txt").splitlines() == [BENCHMARK.encode()], "isolated package linked extra test roots")
        for profile in ("default", "api-non-identity", PROFILE):
            discovered = {line.split()[0].decode() for line in read(profile + ".log").splitlines()
                          if line.startswith((BENCHMARK + "/").encode())}
            need(discovered == set(LEAVES), "slot leaf dropped from inventory")
        return {"setterTests": confirmed, "tools": sorted(passed), "leaves": LEAVES, "toolingTree": TOOL_TREE}

    engine.update(verify_diagnostic_inputs=bind, engines=engines, compile_binaries=compile_isolated,
                  run_correctness=quality_run, verify_correctness=verify_quality,
                  MANIFEST={**engine["MANIFEST"], "tooling": TOOLING})
    return engine


def verify_isolated(runtime, read, case, mode):
    results = {}
    need(mode == "stock", "unexpected compact binary capture mode")
    for role in ("A", "H", "C"):
        path = role + "/"
        overlay = json.loads(read(path + STEM + ".overlay.json"))
        need({name: checksum for name, checksum in overlay.items() if checksum}
             == {f"{PACKAGE}/{name}": checksum for name, checksum in PROJECTION.items()},
             "compact benchmark projection differs")
        need(read(path + "roots.txt").splitlines() == [BENCHMARK.encode()], "unexpected compact binary roots")
        runtime["inventory"](read(path + "inventory.raw"), LEAVES, case["cpu"], PACKAGE, one_iteration=True)
        build = read(path + "buildinfo.txt")
        need(build.splitlines()[0].endswith(b": go1.27.1") and all(field in build for field in
             (b"\tbuild\tGOOS=linux\n", b"\tbuild\tGOARCH=amd64\n",
              b"\tbuild\tGOAMD64=v1\n", b"\tbuild\tCGO_ENABLED=1\n")), "wrong linked compiler")
        symbols = read(path + "symbols.txt")
        need(all(symbol in symbols for symbol in (BENCHMARK.encode(), b"SetParamSlot", b"setParamSlotBeforeStatic")),
             "one original implementation is missing")
        results[role] = json.loads(read(path + "elf.json"))
        need(set(results[role]) == {"fileSHA256", "text", "rodata"}
             and all(len(value) == 64 and set(value) <= set("0123456789abcdef") for value in results[role].values()),
             "invalid binary provenance")
    return results


if __name__ == "__main__":
    configure()["main"]()
