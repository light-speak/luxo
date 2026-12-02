from collections import Counter
from hashlib import sha256
import gzip
import json
import os
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory

SCRIPT = Path(__file__).resolve().parent
REPO = SCRIPT.parents[1]
BASE = "55df83792a971452b9739463c3687b3927c9eac9"
HEAD = "d01f739b6d35cd436c9e7945b3143c1edf9aed6e"
PATCH_SHA = "9f11f126c245c2aa1924d5375f79fce01e6cdb87c493485bcc740490f326b2a1"
PG = "pkg/lux/pg"
PG_FILES = {
    "pkg/lux/pg/bound_query.go": "d79174c02f596501a783edcee26d6b316869ee86",
    "pkg/lux/pg/duration_bind_test.go": "f611f8821381e129aade50f9efb9c0ed8d71dcb9",
}
CODEC_LEAVES = [
    f"RawJSONBoundary/{sample}/{operation}/strict=true"
    for sample in ("precision128", "small", "small128") for operation in ("append", "read")
]
SUITES = {
    "codec": [("pkg/lux/codec", "default", CODEC_LEAVES)],
    "pg-bind": [(PG, "default", ["DecimalBinding/Decimal"]),
                (PG, "pg-bound-query", ["BoundDatabaseQuery/" + sample for sample in ("Duration", "Empty", "Plain1", "Plain4")])],
    "pg-rewrite": [(PG, "default", ["RewrittenDuration"])],
}
MEASUREMENT = re.compile(r"Benchmark(\S+)-2\s+(\d+)\s+([\d.]+) ns/op\s+(\d+) B/op\s+(\d+) allocs/op")


def call(*command, cwd=None, env=None):
    return subprocess.check_output(command, cwd=REPO if cwd is None else cwd, env=env)


def git(*args):
    return call("git", "--no-replace-objects", *args)


def sha(path):
    return sha256(path.read_bytes()).hexdigest()


def export(revision, where):
    where.mkdir()
    with subprocess.Popen(["git", "--no-replace-objects", "archive", revision], cwd=REPO, stdout=subprocess.PIPE) as writer:
        subprocess.run(["tar", "-xf", "-", "-C", where], stdin=writer.stdout, check=True)
        assert writer.wait() == 0


def candidate_patch(source):
    patch = gzip.decompress((SCRIPT / "candidate.patch.gz").read_bytes())
    assert sha256(patch).hexdigest() == PATCH_SHA
    # Use a task-owned index to apply and verify the exact tentative product tree.
    env = {**os.environ, "GIT_INDEX_FILE": str(source.parent / "candidate.index")}
    call("git", "read-tree", HEAD, env=env)
    for flags in (("--check",), ()):
        subprocess.run(["git", "apply", "--cached", "--whitespace=error-all", *flags, "-"],
                       cwd=REPO, env=env, input=patch, check=True)
    assert set(call("git", "diff", "--cached", "--name-only", HEAD, env=env).decode().splitlines()) == set(PG_FILES)
    tree = call("git", "write-tree", env=env).decode().strip()
    for name, blob in PG_FILES.items():
        assert git("rev-parse", tree + ":" + name).decode().strip() == blob
        current = source / name
        assert current.read_bytes() == git("show", HEAD + ":" + name)
        current.write_bytes(git("show", tree + ":" + name))
    return tree


def affinity():
    allowed = os.sched_getaffinity(0)
    physical = {}
    for row in call("lscpu", "-p=CPU,CORE,SOCKET").decode().splitlines():
        if not row or row.startswith("#"):
            continue
        cpu, core, socket = map(int, row.split(","))
        if cpu in allowed:
            physical.setdefault((socket, core), cpu)
    cpus = sorted(physical.values())[:2]
    assert len(cpus) == 2
    return ",".join(map(str, cpus))


def parse(raw, leaves):
    samples = {name: {"iterations": int(iterations), "ns": float(ns), "bytes": int(size), "allocs": int(count)}
               for name, iterations, ns, size, count in MEASUREMENT.findall(raw)}
    assert Counter(match[0] for match in MEASUREMENT.findall(raw)) == Counter(leaves), raw
    assert all(row["iterations"] > 0 and row["ns"] > 0 for row in samples.values())
    return samples


