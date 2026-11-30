"""Pair current SDK binaries through one owned Go loopback per process."""

import csv
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import selectors
import statistics
import subprocess
import sys


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
OLD = HERE.with_name("sdk-ws-rotation")
PLAN = HERE / "plan.json"
SPEC = json.loads(PLAN.read_bytes())
MANIFEST = json.loads((OLD / "manifest.json").read_bytes())
PARENT = "089772c1ed9dc73e62738825167a16f8777ed537"
PRIOR_PARENT = "d70ea017e7f3e3fba71e0a5a7b7fb13a70971aef"
QUALITY_HEAD = "fed7294e33a6f6b30d5806e5708161fd75e49548"
REF = "refs/heads/diagnostics/sdk-ws-rotation-perf"
QUALITY = {
    "typescript": [15376659061, "sha256:6169c774809d77385aa07fa6d9ad26496fc49c9da61c9461ced2afc52c6eeaaf"],
    "kotlin": [15378168817, "sha256:7de96789fe484f2156f2cae9d77378b8201541ca3f38ba2ce736b9d3e621d89a"],
}
PAIRS = ("AA", "HH", "AH")
SAMPLES = 10
TIME_THRESHOLD = 5.0


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def hash_file(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def write(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def git(cwd, *args, data=None):
    return subprocess.check_output(["git", "--no-replace-objects", *args], cwd=cwd, input=data).decode().strip()


def bind(sdk, arms, out):
    head = git(ROOT, "rev-parse", "HEAD")
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    need(tuple(os.environ[key] for key in keys) == (head, "light-speak/luxo", "push", REF, "github-hosted")
         and git(ROOT, "show", "-s", "--format=%P", "HEAD") == PARENT, "unexpected performance diagnostic event")
    previous = git(ROOT, "cat-file", "-p", PARENT).split("\n\n", 1)[0]
    need([line for line in previous.splitlines() if line.startswith("parent ")] == ["parent " + PRIOR_PARENT],
         "wrong previous qualified performance ancestry")
    paths = {str((HERE / "measure.py").relative_to(ROOT)), str((OLD / "manifest.json").relative_to(ROOT)),
             ".github/workflows/diagnose-sdk-ws-rotation-perf.yml"}
    need(set(git(ROOT, "diff", "--no-renames", "--name-status", PARENT, "HEAD").splitlines())
         == {"M\t" + path for path in paths}, "re-anchor changed a probe, plan or product patch")
    quality = MANIFEST["product"][sdk]
    need(hash_file(OLD / "gateway.go.txt") == MANIFEST["goFixtureSHA256"]["gateway.go.txt"],
         "exact Go gateway fixture changed")
    for path in arms.values():
        need(git(path, "rev-parse", "HEAD") == MANIFEST["checkout"]
             and git(path, "rev-parse", "HEAD^{tree}") == MANIFEST["baseTree"]
             and git(path, "status", "--porcelain") == "", "source checkout differs from exact clean baseline")
    patch = OLD / (sdk + ".patch.gz")
    need(hash_file(patch) == quality["transportSHA256"], "wrong packed product")
    raw = gzip.decompress(patch.read_bytes())
    need(hashlib.sha256(raw).hexdigest() == quality["patchSHA256"], "wrong SDK patch")
    git(arms["H"], "apply", "--index", "--whitespace=error-all", "-", data=raw)
    verify_sources(sdk, arms)
    write(out / "source.json", {
        "event": {"head": head, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]},
        "sdk": sdk, "checkout": MANIFEST["checkout"], "base": MANIFEST["baseTree"], "candidate": quality,
        "gatewayRuntimeObjects": MANIFEST["gatewayRuntimeObjects"],
        "quality": {"run": 46417561847, "attempt": 1, "head": QUALITY_HEAD, "artifact": QUALITY[sdk][0],
                    "artifactDigest": QUALITY[sdk][1], "checkout": MANIFEST["priorGatewayBase"],
                    "appliesToCurrentGoGateway": False},
        "qualifiedManifestSHA256": hash_file(OLD / "manifest.json"), "planSHA256": hash_file(PLAN),
    })


def verify_sources(sdk, arms):
    runtime = MANIFEST["gatewayRuntimeObjects"]
    need(all(git(arm, "rev-parse", "HEAD:" + path) == oid
             for arm in arms.values() for path, oid in runtime.items()), "unexpected current Go gateway source")
    quality = MANIFEST["product"][sdk]
    need(git(arms["A"], "write-tree") == MANIFEST["baseTree"]
         and git(arms["H"], "write-tree") == quality["tree"]
         and all(not git(arm, "diff", "--name-only") for arm in arms.values()), "SDK source identity changed")
    need(sorted(git(arms["H"], "diff", "--cached", "--name-only").splitlines()) == sorted(quality["paths"])
         and all(git(arms["H"], "rev-parse", ":" + path) == obj for path, obj in quality["blobs"].items()),
         "SDK product blobs or changed paths differ")


def collect(gateway, command):
    with subprocess.Popen([gateway], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as child:
        try:
            with selectors.DefaultSelector() as ready:
                ready.register(child.stdout, selectors.EVENT_READ)
                need(ready.select(timeout=8), "loopback fixture did not announce readiness")
            info = child.stdout.readline()
            need(json.loads(info)["base"].startswith("http://127.0.0.1:"), "gateway is not owned loopback")
            native = subprocess.run(command, input=info, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=90)
        finally:
            child.stdin.close()
            child.stdin = None
            try:
                rest, error = child.communicate(timeout=8)
            except subprocess.TimeoutExpired:
                child.kill()
                child.communicate()
                raise RuntimeError("owned Go gateway required forced reaping") from None
            need(child.returncode == 0 and not rest,
                 f"Go gateway did not shut down cleanly ({child.returncode}): {error.decode().strip()}")
        return native


def expected_trials(role):
    progress = {"transports": 0, "successfulCalls": 0}

    def advance(scenario, count):
        keep = scenario in ("steady-token", "same-token")
        changed = scenario in SPEC["changed"]
        return {"transports": progress["transports"] + (1 if keep else count),
                "successfulCalls": progress["successfulCalls"] + count + (1 if keep else count if changed else 0)}

    for phase in ("equivalent", "changed"):
        for mode in SPEC["modes"]:
            for scenario, iterations in SPEC[phase].items():
                identity = 1 if scenario == "start-anonymous" else 17
                if phase == "equivalent":
                    progress = advance(scenario, SPEC["warmup"])
                elif role == "H":
                    identity = {"rotate": 34, "clear-query": 2}[scenario]
                else:
                    iterations = 1
                before = progress
                progress = advance(scenario, iterations)
                yield mode, scenario, iterations, identity, before, progress


def validate(report, sdk, role):
    need(report["role"] == role and (report["engine"] == "v26.9.0" if sdk == "typescript"
         else report["engine"].startswith("26.0.2.1+")), "wrong native SDK executable or runtime")
    expected = list(expected_trials(role))
    need(len(report["results"]) == len(expected), "incomplete SDK/transport case inventory")
    observed = {}
    for row, (mode, scenario, count, identity, before, after) in zip(report["results"], expected):
        need((row["mode"], row["scenario"]) == (mode, scenario) and row["before"] == before and row["after"] == after,
             "SDK trial order or completed-call/transport prehistory differs")
        need(row["iterations"] == count and row["checksum"] == identity * count
             and type(row["elapsedNs"]) is int and row["elapsedNs"] > 0, "wrong call count, identity or timing")
        observed[mode, scenario] = row["elapsedNs"] / count
    return observed


def schedule():
    for group in (1, 2):
        for pair in range(1, SAMPLES + 1):
            offset = (pair - 1) % len(PAIRS)
            ordering = PAIRS[offset:] + PAIRS[:offset]
            sides = (0, 1) if (group + pair) % 2 == 0 else (1, 0)
            for comparison in ordering if group == 1 else reversed(ordering):
                for side in sides:
                    yield group, pair, comparison, side


def significant_rows(path, keys, package, cpu):
    with path.open(encoding="utf-8") as stream:
        rows = list(csv.reader(stream))
    headers = [["goos: linux"], ["goarch: amd64"], [f"pkg: {package}"], [f"cpu: {cpu}"]]
    need(all(rows.count(item) == 1 for item in headers) and
         ("sec/op", "CI", "sec/op", "CI", "vs base", "P") in {tuple(row[1:]) for row in rows},
         "invalid benchstat platform or time column")
    observed, regressions = set(), {}
    for row in rows:
        if len(row) != 7 or row[0] in ("", "geomean"):
            continue
        name, baseline, _, candidate, _, delta, sample = row
        need(name in keys and name not in observed and
             re.fullmatch(r"(p=[0-9.]+ )?n=10(?:\+10)?", sample), "unexpected benchstat row or sample count")
        need(float(baseline) > 0 and float(candidate) > 0, "invalid benchstat timing")
        observed.add(name)
        if delta == "~":
            continue
        need(re.fullmatch(r"[+-]?[0-9.]+%", delta) and sample.startswith("p="), "missing timing significance output")
        if float(delta[:-1]) > TIME_THRESHOLD:
            regressions[name] = float(delta[:-1])
    need(observed == keys, "benchstat did not evaluate every equivalent case")
    return regressions


def benchmark(sdk, arms, out, gateway, fixtures):
    verify_sources(sdk, arms)
    need(platform.system() == "Linux" and platform.machine() == "x86_64", "unexpected hosted native target")
    cpu, = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
            if line.startswith("model name")}
    node = (arms["A"] / ".node-version").read_text().strip()
    need(node == "26.9.0", "wrong pinned Node input")
    sources = {role: {} for role in arms}
    for role, path in arms.items():
        if sdk == "typescript":
            dist = path / "packages/client/dist"
            sources[role] = {f.relative_to(dist).as_posix(): hash_file(f) for f in dist.rglob("*") if f.is_file()}
            need("index.mjs" in sources[role], "TypeScript did not emit its real ESM bundle")
        else:
            classpath = (fixtures / (role + ".classpath")).read_text().strip()
            class_files = path / "packages/kotlin/build/classes/kotlin/main"
            sources[role] = {f.relative_to(class_files).as_posix(): hash_file(f) for f in class_files.rglob("*.class")}
            need(str(class_files) in classpath.split(os.pathsep) and
                 "com/luxo/client/LuxoWebSocket.class" in sources[role], "Kotlin is not loading the compiled product")
    native_entry = "index.mjs" if sdk == "typescript" else "com/luxo/client/LuxoWebSocket.class"
    need(sources["A"][native_entry] != sources["H"][native_entry], "both SDK samples loaded the same product")
    write(out / "linked.json", {"gatewaySHA256": hash_file(gateway), "nativeSDK": sources, "cpu": cpu,
                                "benchstatSHA256": hash_file(fixtures / "benchstat")})
    package = f"github.com/light-speak/luxo/packages/{'client' if sdk == 'typescript' else sdk}"
    normal = {(m, s) for m in SPEC["modes"] for s in SPEC["equivalent"]}
    name = lambda key: f"SDKWebSocket/{key[0]}/{key[1]}"
    keys = {name(key) for key in normal}
    samples, timings, rotation = {}, {}, []
    for group, pair, comparison, side in schedule():
        role = comparison[side]
        path = arms[role]
        if sdk == "typescript":
            command = ["node", HERE / "probe.mjs", path / "packages/client/dist/index.mjs", role, PLAN]
        else:
            cp = (fixtures / (role + ".classpath")).read_text().strip()
            command = ["java", "-Xms512m", "-Xmx512m", "-cp", cp, "com.luxo.client.RotationProbe", role, PLAN]
        result = collect(gateway, command)
        prefix = out / f"{comparison}-{group}-{pair:02d}-{side}"
        prefix.with_suffix(".stdout").write_bytes(result.stdout)
        prefix.with_suffix(".stderr").write_bytes(result.stderr)
        need(result.returncode == 0, f"SDK sample failed for {prefix.name}, see stderr")
        data = validate(json.loads(result.stdout), sdk, role)
        timings[group, pair, comparison, side] = data
        samples.setdefault((group, comparison, side), []).append(
            f"goos: linux\ngoarch: amd64\npkg: {package}\ncpu: {cpu}\n" +
            "".join(f"Benchmark{name(k)} {SPEC['equivalent'][k[1]]} {data[k]:.6f} ns/op\n" for k in sorted(normal)))
        if role == "H":
            rotation.append({"group": group, "pair": pair, "comparison": comparison, "side": side,
                             "nsPerCorrectRotation": {name(k): n for k, n in data.items() if k not in normal}})
    for position, rows in samples.items():
        group, comparison, side = position
        need(len(rows) == SAMPLES, "incomplete paired group")
        (out / f"{comparison}-{group}.{side}.bench").write_text("".join(rows))
    stats, controls = {}, {}
    for comparison in PAIRS:
        for group in (1, 2):
            left = out / f"{comparison}-{group}.0.bench"
            right = out / f"{comparison}-{group}.1.bench"
            for direction, pair in enumerate([(left, right)] if comparison == "AH" else [(left, right), (right, left)]):
                stem = out / f"{comparison}-{group}-{direction}"
                with stem.with_suffix(".csv").open("wb") as csv_output, stem.with_suffix(".warnings").open("wb") as errors:
                    subprocess.run([fixtures / "benchstat", "-alpha", "0.01", "-format", "csv",
                                    f"base={pair[0]}", f"head={pair[1]}"], stdout=csv_output, stderr=errors, check=True)
                rows = significant_rows(stem.with_suffix(".csv"), keys, package, cpu)
                if comparison == "AH":
                    stats[group] = rows
                else:
                    controls[stem.name] = rows
    confirmed = sorted(stats[1].keys() & stats[2].keys())
    differences = {name(key): [timings[group, pair, "AH", 1][key] - timings[group, pair, "AH", 0][key]
                                for group in (1, 2) for pair in range(1, SAMPLES + 1)] for key in sorted(normal)}
    write(out / "verdict.json", {
        "timingThresholdPercent": TIME_THRESHOLD, "alpha": 0.01, "pairedSamplesPerGroup": SAMPLES,
        "controls": controls, "confirmedEquivalent": confirmed, "significantByGroup": stats,
        "elapsedOnly": True, "ordinaryPass": not confirmed and not any(controls.values()),
        "equivalentPairDeltasNs": differences,
        "candidateOnlyRotationSamples": rotation,
        "candidateOnlyRotationSummary": {
            key: {"medianNs": statistics.median(log["nsPerCorrectRotation"][key] for log in rotation),
                  "maximumNs": max(log["nsPerCorrectRotation"][key] for log in rotation)}
            for key in rotation[0]["nsPerCorrectRotation"]},
        "baselineRotationOracle": "old identity on connection 1, excluded from timing comparison",
        "prehistory": "both wire modes completed all equivalent trials before any changed trial",
    })
    verify_sources(sdk, arms)
    need(not confirmed and not any(controls.values()), "same-side control or confirmed equivalent timing regression")


if __name__ == "__main__":
    mode, sdk, before, after, output, *extra = sys.argv[1:]
    need(sdk in ("typescript", "kotlin"), "unexpected performance runtime")
    arms = {"A": Path(before), "H": Path(after)}
    out = Path(output)
    if mode == "bind":
        out.mkdir(parents=True)
        bind(sdk, arms, out)
    else:
        need(mode == "measure" and len(extra) == 2, "wrong performance invocation")
        direct = ("pkg/lux/api", "pkg/lux/auth", "pkg/lux/luvia", "pkg/lux/rpc")
        runtime = MANIFEST["gatewayRuntimeObjects"]
        linked = (out / "gateway-package-trees.tsv").read_text(encoding="utf-8").splitlines()
        need(linked == [f"{path}\t{runtime[path]}" for path in direct], "gateway did not resolve the current Go packages")
        benchmark(sdk, arms, out, *(Path(location) for location in extra))
