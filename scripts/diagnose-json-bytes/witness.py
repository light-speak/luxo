"""Compare stock #158 JSON Bytes samples and the bounded scalar decoder."""
import json
import os
from collections import Counter
from base64 import b64decode
from hashlib import sha256
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

PACKAGE = "pkg/lux/api"
IMPORT = "github.com/light-speak/luxo/" + PACKAGE
PROFILE = "api-canonical-json"
BINARY = "pkg-lux-api-api-canonical-json.test"
PROFILE_SHA = "f9c4c57d865d0038632086c464bc9e502b709b5229827d83513b4def8a73cccd"
ARMS = {
    "A": ("8266b3dabe2e7111dbe747d14e41c890634a8815", "c357fdcee306dc12c8e3b08ba3aa4a9e718c61c2", ".tmp/json-bytes-base"),
    "H": ("fa8167da4d4606686e560838fb455c75bc72bc95", "5fc01b36fa8a300475ff84a8e367e58233c234db", ".tmp/json-bytes-head"),
}
VARIANT_TREE = "8ef7db653ad562d4480bdfc0caa00c339c2a605f"
VARIANT_PATCH = "46b90ed70efc0e7e89cc4eb05d85987e9795f5b16ed8b08a4c272c2bc3caa077"
VARIANT_PATHS = ["pkg/lux/jsonutil/scalar.go", "pkg/lux/jsonutil/scalar_test.go"]
REJECTED_VARIANTS = [
    {
        "variantTree": "eb926cff96401850d7e45866f75b5c3c823cf3f8",
        "run": 46180413180,
        "attempt": 2,
        "artifact": 15278805345,
        "artifactSHA256": "eba422a50e3c63ea7addad5a9fd1100ee0610b4aab8059733a95c2517fd1d32f",
        "confirmedTiming": ["CanonicalJSONBytes/escaped/decode-2", "CanonicalJSONBytes/list0/decode-2"],
    },
    {
        "variantTree": "35223c3feef104ea8a7f1a3eea79edb1d7d9f32c",
        "run": 46184335298,
        "attempt": 1,
        "artifact": 15279935919,
        "artifactSHA256": "eec37601e79684759d7a1557976da46a2c06c59a8483d7e42f3121b9622b2975",
        "confirmedTiming": ["CanonicalJSONBytes/escaped/decode-2", "CanonicalJSONBytes/list0/decode-2"],
    },
    {
        "variantTree": "d8725ea4e396026d4738d4789b0ff2b27f10076a",
        "run": 46187249697,
        "attempt": 1,
        "artifact": 15281131213,
        "artifactSHA256": "0c91e59e3ded6b3b62393c5ef617bda38a5fb19827546f8d180b7bcfa636c82f",
        "confirmedTiming": [
            "CanonicalJSONBytes/escaped/decode-2",
            "CanonicalJSONBytes/escapedList128/canonical-2",
            "CanonicalJSONBytes/escapedList128/decode-2",
            "CanonicalJSONBytes/list128/canonical-2",
            "CanonicalJSONBytes/list128/decode-2",
        ],
    },
]
FIXTURE = "5983133bb9d0b47625b0242f8ff35ee9b7c40afd"
SELECTOR = "^BenchmarkCanonicalJSONBytes$"
SAMPLES = ("empty", "small", "escaped", "long72KB", "escaped4096", "list0", "list1", "list128", "escapedList128")
NAMES = {f"BenchmarkCanonicalJSONBytes/{name}/{operation}-2"
         for name in SAMPLES for operation in ("decode", "canonical")}
