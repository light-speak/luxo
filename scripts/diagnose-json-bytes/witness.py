"""Attribute #158 JSON Bytes timing on the original native host."""
import json
import os
from collections import Counter
from hashlib import sha256
from pathlib import Path
import re
import shlex
import subprocess
import sys
from tempfile import TemporaryDirectory

PACKAGE = "pkg/lux/api"
IMPORT = "github.com/light-speak/luxo/" + PACKAGE
PROFILE = "api-canonical-json"
BINARY = "pkg-lux-api-api-canonical-json.test"
DIAGNOSTIC_PARENT = "65489fd0142ca4b653d20f018577a6e2f01826b2"
ALIGNMENT = "-funcalign=64"
PROFILE_SHA = "f9c4c57d865d0038632086c464bc9e502b709b5229827d83513b4def8a73cccd"
ARMS = {
    "A": ("8266b3dabe2e7111dbe747d14e41c890634a8815", "c357fdcee306dc12c8e3b08ba3aa4a9e718c61c2", ".tmp/json-bytes-base"),
    "H": ("fa8167da4d4606686e560838fb455c75bc72bc95", "5fc01b36fa8a300475ff84a8e367e58233c234db", ".tmp/json-bytes-head"),
}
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
    {
        "variantTree": "a012974ffdccaf594b36636df65607a0aa725853",
        "run": 46189823045,
        "attempt": 1,
        "artifacts": {
            "15281672215": "03532277e7285f2848c3a91188ab24c299730fbb017ff7b17b58fe3d20f6e258",
            "15281487723": "60a166e55d8e3330a396a0153f51e7a6e34f785ee2b966f7464ea6994d15e15c",
            "15281597336": "a1d83ce815836d1461400f62b78a45cf61359db4902de62545467e071232968d",
        },
    },
]
FIXTURE = "5983133bb9d0b47625b0242f8ff35ee9b7c40afd"
SELECTOR = "^BenchmarkCanonicalJSONBytes$"
SAMPLES = ("empty", "small", "escaped", "long72KB", "escaped4096", "list0", "list1", "list128", "escapedList128")
NAMES = {f"BenchmarkCanonicalJSONBytes/{name}/{operation}-2"
         for name in SAMPLES for operation in ("decode", "canonical")}
PAIR_CODES = ("AA", "HH", "AH")
MODES = ("stock", "aligned")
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
TESTS = {
    "TestJSONBytesParametersRequireBase64Strings",
    "TestJSONBytesParametersPreserveOwnedValues",
    "TestJSONBytesParametersRejectIncompleteValues",
    "TestJSONBytesParametersPreserveNullableAndMissing",
    "TestJSONBytesListValuesAreIndependent",
    "TestJSONBytesParametersPreserveCanonicalWire",
    "TestJSONBytesListCountBoundary",
}
CONTROLS = {f"{arm}.{group}{side}" for arm in ("AA", "HH")
            for group in (1, 2) for side in ("", ".reverse")}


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


def bind_arms():
    roots = {}
    for tag, (commit, tree, directory) in ARMS.items():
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


def normalize_link_args(args, mode):
    check(args and Path(args[0]).is_absolute() and Path(args[0]).name == "link", "wrong linker executable")
    check(args.count("-o") == args.count("-importcfg") == 1 and "testing.testBinary=1" in args,
          "wrong test link options")
    output, importcfg = (args.index(flag) + 1 for flag in ("-o", "-importcfg"))
    check(max(output, importcfg) < len(args) and Path(args[output]).name == "api.test"
          and Path(args[importcfg]).name == "importcfg.link", "wrong linked test or importcfg")
    archive = Path(args[-1]).name
    check(archive == "_pkg_.a" or re.fullmatch(r"[0-9a-f]{64}-d", archive), "wrong test archive")
    aligned = [arg for arg in args if arg.startswith(("-funcalign", "--funcalign"))]
    check(aligned == ([ALIGNMENT] if mode == "aligned" else []), "unexpected actual linker alignment")
    return [arg for index, arg in enumerate(args) if index not in {output, importcfg, len(args) - 1}
            and not arg.startswith("-buildid=") and arg != ALIGNMENT]


def link_args(trace, linker, mode):
    commands = []
    for line in trace.splitlines():
        if str(linker) not in line:
            continue
        args = shlex.split(line)
        if args[:1] == ["GOROOT="]:
            args.pop(0)
        if args[:1] == [str(linker)]:
            commands.append(args)
    check(len(commands) == 1, "expected one actual test linker invocation")
    normalize_link_args(commands[0], mode)
    return commands[0]


