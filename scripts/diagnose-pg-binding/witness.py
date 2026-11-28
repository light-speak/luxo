"""Compare stock and 64-byte-aligned binaries for the same native binding inputs."""
import json
import os
from collections import Counter
from hashlib import sha256
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

PACKAGE = "pkg/lux/pg"
IMPORT = "github.com/light-speak/luxo/" + PACKAGE
ARMS = {
    "A": ("8e24a6e31e91bed664ae45a2e0a40308a3969d22", "4f87dc43f207102d2ec5094d9a6355ecfbbfe424", ".tmp/pg-binding-base"),
    "H": ("81afd8a27b2d629f0d32a8d9b0c6af701f8d01e4", "38e39b44cac95cbda85a0927f25819a27bd7364a", ".tmp/pg-binding-head"),
}
FIXTURE = "3f3c382acbfb6f17b05e89945d6906135041c431"
SELECTOR = "^BenchmarkBoundDatabaseQuery$/^(List128|ListPointer128)$|^BenchmarkDatabaseBinding$/^(Plain128|ListPointer128)$"
NAMES = {
    "BenchmarkBoundDatabaseQuery/List128-2",
    "BenchmarkBoundDatabaseQuery/ListPointer128-2",
    "BenchmarkDatabaseBinding/Plain128-2",
    "BenchmarkDatabaseBinding/ListPointer128-2",
}
PAIR_CODES = ("AA", "AH", "HH")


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
    matched = (model == "Intel(R) Xeon(R) 6975P-C" and os.cpu_count() == 4
               and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines())
    return {"model": model, "matched": matched, "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip()}


def bind_arms():
    roots = {}
    for tag, (commit, tree, directory) in ARMS.items():
        root = Path(directory).resolve()
        identity = command("git", "rev-parse", "HEAD", "HEAD^{tree}", cwd=root).decode().splitlines()
        check(identity == [commit, tree], f"{tag} source identity mismatch")
        check(not command("git", "status", "--porcelain", cwd=root).strip(), f"{tag} checkout is dirty")
        fixture = command("git", "rev-parse", f"HEAD:{PACKAGE}/duration_bind_bench_test.go", cwd=root)
        check(fixture.decode().strip() == FIXTURE, f"{tag} benchmark fixture differs")
        command("sh", "scripts/setup-modules.sh", ".", cwd=root)
        roots[tag] = root
    return roots


def compile_binary(root, binary, flags, env, out):
    env = dict(env, GOWORK=str(root / "go.work"), GOFLAGS=flags)
    command("go", "test", "-trimpath", "-c", "./" + PACKAGE, "-o", binary, cwd=root, env=env)
    (out / (binary.name + ".buildinfo")).write_bytes(command("go", "version", "-m", binary))
    deps = command("go", "list", "-m", "all", cwd=root, env=env)
    (out / (binary.name + ".modules")).write_bytes(deps)
    functions = "BenchmarkBoundDatabaseQuery|BenchmarkDatabaseBinding|queryBound|bindArguments|validateDuration"
    assembly = command("go", "tool", "objdump", "-s", functions, binary)
    check(bool(assembly), "no matching symbols")
    (out / (binary.name + ".asm")).write_bytes(assembly)
    return sha256(binary.read_bytes()).hexdigest()


def sample(binary, directory, budget, cpu=None):
    raw = command(binary, "-test.run=^$", "-test.bench=" + SELECTOR, "-test.benchmem",
                  "-test.benchtime=" + budget, "-test.count=1", "-test.cpu=2", cwd=directory)
    output = raw.decode()
    rows = re.findall(r"^(Benchmark\S+)\s+\d+\s+\S+ ns/op\s+\S+ B/op\s+\S+ allocs/op$", output, re.M)
    check(Counter(rows) == Counter(dict.fromkeys(NAMES, 1)) and output.rstrip().endswith("\nPASS"),
          f"{binary.name} benchmark inventory differs")
    if cpu:
        check(f"goos: linux\ngoarch: amd64\npkg: {IMPORT}\ncpu: {cpu}\n" in output, "wrong native sample")
    return raw


def collect(bins, roots, cpu, out):
    order = []
    for group in (1, 2):
        for index in range(10):
            codes = PAIR_CODES[index % 3:] + PAIR_CODES[:index % 3]
            for label in codes:
                slots = (0, 1) if (index + group) % 2 else (1, 0)
                for slot in slots:
                    tag, side = label[slot], ("left", "right")[slot]
                    with (out / f"{label}.{group}.{side}.raw").open("ab") as log:
                        log.write(sample(bins[tag], roots[tag] / PACKAGE, "200ms", cpu))
                    order.append((group, index + 1, label, side, tag))
    check(len(order) == 120, "incomplete process schedule")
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
                if label != "AH":
                    variants.append((".reverse", right, left))
                for ending, a, b in variants:
                    result = command(benchstat, *options, f"base={a}", f"head={b}", stderr=errors)
                    (out / f"{label}.{group}{ending}.csv").write_bytes(result)
    for label in PAIR_CODES:
        variants = [("", ("1", "2"))] if label == "AH" else [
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


def run(native):
    home = Path.cwd()
    out = home / ".tmp/pg-binding-result"
    out.mkdir(exist_ok=True)
    host = native_host() if native else {"model": None, "matched": False}
    if native:
        check(host["matched"] and os.environ.get("RUNNER_KIND") == "github-hosted", "not a matched hosted runner")
        check(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
              and os.environ.get("GITHUB_REF") == "refs/heads/diagnostics/pg-binding-attribution", "unexpected workflow")
    roots = bind_arms()
    with TemporaryDirectory(prefix="pg-binding.", dir=out.parent) as temporary:
        work = Path(temporary)
        env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOMAXPROCS="2",
                   TMPDIR=temporary, GOTMPDIR=temporary)
        goenv = json.loads(command("go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOAMD64", env=env))
        check(goenv["GOVERSION"] == "go1.27.4", "wrong Go toolchain")
        if native:
            check(goenv == {"GOVERSION": "go1.27.4", "GOOS": "linux", "GOARCH": "amd64",
                            "CGO_ENABLED": "1", "GOAMD64": "v1"}, "wrong native build environment")
            gate, stat = work / "benchgate", work / "benchstat"
            command("go", "build", "-o", gate, "./scripts/benchgate", cwd=roots["H"], env=env)
            command("go", "install", "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70",
                    cwd=roots["H"], env=dict(env, GOBIN=temporary))
        identities = {}
        for mode, flags in (("stock", ""), ("aligned", "-ldflags=-funcalign=64")) if native else (("stock", ""),):
            target = out / mode
            target.mkdir()
            bins = {tag: work / f"{tag}.{mode}.test" for tag in ARMS}
            identities[mode] = {tag: compile_binary(roots[tag], bins[tag], flags, env, target) for tag in ARMS}
            for tag in ARMS:
                (target / (tag + ".inventory")).write_bytes(sample(bins[tag], roots[tag] / PACKAGE, "1x", host["model"]))
            if native:
                collect(bins, roots, host["model"], target)
                evaluate(stat, gate, target)
        if native:
            check(all(identities["stock"][tag] != identities["aligned"][tag] for tag in ARMS), "alignment unchanged")
        file_json(out / "binding.json", {"host": host, "go": goenv, "inputs": ARMS, "binaries": identities,
                                         "fixture": FIXTURE, "benchmarkNames": sorted(NAMES), "native": native})


if __name__ == "__main__":
    check(len(sys.argv) == 2 and sys.argv[1] in {"probe", "native", "smoke"}, "expected probe, native or smoke")
    if sys.argv[1] == "probe":
        print(json.dumps(native_host()))
    else:
        run(sys.argv[1] == "native")
