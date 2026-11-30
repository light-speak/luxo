"""Measure generated gateway disconnect with the pinned paired-close driver."""

from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "stream-generated-close-witness"
PARENT = "4cea6cd0be5da94df70e1abf75ef55543221cefa"
MAIN = "6113b686449ec103012cf4f026fc0696166b315f"
MANIFEST_SHA = "944f652eb94c95771cce6713e20bc9a28532be66ebaf3abc757e091b7dd393d7"
STREAM_WRAPPER = "scripts/diagnose-stream-callbacks/run.py"
STREAM_WRAPPER_SHA = "09f0eaa62572c6b69f2119f83c5aedfed11154630501ef9f77fb793749c0276a"
GATEWAY = "gateway_disconnect_test.go"
GENERATOR = "generate_proxy_test.go"
NETWORK = "network_sample.py"
PATCH = "../diagnose-stream-close-production/stream-callbacks.patch.gz"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def digest(data):
    return sha256(data).hexdigest()


def fixture(manifest, name):
    content = (HERE / (name + ".txt")).read_bytes()
    require(digest(content) == manifest["diagnosticFixtures"][name], "wrong diagnostic fixture " + name)
    return content


def generate_proxy(go, source, dest, role, generator, proxy):
    test_source = source / "pkg/codegen" / GENERATOR
    output = source / "pkg/lux/api" / proxy["output"]
    require(not test_source.exists() and not output.exists(), "diagnostic source already exists")
    env = {**os.environ, "GOWORK": str(source / "go.work"), "LUXO_DIAGNOSTIC_GATEWAY_PROXY": str(output)}
    log_path = dest / f"generate-{role}.log"
    with test_source.open("xb") as handle:
        handle.write(generator)
    try:
        with log_path.open("xb") as log:
            subprocess.run([go, "test", "-count=1", "-v", "-run", "^" + proxy["generatorTest"] + "$", "./pkg/codegen"],
                           cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT, check=True, timeout=360)
    finally:
        test_source.unlink()
    generated = output.read_bytes()
    require(digest(generated) == proxy["sha256"], "generated gateway proxy differs from pinned source")
    (dest / f"generated-{role}.go.txt").write_bytes(generated)


def controller():
    borrowed = ROOT / STREAM_WRAPPER
    wrapper = borrowed.read_bytes()
    previous = subprocess.check_output(["git", "--no-replace-objects", "show", f"{PARENT}:{STREAM_WRAPPER}"], cwd=ROOT)
    require(wrapper == previous and digest(wrapper) == STREAM_WRAPPER_SHA, "wrong source-bound stream driver")
    stream = runpy.run_path(str(borrowed))["stream_driver"].__globals__
    stream.update(HERE=HERE, ROOT=ROOT, NAME=NAME, BASE=MAIN, MANIFEST_SHA=MANIFEST_SHA, PATCH=PATCH)
    manifest = stream["load_manifest"]()
    require(set(manifest["diagnosticFixtures"]) == {GATEWAY, GENERATOR}, "wrong diagnostic fixture inventory")
    gateway, generator = (fixture(manifest, name) for name in (GATEWAY, GENERATOR))
    proxy = manifest["generatedProxy"]
    require(manifest["fixtureBlobs"][proxy["source"]] == proxy["sourceBlob"], "generator source not pinned")
    driver = stream["stream_driver"]()
    network = HERE / NETWORK
    require(digest(network.read_bytes()) == manifest["networkSamplerSHA256"], "wrong namespace launcher source")
    isolation = runpy.run_path(str(network))
    materialize, compare, check_build, verify_group = (
        driver[key] for key in ("materialize", "compare", "check_build", "verify_group")
    )

    def materialize_gateway(tree, source):
        materialize(tree, source)
        with (source / "pkg/lux/api" / GATEWAY).open("xb") as handle:
            handle.write(gateway)

    def compare_gateways(go, runtime, tools, wrapper, case, base, candidate, dest, work):
        for role, source in (("base", base), ("candidate", candidate)):
            require((source / "pkg/lux/api" / GATEWAY).read_bytes() == gateway, "common gateway fixture changed")
            generate_proxy(go, source, dest, role, generator, proxy)
        original = runtime["sample"]
        runtime["sample"] = isolation["wrap"](original, base, candidate, dest / "network-samples.jsonl")
        try:
            return compare(go, runtime, tools, wrapper, case, base, candidate, dest, work)
        finally:
            runtime["sample"] = original

    def check_timed_paths(read, case, runtime):
        overlay = check_build(read, case, runtime)
        stem = "pkg-lux-api-api-non-identity"
        for role in ("base", "candidate"):
            symbols = read(f"{role}/symbols.txt")
            require(all(symbol in symbols for symbol in (b"BenchmarkGeneratedGatewayTCPDisconnect", b"rpcStreamProxy",
                        b"(*Subscription).Close", b"(*connectionSubscriptions).close")), "timed binary missed actual close")
            projection = read(f"{role}/{stem}.overlay.json")
            require(all(name.encode() not in projection for name in (GATEWAY, proxy["output"])),
                    "compiler profile excluded generated gateway source")
        return overlay

    def verify_generated(archive, group, result, runtime):
        report = verify_group(archive, group, result, runtime)
        preflight = json.loads(archive.read("namespace-preflight.json"))
        require(preflight["passed"] is True and not preflight["rejections"]
                and preflight["command"] == manifest["namespacePreflight"]["command"]
                and preflight["route"] == json.loads(archive.read("route.json"))
                and preflight["returnCode"] == 0, "missing matched-host /bin/true preflight evidence")
        isolation["check_telemetry"](preflight["telemetry"])
        for role in ("base", "candidate"):
            require(digest(archive.read(f"{group}/generated-{role}.go.txt")) == proxy["sha256"]
                    and f"--- PASS: {proxy['generatorTest']} ".encode() in archive.read(f"{group}/generate-{role}.log"),
                    "missing per-arm gateway generation evidence")
        report.update(generatedProxy=proxy, diagnosticFixtures=manifest["diagnosticFixtures"],
                      primaryBoundary="client CloseNow through WebSocket HTTP handler return",
                      networkIsolation=isolation["verify"](lambda path: archive.read(f"{group}/{path}"),
                                                          result["processes"]),
                      namespacePreflight=preflight,
                      scopeOnly=True)
        return report

    modified = {f".github/workflows/diagnose-{NAME}.yml",
                *(str((HERE / name).relative_to(ROOT)) for name in ("run.py", "manifest.json", NETWORK))}
    driver.update(PARENT=PARENT, REF=f"refs/heads/diagnostics/{NAME}", MODIFIED=modified, ADDED=set(),
                  FILES=modified,
                  materialize=materialize_gateway, compare=compare_gateways, check_build=check_timed_paths,
                  verify_group=verify_generated)
    return driver


if __name__ == "__main__":
    controller()["main"]()