def check_link_pair(root, tag):
    one, two = (json.loads((root / mode / (tag + ".link.json")).read_bytes()) for mode in MODES)
    check(normalize_link_args(one, "stock") == normalize_link_args(two, "aligned"),
          f"{tag} stock and aligned link commands differ outside alignment")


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


def link_flags(mode):
    return "-ldflags=" + ALIGNMENT if mode == "aligned" else ""


def compile_binary(benchrun, root, directory, tag, mode, env, out):
    directory.mkdir()
    binary = directory / BINARY
    work_env = dict(env, GOWORK=str(root / "go.work"))
    expected = STOCK_MODULES[tag]
    modules = dependencies(root, work_env)
    check(modules == expected, f"{mode}/{tag} dependency closure differs")
    file_json(out / (tag + ".dependencies.json"), modules)
    profile = "compile-performance-baseline" if tag == "A" else "compile-performance"
    linker = Path(command("go", "env", "GOTOOLDIR", env=env).decode().strip()) / "link"
    trace = directory / "build.trace"
    with trace.open("wb") as log:
        build = subprocess.run([benchrun, profile, root, directory, PACKAGE, PROFILE], cwd=root,
                               env=dict(work_env, GOFLAGS=("-x " + link_flags(mode)).rstrip()),
                               stdout=log, stderr=subprocess.STDOUT, timeout=180)
    raw = trace.read_text(errors="replace")
    try:
        check(build.returncode == 0, f"{mode}/{tag} benchrun compilation failed")
        actual = link_args(raw, linker, mode)
    except (RuntimeError, ValueError):
        (out / (tag + ".build.log")).write_text(raw[-32000:])
        raise
    file_json(out / (tag + ".link.json"), actual)
    (out / (tag + ".build.log")).write_text(shlex.join(actual) + "\n")
    trace.unlink()
    buildinfo = command("go", "version", "-m", binary)
    linked = dict(re.findall(r"^\tdep\t(\S+)\t(\S+)", buildinfo.decode(), re.M))
    check(linked == expected, f"{mode}/{tag} linked dependency closure differs")
    (out / (tag + ".buildinfo")).write_bytes(buildinfo)
    functions = (r"BenchmarkCanonicalJSONBytes|jsonutil\.(parseBase64|ParseBase64Array|parseArrayReader\[go\.shape\.\[\]uint8\])"
                 r"|decodeJSONBytesParam|jsonParamValue|encodeJSONRequestParams|prepareJSONRequest"
                 r"|encoding/json/jsontext\.Value\.IsValid|encoding/base64\.\(\*Encoding\)\.Decode")
    assembly = command("go", "tool", "objdump", "-s", functions, binary)
    for name in (b"jsonutil.parseBase64", b"jsonutil.ParseBase64Array", b"jsonParamValue", b"prepareJSONRequest"):
        check(name in assembly, f"{mode}/{tag} missing assembly for {name.decode()}")
    (out / (tag + ".asm")).write_bytes(assembly)
    return binary, sha256(binary.read_bytes()).hexdigest()


def check_wire(raw):
    passed = re.findall(rb"^--- PASS: (TestJSONBytes\w+) \(", raw, re.M)
    check(Counter(name.decode() for name in passed) == Counter(dict.fromkeys(TESTS, 1)),
          "missing or duplicated JSON Bytes correctness result")


def run_wire(root, mode, env):
    selector = "^(" + "|".join(sorted(TESTS)) + ")$"
    raw = command("go", "test", "-run=" + selector, "-v", "-count=1", "./" + PACKAGE, cwd=root,
                  env=dict(env, GOWORK=str(root / "go.work"), GOFLAGS=link_flags(mode)))
    check_wire(raw)
    return raw


def validate_samples(raw, budget, count):
    text = raw.decode().rstrip()
    samples = text.split("\nPASS")
    check(len(samples) == count + 1 and not samples[-1], "missing or duplicated benchmark process")
    expected = ["goos: linux", "goarch: amd64", f"pkg: {IMPORT}", f"cpu: {CPU}"]
    rows = re.compile(r"^(Benchmark\S+)\s+(\d+)\s+\S+ ns/op\s+\S+ B/op\s+\S+ allocs/op$", re.M)
    for item in samples[:-1]:
        lines = item.strip().splitlines()
        check([line.rstrip() for line in lines[:4]] == expected, "wrong native sample metadata")
        entries = rows.findall(item)
        check(Counter(name for name, _ in entries) == Counter(dict.fromkeys(NAMES, 1))
              and len(lines) == 4 + len(NAMES), "benchmark inventory differs")
        check(all((int(n) == 1 if budget == "1x" else int(n) > 1) for _, n in entries),
              "wrong iteration budget")