def build(work, suite, env):
    benchrun = work / "benchrun"
    subprocess.run(["go", "build", "-o", benchrun, "./scripts/benchrun"], cwd=REPO, env=env, check=True)
    sources = {}
    identities = {}
    binaries = {}
    candidate_tree = None
    for arm, revision in (("A", BASE), ("B", HEAD), ("C", HEAD)):
        source = work / arm
        export(revision, source)
        if arm == "C":
            candidate_tree = candidate_patch(source)
        sources[arm] = source
        (source / ".tmp").mkdir()
        subprocess.run(["sh", REPO / "scripts/setup-modules.sh", source], cwd=REPO, env=env, check=True)
        bin_root = work / ("bin-" + arm)
        phase = "compile-performance-baseline" if arm == "A" else "compile-performance"
        for package, profile, _ in suite:
            subprocess.run([benchrun, phase, source, bin_root, package, profile], cwd=REPO, env=env, check=True)
            variant = package.replace("/", "-") + ("-" + profile if profile != "default" else "")
            binary = bin_root / (variant + ".test")
            identity = call("go", "version", "-m", binary, env=env).decode()
            assert "GOOS=linux" in identity and "GOARCH=amd64" in identity and "CGO_ENABLED=1" in identity
            binaries[arm, package, profile] = binary
            identities[arm + "/" + variant] = {"sha256": sha(binary), "goVersionM": identity}
    return sources, binaries, identities, candidate_tree


def samples(out, suite, sources, binaries, cpus, env):
    runs = {}
    comparisons = ("AB1", "AC1", "AB2", "AC2", "AA", "BB", "CC")
    for comparison in comparisons:
        target = out / comparison
        target.mkdir()
        runs[comparison] = []
        positions = tuple(enumerate(comparison[:2]))
        for pair in range(10):
            schedule = positions if pair % 2 == 0 else positions[::-1]
            trial = {}
            for position, arm in schedule:
                leg = {}
                for package, profile, leaves in suite:
                    expression = "|".join("/".join("^" + re.escape(x) + "$" for x in ("Benchmark" + name).split("/")) for name in leaves)
                    binary = binaries[arm, package, profile]
                    measured = call("taskset", "-c", cpus, binary,
                                    "-test.run=^$", "-test.bench="+expression, "-test.benchmem",
                                    "-test.benchtime=200ms", "-test.count=1", "-test.cpu=2",
                                    cwd=sources[arm] / package, env=env).decode()
                    key = package.replace("/", "-") + "-" + profile
                    (target / f"{pair:02d}-{position}-{key}.txt").write_text(measured)
                    leg[key] = parse(measured, leaves)
                trial[str(position)] = leg
            runs[comparison].append(trial)
    return runs


def main():
    out = REPO / ".tmp/pgx-named-args-result"
    out.mkdir(parents=True)
    assert os.environ["RUNNER_KIND"] == "github-hosted"
    scope = os.environ["DIAGNOSTIC_SCOPE"]
    assert git("rev-parse", "HEAD").decode().strip() == os.environ["GITHUB_SHA"]
    assert git("rev-parse", "HEAD^").decode().strip() == BASE
    git("merge-base", "--is-ancestor", HEAD, "refs/remotes/origin/fix/upgrade-pgx-security")
    assert git("rev-parse", HEAD + "^").decode().strip() == BASE
    environment = {**os.environ, "GOWORK": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "1",
                   "GOFLAGS": "-p=2", "GOMAXPROCS": "2", "GOAMD64": "v1"}
    assert call("go", "env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", env=environment).decode().splitlines() == [
        "go1.27.4", "linux", "amd64", "linux", "amd64",
    ]
    cpus = affinity()
    (out / "environment.txt").write_bytes(call("uname", "-a") + call("lscpu") + call("go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", env=environment))
    with TemporaryDirectory(prefix="pgx-focused-work-", dir=out.parent) as temp:
        work = Path(temp)
        runtime = work / "runtime"
        runtime.mkdir()
        environment.update(TMPDIR=str(runtime), GOTMPDIR=str(runtime))
        suite = SUITES[scope]
        sources, binaries, identities, tree = build(work, suite, environment)
        layout = {}
        for key, binary in binaries.items():
            expression = r"RawJSONBoundary|bindArguments|bindArgument|bindDecimal|queryBound|methodTestConn.*Query|BenchmarkBoundDatabaseQuery|BenchmarkDecimalBinding"
            content = call("go", "tool", "objdump", "-s", expression, binary, env=environment)
            layout["/".join(key)] = sha256(content).hexdigest()
            (out / ("asm-" + "-".join(key).replace("/", "-") + ".txt")).write_bytes(content)
        receipt = {"scope": scope, "head": HEAD, "base": BASE, "carrier": os.environ["GITHUB_SHA"],
                   "trialTree": tree, "patchSHA256": PATCH_SHA, "go": "1.27.4", "cpuAffinity": cpus,
                   "identities": identities, "assembly": layout, "fullWorkflowQualification": False}
        (out / "binding.json").write_text(json.dumps(receipt, indent=2) + "\n")
        groups = samples(out, suite, sources, binaries, cpus, environment)
        (out / "samples.json").write_text(json.dumps(groups, indent=2) + "\n")
    assert not work.exists()
    print(f"{scope}: captured {sum(len(group) for group in groups.values())} pairs; raw artifacts preserved")


if __name__ == "__main__":
    main()