PAIR_CODES = ("AA", "HH", "CC", "AH", "AC", "HC")
CPU = "AMD EPYC 7763 64-Core Processor"
GO = {"GOVERSION": "go1.27.4", "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1", "GOAMD64": "v1"}
COMMON_MODULES = {
    "github.com/google/uuid": "v1.6.0",
    "github.com/shopspring/decimal": "v1.4.0",
    "gopkg.in/yaml.v3": "v3.0.1",
    "nhooyr.io/websocket": "v1.8.17",
}
STOCK_MODULES = {
    "A": COMMON_MODULES | {"golang.org/x/net": "v0.58.0", "golang.org/x/text": "v0.41.0"},
    "H": COMMON_MODULES | {"golang.org/x/net": "v0.63.0", "golang.org/x/text": "v0.44.0"},
}
STOCK_MODULES["C"] = STOCK_MODULES["H"]
CHECK_TESTS = {
    "pkg/lux/jsonutil": {"TestParseBase64", "TestParseBase64Array"},
    PACKAGE: {
        "TestJSONBytesParametersRequireBase64Strings", "TestJSONBytesParametersPreserveOwnedValues",
        "TestJSONBytesParametersRejectIncompleteValues", "TestJSONBytesParametersPreserveNullableAndMissing",
        "TestJSONBytesListValuesAreIndependent", "TestJSONBytesParametersPreserveCanonicalWire",
        "TestJSONBytesListCountBoundary",
    },
}
BOUNDARY_TEST = "TestParseBase64PaddedQuantumBoundary"


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def command(*args, cwd=None, env=None, stderr=None):
    return subprocess.check_output(args, cwd=cwd, env=env, stderr=stderr, timeout=180)