def sample(binary, directory, budget):
    raw = command(binary, "-test.run=^$", "-test.bench=" + SELECTOR, "-test.benchmem",
                  "-test.benchtime=" + budget, "-test.count=1", "-test.cpu=2", cwd=directory)
    validate_samples(raw, budget, 1)
    return raw


def schedule():
    order = []
    for group in (1, 2):
        for index in range(10):
            offset = index % len(PAIR_CODES)
            codes = PAIR_CODES[offset:] + PAIR_CODES[:offset]
            modes = MODES if (index + group) % 2 else MODES[::-1]
            sides = (0, 1) if (index + group) % 2 else (1, 0)
            for label in codes:
                for mode in modes:
                    for side in sides:
                        order.append([group, index + 1, mode, label, ("left", "right")[side], label[side]])
    return order


def collect(bins, roots, out):
    order = schedule()
    check(len(order) == 240, "incomplete process schedule")
    for group, _, mode, label, side, tag in order:
        with (out / mode / f"{label}.{group}.{side}.raw").open("ab") as log:
            log.write(sample(bins[mode][tag], roots[tag] / PACKAGE, "200ms"))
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



def hashes(folder):
    return {item.relative_to(folder).as_posix(): sha256(item.read_bytes()).hexdigest()
            for item in folder.rglob("*") if item.is_file() and item not in (folder / "host.json", folder / "binding.json")}


def binding(host, binaries):
    return {"host": host, "go": GO, "inputs": {tag: list(arm) for tag, arm in ARMS.items()},
            "binaries": binaries, "diagnostic": os.environ["GITHUB_SHA"],
            "workflowRun": os.environ["GITHUB_RUN_ID"], "workflowAttempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "fixture": FIXTURE, "benchmarkNames": sorted(NAMES),
            "compileFlags": {mode: link_flags(mode) for mode in MODES},
            "priorCompactWitness": {"run": 46192403418, "attempt": 2, "artifact": 15283500147,
                                    "sha256": "600c7d77b270e5f05c71ac45b765835c3b520c9326948d48bf295a6e3a388902"},
            "previousRejectedVariants": REJECTED_VARIANTS}


def validate_receipt(folder, host):
    proof = json.loads((folder / "binding.json").read_bytes())
    binaries = proof["binaries"]
    check(binaries.keys() == set(MODES) and all(arms.keys() == ARMS.keys() and
          all(re.fullmatch(r"[0-9a-f]{64}", digest) for digest in arms.values()) for arms in binaries.values()),
          "wrong measured binary inventory")
    expected = binding(host, binaries)
    check({key: value for key, value in proof.items() if key != "files"} == expected, "wrong native witness binding")
    check(proof["files"] == hashes(folder), "native witness file digest differs")
    check(json.loads((folder / "order.json").read_bytes()) == schedule(), "wrong process order or count")
    check(sha256((folder / "benchmark-compile-profile.txt").read_bytes()).hexdigest() == PROFILE_SHA, "wrong stock profile")
    check(all(binaries["stock"][tag] != binaries["aligned"][tag] for tag in ARMS), "alignment binary unchanged")
    for tag in ARMS:
        check_link_pair(folder, tag)
    statuses = {}
    for mode in MODES:
        measured = folder / mode
        for tag in ARMS:
            dep = json.loads((measured / (tag + ".dependencies.json")).read_bytes())
            expected = STOCK_MODULES[tag]
            check(dep == expected, "wrong dependency receipt")
            buildinfo = (measured / (tag + ".buildinfo")).read_text()
            check(dict(re.findall(r"^\tdep\t(\S+)\t(\S+)", buildinfo, re.M)) == expected,
                  "wrong linked dependency receipt")
            check_wire((measured / (tag + ".wire")).read_bytes())
            validate_samples((measured / (tag + ".inventory")).read_bytes(), "1x", 1)
            check(all((measured / (tag + ext)).is_file() for ext in (".build.log", ".buildinfo", ".asm")),
                  "missing native build evidence")
        expected_raw = {f"{code}.{group}.{side}.raw" for code in PAIR_CODES for group in (1, 2) for side in ("left", "right")}
        check({path.name for path in measured.glob("*.raw")} == expected_raw, "wrong timed sample set")
        for raw in expected_raw:
            validate_samples((measured / raw).read_bytes(), "200ms", 10)
        expected_csv = {f"{key}.csv" for key in CONTROLS} | {"AH.1.csv", "AH.2.csv"}
        check({path.name for path in measured.glob("*.csv")} == expected_csv, "wrong comparison table set")
        gates = json.loads((measured / "status.json").read_bytes())
        check(gates.keys() == CONTROLS | {"AH"} and all(type(code) is int and code in (0, 1) for code in gates.values()),
              "wrong native gate set")
        for key, code in gates.items():
            terminal = (measured / (key + ".gate")).read_text().splitlines()[-1]
            if code == 0:
                check(terminal.startswith("performance gate passed:"), "native gate status differs")
            else:
                check("performance gate rejected" in terminal or "requires confirmation for" in terminal,
                      "native gate status differs")
        check(all(gates[key] == 0 for key in CONTROLS), "native same-binary control failed")
        statuses[mode] = gates["AH"]
    return statuses


