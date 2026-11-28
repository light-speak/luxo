"""Reproduce and qualify the #83 GatewayIdentity change on the original stock route."""
import base64
from hashlib import sha256
import importlib.util
import io
from itertools import product
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / ".tmp/pr83-identity-evidence"
PARENT = "55b54ce6aa3b34c9021f24a2113f31f0b87c578b"
REF = "refs/heads/diagnostics/pr83-gateway-identity-6975c"
CPU = "Intel(R) Xeon(R) 6975P-C"
A = "92d5aa60af9924978a7a917dc8be02c5b7df8679"
H = "d98fbc8653c10121eb51206b36334bf1c70ce801"
C = "a93c95e6c231138293c548469becf587f71a346c"
PATCH_SHA = "031b4bcfebcdffff295e195605be2aed37e08ff79b040e6aa17a25b4c54a5cf9"
SELECTOR_SHA = "da6998f9846c84f354400a5a45759d575dbee564336a5ec4077ea4f9ba444d33"
PACKAGE = "pkg/lux/luvia"
PROFILE = "luvia-gateway-identity"
BENCHMARK = "BenchmarkGatewayIdentity"
SUBJECTS = ("anonymous", "authenticated", "typed-nil")
REAL_TESTS = ("TestNewGatewayConfiguresStreamIdentityExtraction", "TestInternalRequestContextPreservesExactIdentity",
              "TestIdentityNoContext", "TestAuthenticatedIdentityReachesResponseBuffer", "TestWebSocketIdentityDoesNotOutliveAccessToken")
NAMES = [f"{BENCHMARK}/{subject}/{edition}-2" for subject, edition in product(SUBJECTS, ("after", "before"))]
TIMED = [name for name in NAMES if "/anonymous/" not in name]
PAIRS = ("AA", "HH", "CC", "AH", "AC", "HC")
SLOTS = set(range(1, 7))
BOOT = Path("/proc/sys/kernel/random/boot_id")
CHANGES = [f"M\t{PACKAGE}/luvia.go", f"M\t{PACKAGE}/middleware_test.go"]
KNOWN = {("github.com/light-speak/luxo/" + PACKAGE + "/" + name.removeprefix("Benchmark"), "sec/op")
         for name in TIMED if "/after-" in name}


spec = importlib.util.spec_from_file_location("pr83_stock_profile", INPUT.parent / "diagnose-pr83-de73-native-layout/run.py")
stock = importlib.util.module_from_spec(spec)
spec.loader.exec_module(stock)
require, output, git, save, sha = stock.require, stock.output, stock.git, stock.save, stock.sha
stock.OUT = OUT
stock.CHECKOUT = ROOT / ".tmp/pr83-identity-inputs"
stock.CONFIG = {
    **stock.CONFIG,
    "A": {"commit": A, "tree": "658ba5b1e778c8a091cef4042ed86c33e27c0041"},
    "H": {"commit": H, "tree": "9078e21065a71cd0c2582c07b525e60725e1af64",
          "parents": ["c4adf3cfdd12b789c5c28a47929dc2a8920a30b6", A]},
    "diffSHA256": "d464f8ad1cac256a6a4052dbb2a9fa3b229ff582172a17532a0e3a1dd6dd8e9f",
    "compileProfileSHA256": "7e022a1f7a4c6de549ad015247647a2c1c97269f66d3b8bfcd23879c52b09011",
    "sourceSHA256": {PACKAGE + "/luvia.go": "bfca1e822080fbc78f92415f2e3973df57e753a2a384e9b632af7d7955d2898f",
                     PACKAGE + "/middleware.go": "16104944640bd72d4e15e4fbae6c4920b8d005cc5c0cf11ca0d19ba5b9f88374",
                     PACKAGE + "/middleware_test.go": "a284f6673c86a90ed916099ac82a6ffb0e9b190161c946989957839252b07034"},
    "routes": {CPU: ["identity"]},
    "inventory": {"identity": NAMES},
    "officialShard": {"run": 46195681805, "attempt": 1, "job": 141137041264, "shard": "08", "planArtifact": 15283995654,
                      "artifact": 15283968456, "zipSHA256": "3f87c9bcc41dfc80195ba098404e50a4e32ca8fbdd2421c99fab06e5f2c16a57"},
}