def file_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def native_host():
    cpu = {line.partition(":")[2].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
           if line.startswith("model name")}
    check(len(cpu) == 1, "native host has inconsistent CPU labels")
    model, = cpu
    matched = (model == CPU and os.cpu_count() == 4
               and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines())
    return {"model": model, "matched": matched, "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip()}


def bind_arms(tags=ARMS):
    roots = {}
    for tag in tags:
        commit, tree, directory = ARMS[tag]
        root = Path(directory).resolve()
        identity = command("git", "rev-parse", "HEAD", "HEAD^{tree}", cwd=root).decode().splitlines()
        check(identity == [commit, tree], f"{tag} source identity mismatch")
        check(not command("git", "status", "--porcelain", cwd=root).strip(), f"{tag} checkout is dirty")
        fixture = command("git", "rev-parse", f"HEAD:{PACKAGE}/binary_bench_test.go", cwd=root)
        check(fixture.decode().strip() == FIXTURE, f"{tag} benchmark fixture differs")
        command("sh", "scripts/setup-modules.sh", ".", cwd=root)
        (root / ".tmp").mkdir()
        roots[tag] = root
    return roots


def bind_candidate(root, work):
    check(command("git", "rev-parse", "HEAD", "HEAD^{tree}", cwd=root).decode().splitlines() == list(ARMS["H"][:2]),
          "variant checkout is not the immutable published head")
    check(not command("git", "status", "--porcelain", cwd=root).strip(), "variant checkout is dirty")
    data = b64decode(Path(__file__).with_name("product.patch.b64").read_text().strip(), validate=True)
    check(sha256(data).hexdigest() == VARIANT_PATCH, "wrong JSON Bytes patch")
    patch = work / "product.patch"
    patch.write_bytes(data)
    command("git", "apply", "--index", "--binary", patch, cwd=root)
    check(command("git", "write-tree", cwd=root).decode().strip() == VARIANT_TREE,
          "JSON Bytes candidate tree differs")
    changed = command("git", "diff", "--cached", "--name-only", cwd=root).decode().splitlines()
    check(changed == VARIANT_PATHS, "wrong product diff")
    fixture = command("git", "rev-parse", f":{PACKAGE}/binary_bench_test.go", cwd=root)
    check(fixture.decode().strip() == FIXTURE, "candidate benchmark fixture differs")
    command("sh", "scripts/setup-modules.sh", ".", cwd=root)
    (root / ".tmp").mkdir()


def dependencies(root, env):
    data = command("go", "list", "-mod=readonly", "-deps", "-json", "./" + PACKAGE, cwd=root, env=env).decode().strip()
    modules = {}
    decoder = json.JSONDecoder()
    while data:
        package, end = decoder.raw_decode(data)
        check(not package.get("Error") and not package.get("DepsErrors"), "invalid dependency inventory")
        module = package.get("Module")
        if module and "Version" in module:
            modules[module["Path"]] = module["Version"]
        data = data[end:].lstrip()
    return modules


def compile_binary(benchrun, root, directory, arm, env, out):
    mode = "compile-performance-baseline" if arm == "A" else "compile-performance"
    with (out / (arm + ".build.log")).open("wb") as errors:
        command(benchrun, mode, root, directory, PACKAGE, PROFILE, cwd=root, env=env, stderr=errors)
    binary = directory / BINARY
    (out / (arm + ".buildinfo")).write_bytes(command("go", "version", "-m", binary))
    env = dict(env, GOWORK=str(root / "go.work"))
    closure = dependencies(root, env)
    check(closure == STOCK_MODULES[arm], f"{arm} dependency closure differs")
    file_json(out / (arm + ".dependencies.json"), closure)
    deps = command("go", "list", "-m", "all", cwd=root, env=env)
    (out / (arm + ".modules")).write_bytes(deps)
    functions = "BenchmarkCanonicalJSONBytes|jsonutil\\.(parseBase64|ParseBase64|decodeShortPlainBase64)|decodeJSONBytesParam"
    assembly = command("go", "tool", "objdump", "-s", functions, binary)
    check(bool(assembly), "no matching symbols")
    (out / (arm + ".asm")).write_bytes(assembly)
    return binary, sha256(binary.read_bytes()).hexdigest()


def sample(binary, directory, budget, cpu=None):
    raw = command(binary, "-test.run=^$", "-test.bench=" + SELECTOR, "-test.benchmem",
                  "-test.benchtime=" + budget, "-test.count=1", "-test.cpu=2", cwd=directory)
    output = raw.decode()
    rows = re.findall(r"^(Benchmark\S+)\s+\d+\s+\S+ ns/op\s+\S+ B/op\s+\S+ allocs/op$", output, re.M)
    check(Counter(rows) == Counter(dict.fromkeys(NAMES, 1)) and output.rstrip().endswith("\nPASS"),
          f"{binary.name} benchmark inventory differs")
    if cpu:
        headers = ("goos: ", "goarch: ", "pkg: ", "cpu: ")
        lines = [line for line in output.splitlines() if line.startswith(headers)]
        # The x86 CPUID brand string can pad the model to 48 bytes.
        if lines and lines[-1].startswith("cpu: "):
            lines[-1] = lines[-1].rstrip(" ")
        expected = ["goos: linux", "goarch: amd64", f"pkg: {IMPORT}", f"cpu: {cpu}"]
        check(lines == expected, f"wrong native sample metadata: {lines!r}")
    return raw


def collect(bins, roots, cpu, out):
    order = []
    for group in (1, 2):
        for index in range(10):
            offset = index % len(PAIR_CODES)
            codes = PAIR_CODES[offset:] + PAIR_CODES[:offset]
            for label in codes:
                slots = (0, 1) if (index + group) % 2 else (1, 0)
                for slot in slots:
                    tag, side = label[slot], ("left", "right")[slot]
                    with (out / f"{label}.{group}.{side}.raw").open("ab") as log:
                        log.write(sample(bins[tag], roots[tag] / PACKAGE, "200ms", cpu))
                    order.append((group, index + 1, label, side, tag))
    check(len(order) == 40 * len(PAIR_CODES), "incomplete process schedule")
    file_json(out / "order.json", order)


def evaluate(benchstat, gate, out):
    options = ["-alpha", "0.01", "-filter", ".unit:(sec/op OR B/op OR allocs/op)", "-format", "csv"]
    warning = out / "benchstat-stderr.log"
    statuses = {}
    with warning.open("wb") as errors:
        for label in PAIR_CODES:
            for group in (1, 2):
                left, right = [out / f"{label}.{group}.{side}.raw" for side in ("left", "right")]
                check(all(path.read_text().splitlines().count("PASS") == 10 for path in (left, right)),
                      "incomplete samples")
                variants = [("", left, right)]
                if label[0] == label[1]:
                    variants.append((".reverse", right, left))
                for ending, a, b in variants:
                    result = command(benchstat, *options, f"base={a}", f"head={b}", stderr=errors)
                    (out / f"{label}.{group}{ending}.csv").write_bytes(result)
    for label in PAIR_CODES:
        variants = [("", ("1", "2"))] if label[0] != label[1] else [
            (f".{group}{ending}", (f"{group}{ending}",))
            for group in (1, 2) for ending in ("", ".reverse")
        ]
        for suffix, groups in variants:
            result = subprocess.run([gate, *(out / f"{label}.{group}.csv" for group in groups)],
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=30)
            record = result.stdout.decode()
            check(result.returncode == 0 or (
                result.returncode == 1 and ("confirmed performance regression:" in record
                                            or "requires confirmation for" in record)), record)
            (out / f"{label}{suffix}.gate").write_text(record)
            statuses[label + suffix] = result.returncode
    file_json(out / "status.json", statuses)


def go_environment(env):
    return json.loads(command("go", "env", "-json", *GO, env=env))


def hosted_revision(home):
    check(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
          and os.environ.get("GITHUB_REF") == "refs/heads/diagnostics/pr158-json-bytes", "unexpected workflow")
    revision = command("git", "rev-parse", "HEAD", cwd=home).decode().strip()
    check(revision == os.environ.get("GITHUB_SHA"), "wrong native workflow checkout")
    return revision


def check_test_results(raw, cases):
    expected = {(IMPORT.removesuffix(PACKAGE) + package, name) for package, names in cases.items() for name in names}
    results = [json.loads(line) for line in raw.splitlines()]
    passed = Counter((row.get("Package"), row["Test"]) for row in results
                     if row.get("Action") == "pass" and "Test" in row)
    check(passed == dict.fromkeys(expected, 1), f"wrong focused Go tests: {passed!r}")


def scalar_cases(tag):
    cases = {package: set(names) for package, names in CHECK_TESTS.items()}
    if tag == "C":
        cases["pkg/lux/jsonutil"].add(BOUNDARY_TEST)
    return cases


def scalar_binding(revision):
    return {"H": list(ARMS["H"]), "C": VARIANT_TREE, "variantPatchSHA256": VARIANT_PATCH,
            "diagnostic": revision, "go": GO, "boundaryTest": BOUNDARY_TEST}


def verify_scalar_receipt(folder):
    check(json.loads((folder / "binding.json").read_bytes()) == scalar_binding(os.environ["GITHUB_SHA"]),
          "wrong signed scalar check binding")
    for tag in ("H", "C"):
        check_test_results((folder / f"{tag}.race.jsonl").read_bytes(), scalar_cases(tag))
        check((folder / f"{tag}.vet.log").is_file(), f"missing {tag} vet log")


def scalar_checks():
    home = Path.cwd()
    out = home / ".tmp/json-bytes-checks"
    out.mkdir()
    revision = hosted_revision(home)
    roots = bind_arms(("H",))
    roots["C"] = home / ".tmp/json-bytes-candidate"
    with TemporaryDirectory(prefix="json-bytes-checks.", dir=out.parent) as temporary:
        bind_candidate(roots["C"], Path(temporary))
        env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", TMPDIR=temporary, GOTMPDIR=temporary)
        goenv = go_environment(env)
        check(goenv == GO, "wrong hosted scalar check environment")
        for tag, root in roots.items():
            cases = scalar_cases(tag)
            tests = "^(" + "|".join(sorted(set.union(*cases.values()))) + ")$"
            targets = ["./" + package for package in cases]
            work_env = dict(env, GOWORK=str(root / "go.work"))
            raw = out / f"{tag}.race.jsonl"
            with raw.open("wb") as log, (out / f"{tag}.race.stderr.log").open("wb") as errors:
                subprocess.run(["go", "test", "-race", "-count=1", "-json", "-run", tests, *targets],
                               cwd=root, env=work_env, stdout=log, stderr=errors, timeout=360, check=True)
            check_test_results(raw.read_bytes(), cases)
            with (out / f"{tag}.vet.log").open("wb") as log:
                subprocess.run(["go", "vet", *targets], cwd=root, env=work_env, timeout=180,
                               stdout=log, stderr=subprocess.STDOUT, check=True)
    file_json(out / "binding.json", scalar_binding(revision))


def run(native):
    home = Path.cwd()
    out = home / ".tmp/json-bytes-result"
    out.mkdir(exist_ok=True)
    host = native_host() if native else {"model": None, "matched": False}
    if native:
        check(host["matched"] and os.environ.get("RUNNER_KIND") == "github-hosted", "not a matched hosted runner")
        hosted_revision(home)
    roots = bind_arms()
    with TemporaryDirectory(prefix="json-bytes.", dir=out.parent) as temporary:
        work = Path(temporary)
        new = home / ".tmp/json-bytes-candidate"
        bind_candidate(new, work)
        roots["C"] = new
        check(len(NAMES) == 18, "wrong benchmark inventory")
        env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOMAXPROCS="2",
                   TMPDIR=temporary, GOTMPDIR=temporary)
        goenv = go_environment(env)
        check(goenv["GOVERSION"] == GO["GOVERSION"], "wrong Go toolchain")
        benchrun = work / "benchrun"
        command("go", "build", "-o", benchrun, "./scripts/benchrun", cwd=roots["H"], env=env)
        profile = command(benchrun, "performance-profile")
        check(sha256(profile).hexdigest() == PROFILE_SHA, "different compile profile")
        (out / "benchmark-compile-profile.txt").write_bytes(profile)
        if native:
            check(goenv == GO, "wrong native build environment")
            gate, stat = work / "benchgate", work / "benchstat"
            command("go", "build", "-o", gate, "./scripts/benchgate", cwd=roots["H"], env=env)
            command("go", "install", "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70",
                    cwd=roots["H"], env=dict(env, GOBIN=temporary))
        target = out / "stock"
        target.mkdir()
        bins, identities = {}, {}
        for tag, root in roots.items():
            bins[tag], identities[tag] = compile_binary(benchrun, root, work / tag, tag, env, target)
        for tag in roots:
            (target / (tag + ".inventory")).write_bytes(sample(bins[tag], roots[tag] / PACKAGE, "1x", host["model"]))
        file_json(out / "binding.json", {"host": host, "go": goenv, "inputs": ARMS, "binaries": {"stock": identities},
                                         "diagnostic": os.environ.get("GITHUB_SHA"),
                                         "fixture": FIXTURE, "benchmarkNames": sorted(NAMES), "native": native,
                                         "variantTree": VARIANT_TREE, "variantPatchSHA256": VARIANT_PATCH,
                                         "variantPaths": VARIANT_PATHS, "compileProfileSHA256": PROFILE_SHA,
                                         "previousRejectedVariants": REJECTED_VARIANTS})
        if native:
            collect(bins, roots, host["model"], target)
            evaluate(stat, gate, target)
            gates = json.loads((target / "status.json").read_bytes())
            check(all(value == 0 for key, value in gates.items()
                      if key != "AH"), "a same-binary control or candidate comparison failed")