def run():
    home = Path.cwd()
    out = home / ".tmp/json-bytes-result"
    host = native_host()
    check(host["matched"] and os.environ.get("RUNNER_KIND") == "github-hosted", "not a matched hosted runner")
    check(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
          and os.environ.get("GITHUB_REF") == "refs/heads/diagnostics/pr158-json-bytes"
          and os.environ.get("GITHUB_EVENT_NAME") == "push", "unexpected workflow")
    check(command("git", "rev-parse", "HEAD", cwd=home).decode().strip() == os.environ["GITHUB_SHA"],
          "wrong native workflow checkout")
    check(command("git", "show", "-s", "--format=%P", "HEAD", cwd=home).decode().strip() == DIAGNOSTIC_PARENT,
          "unexpected diagnostic parent")
    check(len(NAMES) == 18, "wrong benchmark inventory")
    roots = bind_arms()
    with TemporaryDirectory(prefix="json-bytes.", dir=out.parent) as temporary:
        work = Path(temporary)
        env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOMAXPROCS="2",
                   TMPDIR=temporary, GOTMPDIR=temporary)
        goenv = json.loads(command("go", "env", "-json", *GO, env=env))
        check(goenv == GO, "wrong native build environment")
        benchrun, gate, stat = work / "benchrun", work / "benchgate", work / "benchstat"
        for target in (benchrun, gate):
            command("go", "build", "-o", target, "./scripts/" + target.name, cwd=roots["H"], env=env)
        command("go", "install", "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70",
                cwd=roots["H"], env=dict(env, GOBIN=temporary))
        profile = command(benchrun, "performance-profile")
        check(sha256(profile).hexdigest() == PROFILE_SHA, "different compile profile")
        (out / "benchmark-compile-profile.txt").write_bytes(profile)
        bins, identities = {}, {}
        for mode in MODES:
            target = out / mode
            target.mkdir()
            bins[mode], identities[mode] = {}, {}
            for tag, root in roots.items():
                binary, digest = compile_binary(benchrun, root, work / f"{mode}-{tag}", tag, mode, env, target)
                bins[mode][tag], identities[mode][tag] = binary, digest
                (target / (tag + ".inventory")).write_bytes(sample(binary, root / PACKAGE, "1x"))
                (target / (tag + ".wire")).write_bytes(run_wire(root, mode, env))
        for tag, root in roots.items():
            check(not command("git", "status", "--porcelain", cwd=root).strip(), f"{tag} checkout changed")
        for tag in ARMS:
            check_link_pair(out, tag)
        check(all(identities["stock"][tag] != identities["aligned"][tag] for tag in ARMS), "alignment binary unchanged")
        collect(bins, roots, out)
        for mode in MODES:
            evaluate(stat, gate, out / mode)
        proof = binding(host, identities)
        proof["files"] = hashes(out)
        file_json(out / "binding.json", proof)
        print(validate_receipt(out, host))


def summarize(folder):
    receipts = sorted(folder.glob("*/host.json"))
    check(len(receipts) == 5, "incomplete runner evidence")
    boots = set()
    outcomes = []
    for receipt in receipts:
        host = json.loads(receipt.read_bytes())
        if not host["matched"]:
            continue
        boot = host["boot"]
        check(host["model"] == CPU and boot not in boots, "wrong or duplicate matched host")
        boots.add(boot)
        outcomes.append({"boot": boot, **validate_receipt(receipt.parent, host)})
    check(bool(outcomes), "no native EPYC 7763 runner was assigned")
    print(json.dumps({"matched": outcomes}, indent=2))


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "summarize":
        summarize(Path(sys.argv[2]))
    elif sys.argv[1:] == ["probe"]:
        print(json.dumps(native_host()))
    else:
        check(sys.argv[1:] == ["native"], "expected probe, native or summarize")
        run()
