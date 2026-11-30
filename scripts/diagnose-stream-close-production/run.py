"""Measure real connection teardown with the pinned stream callback driver."""

from hashlib import sha256
import json
from pathlib import Path
import runpy
from statistics import median
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "stream-close-production-witness"
PARENT = "a6f0fbc8835e2211a04cabaa5f19fbeb26091077"
MAIN = "6113b686449ec103012cf4f026fc0696166b315f"
MANIFEST_SHA = "e1e338818be3048dea4f25cdb43dc1cb565f5a28182f99ff8450717d9a25ab80"
STREAM_WRAPPER = "scripts/diagnose-stream-callbacks/run.py"
STREAM_WRAPPER_SHA = "09f0eaa62572c6b69f2119f83c5aedfed11154630501ef9f77fb793749c0276a"
BENCH = "connection_close_witness_bench_test.go"
CORRECTNESS = "connection_close_witness_correctness_test.go"
PATCH = "stream-callbacks.patch.gz"


def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def read_fixture(manifest, name):
    payload = (HERE / (name + ".txt")).read_bytes()
    require(sha256(payload).hexdigest() == manifest["diagnosticFixtures"][name], "changed fixture: " + name)
    return payload


def report_medians(read, leaves, stream):
    """Report each measured operation independently, keeping the paired protocol."""
    output = {name: [] for name in leaves}
    for block in (1, 2):
        for side, arm in (("left", "A"), ("right", "H")):
            lines = read(f"samples/AH-{block}.{side}.raw").splitlines()
            for name, reports in output.items():
                metrics = [stream["metric_row"](row, name) for row in lines
                           if row.split(maxsplit=1)[:1] == [name.encode()]]
                require(len(metrics) == 10, "expected ten raw rows for each role, block and leaf")
                reports.append({"block": block, "arm": arm, **{
                    unit: str(median(values)) for unit, values in zip(stream["UNITS"], zip(*metrics))
                }})
    return output


def controller():
    borrowed = ROOT / STREAM_WRAPPER
    wrapper = borrowed.read_bytes()
    inherited = subprocess.check_output(["git", "--no-replace-objects", "show", f"{PARENT}:{STREAM_WRAPPER}"],
                                        cwd=ROOT)
    require(wrapper == inherited and sha256(wrapper).hexdigest() == STREAM_WRAPPER_SHA,
            "wrong prior stream driver")
    stream = runpy.run_path(str(borrowed))["stream_driver"].__globals__
    stream.update(HERE=HERE, ROOT=ROOT, NAME=NAME, BASE=MAIN, MANIFEST_SHA=MANIFEST_SHA, PATCH=PATCH)
    manifest = stream["load_manifest"]()
    require(set(manifest["diagnosticFixtures"]) == {BENCH, CORRECTNESS}, "unexpected fixture scope")
    bench, test = (read_fixture(manifest, name) for name in (BENCH, CORRECTNESS))
    driver = stream["stream_driver"]()
    materialize, quality, compile_arm, check_build, verify_group = (
        driver[key] for key in ("materialize", "quality", "compile_arm", "check_build", "verify_group")
    )

    def add_benchmark(tree, source):
        materialize(tree, source)
        with (source / "pkg/lux/api" / BENCH).open("xb") as fixture:
            fixture.write(bench)

    def check_quality(go, case, source, role, out):
        path = source / "pkg/lux/api" / CORRECTNESS
        require(not path.exists(), "qualifying source already contains the diagnostic test")
        if role == "base":
            quality(go, case, source, role, out)
            return
        require(role == "candidate", "unknown correctness role")
        with path.open("xb") as fixture:
            fixture.write(test)
        try:
            quality(go, case, source, role, out)
        finally:
            path.unlink()

    def check_fixture_build(read, case, runtime):
        overlay = check_build(read, case, runtime)
        stem = "pkg-lux-api-api-non-identity"
        for role in ("base", "candidate"):
            projection = read(f"{role}/{stem}.overlay.json")
            require(BENCH.encode() not in projection and CORRECTNESS.encode() not in projection,
                    "new fixture is missing or altered through an overlay")
            symbols = read(f"{role}/symbols.txt")
            require(b"BenchmarkConnectionCloseProductionWitness" in symbols
                    and b"connectionSubscriptions" in symbols
                    and b"TestConnectionCloseProductionWitnessIsolation" not in symbols,
                    "timed binary failed the real close or correctness-fixture boundary")
        return overlay

    def compile_fixture(go, runtime, tools, wrapper, case, work, dest, source, arm):
        package = source / case["package"]
        require((package / BENCH).read_bytes() == bench and not (package / CORRECTNESS).exists(),
                "timed source differs from the common benchmark input")
        return compile_arm(go, runtime, tools, wrapper, case, work, dest, source, arm)

    def verify(archive, group, result, runtime):
        report = verify_group(archive, group, result, runtime)
        case = manifest["cases"][group]
        read = lambda path: archive.read(group + "/" + path)
        report["diagnosticFixtures"] = manifest["diagnosticFixtures"]
        report["eachPathAHMedians"] = report_medians(read, case["leaves"], stream)
        report["wholeReleaseAcceptance"] = False
        return report

    added = {".github/workflows/diagnose-stream-close-production-witness.yml",
             *(str((HERE / name).relative_to(ROOT)) for name in
               ("run.py", "manifest.json", PATCH, BENCH + ".txt", CORRECTNESS + ".txt"))}
    driver.update(PARENT=PARENT, REF="refs/heads/diagnostics/" + NAME, MODIFIED=set(), ADDED=added, FILES=added,
                  materialize=add_benchmark, quality=check_quality,
                  compile_arm=compile_fixture, check_build=check_fixture_build, verify_group=verify)
    return driver


if __name__ == "__main__":
    controller()["main"]()