def route():
    active, slot = git(ROOT, "rev-parse", "HEAD"), int(os.environ["SLOT"])
    require(slot in SLOTS and os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == REF and
            os.environ.get("GITHUB_SHA") == active, "unexpected hosted event")
    paths = [".github/workflows/diagnose-pr83-identity-6975c.yml",
             *(str((INPUT / name).relative_to(ROOT)) for name in ("product.patch.b64", "run.py"))]
    require(git(ROOT, "show", "-s", "--format=%P", active) == PARENT and
            git(ROOT, "diff", "--name-status", PARENT, active).splitlines() == ["A\t" + name for name in sorted(paths)],
            "unexpected diagnostic parent or files")
    cpu, _ = stock.cpu_cases(Path("/proc/cpuinfo").read_text())
    matched = cpu == CPU
    if matched:
        require(output("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                output("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong native runner")
    receipt = {"slot": slot, "cpu": cpu, "matched": matched, "bootID": BOOT.read_text().strip(), "diagnostic": active}
    OUT.mkdir(parents=True, exist_ok=True)
    if (OUT / "route.json").exists():
        require(json.loads((OUT / "route.json").read_bytes()) == receipt, "runner changed after routing")
    else:
        save(OUT / "route.json", receipt)
    return receipt


def candidate_tree(head, work, patch):
    require(sha256(patch).hexdigest() == PATCH_SHA, "unexpected candidate patch")
    require(git(head, "rev-parse", "HEAD") == H, "candidate base is not official head")
    index, objects = work / "candidate.index", work / "objects"
    objects.mkdir()
    common = git(head, "rev-parse", "--path-format=absolute", "--git-common-dir")
    env = dict(os.environ, GIT_INDEX_FILE=str(index), GIT_OBJECT_DIRECTORY=str(objects),
               GIT_ALTERNATE_OBJECT_DIRECTORIES=str(Path(common) / "objects"))

    def project(*args, **kwargs):
        return subprocess.check_output(["git", "--no-replace-objects", "-C", head, *args], env=env, **kwargs)

    project("read-tree", H)
    project("apply", "--cached", "--whitespace=error-all", "-", input=patch)
    require(project("write-tree").strip().decode() == C and
            project("diff", "--cached", "--name-status", H).decode().splitlines() == CHANGES,
            "candidate tree or changed paths differ")
    return project("archive", C)


def read_patch():
    encoded = (INPUT / "product.patch.b64").read_bytes()
    return base64.b64decode(b"".join(encoded.split()), validate=True)


def append_candidate(arms, work):
    payload = candidate_tree(stock.CHECKOUT / "H", work, read_patch())
    c = work / "source-C"
    c.mkdir()
    with tarfile.open(fileobj=io.BytesIO(payload)) as archive:
        archive.extractall(c, filter="data")
    (c / ".tmp").mkdir()
    output("sh", arms["H"] / "scripts/setup-modules.sh", c)
    require((c / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(), "candidate workspace differs")
    save(OUT / "candidate.json", {"head": H, "tree": C, "patchSHA256": PATCH_SHA, "paths": CHANGES})
    arms["C"] = c


def sample_plan():
    for block, index in product((1, 2), range(1, 11)):
        offset = (block + index - 2) % len(PAIRS)
        sides = (0, 1) if (block + index) % 2 else (1, 0)
        for pair, side in product(PAIRS[offset:] + PAIRS[:offset], sides):
            yield block, index, pair, side


def measure(runtime, arms, binaries, selector):
    with (OUT / "order.tsv").open("x", buffering=1) as order:
        order.write("process\tblock\tpair\tcomparison\tside\tarm\n")
        for count, (block, index, comparison, side) in enumerate(sample_plan(), 1):
            role, label = comparison[side], ("left", "right")[side]
            order.write("\t".join(map(str, (count, block, index, comparison, label, role))) + "\n")
            sample = runtime.sample(binaries[role], arms[role], PACKAGE, selector, "200ms")
            runtime.inventory(sample, TIMED, CPU, PACKAGE)
            with (OUT / f"{comparison}-{block}.{label}.raw").open("ab") as sink:
                sink.write(sample)
    require(count == 240, "incomplete native sample schedule")
    return count


def gate_transcript(code, report, same):
    confirmed = r"candidate" if same else r"confirmed"
    header = confirmed + r" performance regression: (\S+) (sec/op|B/op|allocs/op) "
    entries = re.findall("^" + header, report, re.M)
    lines = report.rstrip().splitlines()
    require(lines and len(entries) == len(set(entries)) and
            all(re.match(header, line) or (not same and line.startswith("unconfirmed performance variation: "))
                for line in lines[:-1]), "invalid strict gate output")
    success = "performance gate passed: 4 time and 8 allocation comparisons"
    if code == 0:
        suffix = "; primary sample group clean without confirmation" if same else " confirmed across two sample groups"
        require(not entries and lines[-1] == success + suffix, "missing passing gate terminal report")
    else:
        rejected = (f"performance gate requires confirmation for {len(entries)} regression candidate(s)" if same else
                    f"performance gate rejected {len(entries)} regression(s)")
        require(code == 1 and entries and lines[-1] == rejected, "missing rejecting gate terminal report")
    expected = {"github.com/light-speak/luxo/" + PACKAGE + "/" + name.removeprefix("Benchmark") for name in TIMED}
    require(all(name in expected for name, _ in entries), "unexpected gate leaf")
    return {"exit": code, "regressions": [list(item) for item in entries]}


def evaluate(runtime, tools, expected):
    verdicts = {}
    for comparison in PAIRS:
        same = comparison[0] == comparison[1]
        csvs = []
        for block in (1, 2):
            stem = OUT / f"{comparison}-{block}"
            halves = [Path(f"{stem}.{side}.txt") for side in ("left", "right")]
            for half in halves:
                raw = half.with_suffix(".raw")
                runtime.inventory(raw.read_bytes(), TIMED, CPU, PACKAGE, repeats=10)
                output(tools / "benchplan", "--normalize", raw, half)
            output(tools / "benchplan", "--verify", expected, *halves)
            for direction in (("forward", "reverse") if same else ("forward",)):
                path = Path(f"{stem}.{direction}.csv")
                selected = halves if direction == "forward" else halves[::-1]
                with path.open("xb") as table, path.with_suffix(".warnings").open("xb") as warnings:
                    subprocess.run([tools / "benchstat", "-alpha", "0.01", "-filter", ".unit:(sec/op OR B/op OR allocs/op)",
                                    "-format", "csv", f"base={selected[0]}", f"head={selected[1]}"],
                                   stdout=table, stderr=warnings, check=True)
                csvs.append(path)
        verdicts[comparison] = {}
        for groups in ([csvs] if not same else [[path] for path in csvs]):
            result = subprocess.run([tools / "benchgate", *groups], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            report = result.stdout.decode()
            groups[0].with_suffix(".gate.txt").write_text(report)
            verdicts[comparison][groups[0].stem] = gate_transcript(result.returncode, report, same)
    return verdicts


def classify(gates):
    require(gates.keys() == set(PAIRS), "missing pair receipts")
    for comparison, rows in gates.items():
        same = comparison[0] == comparison[1]
        keys = ({f"{comparison}-{block}.{direction}" for block, direction in product((1, 2), ("forward", "reverse"))}
                if same else {f"{comparison}-1.forward"})
        require(rows.keys() == keys and all(row["exit"] in (0, 1) and bool(row["exit"]) == bool(row["regressions"])
                                            for row in rows.values()), "incomplete or invalid pair receipts")
    return {"controls": all(not row["exit"] for arm in ("AA", "HH", "CC") for row in gates[arm].values()),
            "reproduced": {tuple(value) for value in gates["AH"]["AH-1.forward"]["regressions"]} == KNOWN,
            "candidate": all(not row["exit"] for arm in ("AC", "HC") for row in gates[arm].values())}


def correctness(go, source):
    env = dict(os.environ, GOWORK=str(source / "go.work"), GOFLAGS="")
    changed = [line.split("\t")[1] for line in CHANGES]
    require(not subprocess.check_output([Path(go).with_name("gofmt"), "-l", *changed], cwd=source), "candidate gofmt differs")
    command = [go, "test", "-json", "-race", "-count=1", "-timeout=9m", "-run", "^(" + "|".join(REAL_TESTS) + ")$",
               "./" + PACKAGE]
    tests = OUT / "candidate-correctness.jsonl"
    with tests.open("xb") as handle:
        subprocess.run(command, stdout=handle, stderr=subprocess.STDOUT, cwd=source, env=env, check=True)
    events = [json.loads(line) for line in tests.read_bytes().splitlines()]
    passed = {event.get("Test") for event in events if event.get("Action") == "pass" and event.get("Test")}
    require(passed == set(REAL_TESTS), "unprojected correctness test skipped or missing")
    with (OUT / "candidate-vet.log").open("xb") as log:
        subprocess.run([go, "vet", "./" + PACKAGE], stdout=log, stderr=subprocess.STDOUT, cwd=source, env=env, check=True)
    return sorted(passed)


def summarize(directory, diagnostic):
    routes = sorted(directory.glob("*/route.json"))
    require(len(routes) == len(SLOTS), "missing hosted slots")
    ids, results = set(), []
    for path in routes:
        route = json.loads(path.read_bytes())
        require(route["slot"] in SLOTS - ids and route["diagnostic"] == diagnostic and
                route["matched"] == (route["cpu"] == CPU), "invalid hosted slot")
        ids.add(route["slot"])
        if route["matched"]:
            body = json.loads((path.parent / "status.json").read_bytes())
            require(body["route"] == route and body["processes"] == 240 and body["tree"] == C and
                    body["correctness"] == sorted(REAL_TESTS) and body["scratchRemoved"] is True, "incomplete hosted proof")
            results.append({"slot": route["slot"], "bootID": route["bootID"], **classify(body["gates"])})
    require(len({item["bootID"] for item in results}) == len(results), "reused hosted boot")
    print(json.dumps(results, sort_keys=True))
    stable = [item for item in results if item["controls"]]
    require(stable and all(item["candidate"] for item in stable), "missing stable hosted proof or candidate regression")
    require(any(item["reproduced"] for item in stable), "original two time regression signals did not reproduce")


def main():
    require(sha(stock.MANIFEST) == stock.MANIFEST_SHA and sha256(read_patch()).hexdigest() == PATCH_SHA,
            "diagnostic provenance changed")
    args = sys.argv[1:]
    if len(args) == 3 and args[0] == "--summarize":
        summarize(Path(args[1]), args[2])
        return
    host = route()
    if args == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as handle:
            handle.write("matched=" + str(host["matched"]).lower() + "\n")
        return
    require(not args and host["matched"], "not the original CPU")
    require(git(stock.HARNESS, "rev-parse", "HEAD") == stock.HARNESS_REVISION, "wrong native harness checkout")
    runtime = stock.native_harness(stock.HARNESS, CPU)
    go = shutil.which("go")
    require(go, "Go not found")
    selector = "|".join("/".join(f"^{part}$" for part in name[:-2].split("/")) for name in sorted(TIMED))
    case = {"package": PACKAGE, "profile": PROFILE, "inventory": "identity", "timed": TIMED, "selector": selector,
            "hot": r"BenchmarkGatewayIdentity|/luvia\.newGateway\.func1|/luvia\.Identity"}
    with TemporaryDirectory(prefix="pr83-identity.", dir=OUT.parent) as folder:
        work = Path(folder)
        arms = stock.arm_sources(go, work)
        try:
            require(json.loads((OUT / "binding.json").read_bytes())["bootID"] == host["bootID"], "runner rebooted")
            append_candidate(arms, work)
            tools = runtime.build_tools(go, arms["H"], work)
            expected = stock.plan_route(tools, OUT, case)
            require(sha(OUT / "batch.tsv") == SELECTOR_SHA, "confirmation selectors differ from official shard")
            binaries = {role: stock.compile_binary(runtime, go, tools, path, role, case, "stock", work, OUT / "build" / role)
                        for role, path in arms.items()}
            count = measure(runtime, arms, binaries, selector)
            gates = evaluate(runtime, tools, expected)
            checks = correctness(go, arms["C"])
            require(BOOT.read_text().strip() == host["bootID"], "sampled across boots")
        finally:
            for name in ("go.work", "go.work.sum"):
                (arms["A"] / name).unlink(missing_ok=True)
            (arms["A"] / ".tmp").rmdir()
    require(not work.exists(), "native candidate scratch remains")
    save(OUT / "status.json", {"route": host, "processes": count, "tree": C, "gates": gates, "correctness": checks,
                              "scratchRemoved": True})


if __name__ == "__main__":
    main()