def summarize(folder):
    receipts = sorted(folder.glob("*/host.json"))
    check(len(receipts) == 5, "incomplete runner evidence")
    matched = 0
    for receipt in receipts:
        host = json.loads(receipt.read_bytes())
        if not host["matched"]:
            continue
        proof = json.loads((receipt.parent / "binding.json").read_bytes())
        check(host.get("model") == CPU and proof["host"] == host and proof["native"]
              and proof["diagnostic"] == os.environ["GITHUB_SHA"]
              and proof["variantTree"] == VARIANT_TREE and proof["variantPatchSHA256"] == VARIANT_PATCH
              and proof["variantPaths"] == VARIANT_PATHS and proof["compileProfileSHA256"] == PROFILE_SHA
              and proof["fixture"] == FIXTURE and proof["benchmarkNames"] == sorted(NAMES)
              and proof["inputs"] == {tag: list(arm) for tag, arm in ARMS.items()}
              and proof["go"] == GO, "wrong native witness binding")
        statuses = json.loads((receipt.parent / "stock/status.json").read_bytes())
        controls = {f"{arm}.{group}{side}" for arm in ("AA", "HH", "CC")
                    for group in (1, 2) for side in ("", ".reverse")}
        check(statuses.keys() == controls | {"AH", "AC", "HC"}
              and all(statuses[key] == 0 for key in controls | {"AC", "HC"}), "native witness rejected")
        matched += 1
    check(matched > 0, "no native EPYC 7763 runner was assigned")
    print(f"{matched} matched runner(s) passed both candidate comparisons and all same-binary controls")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "summarize":
        result = Path(sys.argv[2])
        verify_scalar_receipt(result / "scalar-checks")
        summarize(result)
    elif len(sys.argv) == 2 and sys.argv[1] == "probe":
        print(json.dumps(native_host()))
    elif len(sys.argv) == 2 and sys.argv[1] == "checks":
        scalar_checks()
    else:
        check(len(sys.argv) == 2 and sys.argv[1] in {"native", "smoke"}, "expected probe, checks, native, smoke or summarize")
        run(sys.argv[1] == "native")
