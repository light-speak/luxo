"""Measure generated gateway disconnect with the pinned paired-close driver."""

from gzip import decompress
from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
BRANCH = "stream-generated-close-witness-c4"
WORKFLOW = f".github/workflows/diagnose-{BRANCH}.yml"
PARENT = "e696cf029cf348eae2343dfc14d95d6cc17d22cc"
MAIN = "6856d6fadc8e19f72b9e05d554e9ee2e565c0085"
MANIFEST_SHA = "81835e7dc0248c2d6d955d234b28a3c1977c163e38c064d330c7308c1e8bd8d3"
STREAM_WRAPPER = "scripts/diagnose-stream-callbacks/run.py"
STREAM_WRAPPER_SHA = "09f0eaa62572c6b69f2119f83c5aedfed11154630501ef9f77fb793749c0276a"
GATEWAY = "gateway_disconnect_test.go"
GENERATOR = "generate_proxy_test.go"
NETWORK = "network_sample.py"
PATCH = "../diagnose-stream-close-production/stream-callbacks.patch.gz"
TYPED_PATCH = "typed-tcp-close.patch.gz"
C4_PATCH = "../diagnose-stream-close-order-c4/on-c3.patch.gz"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def digest(data):
    return sha256(data).hexdigest()


def fixture(manifest, name):
    content = (HERE / (name + ".txt")).read_bytes()
    require(digest(content) == manifest["diagnosticFixtures"][name], "wrong diagnostic fixture " + name)
    return content


def gateway_fixture(gateway, binding):
    if binding["product"] == "C4":
        old = (b'f.gateway.HandleStreamForwarded("watch", func(ctx context.Context, req *api.Request, '
               b'identity any) (api.PreparedStreamSource, error) {')
        new = (b'f.gateway.HandleRPCStreamForwarded("watch", func(ctx context.Context, req *api.Request, '
               b'identity any) (api.PreparedRPCStreamSource, error) {')
        require(gateway.count(old) == 1, "unexpected original gateway registration")
        gateway = gateway.replace(old, new)
    require(digest(gateway) == binding["gatewayFixtureSHA256"], "wrong gateway fixture for product arm")
    return gateway


def apply_product_patch(start, entry, filename, index, repo, object_env):
    compressed = (HERE / filename).read_bytes()
    require(digest(compressed) == entry["compressedSHA256"], "wrong compressed product patch")
    patch = decompress(compressed)
    require(digest(patch) == entry["patchSHA256"], "wrong product patch")
    env = {**(os.environ if object_env is None else object_env), "GIT_INDEX_FILE": str(index.resolve())}

    def git(*args, data=None):
        return subprocess.check_output(["git", "--no-replace-objects", *args], cwd=repo, env=env, input=data).strip().decode()

    git("read-tree", start)
    git("apply", "--cached", "--check", "--whitespace=error-all", "-", data=patch)
    git("apply", "--cached", "--whitespace=error-all", "-", data=patch)
    tree = git("write-tree")
    require(tree == entry["tree"]
            and git("diff", "--cached", "--no-renames", "--name-only", start).splitlines() == entry["paths"],
            "wrong product tree or changed path inventory")
    git("diff", "--cached", "--check", start)
    return tree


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


def controller(comparison):
    require(comparison in {"AC4", "HC4"}, "unknown C4 comparison")
    name = "stream-generated-close-c4-" + comparison.lower()
    borrowed = ROOT / STREAM_WRAPPER
    wrapper = borrowed.read_bytes()
    previous = subprocess.check_output(["git", "--no-replace-objects", "show", f"{PARENT}:{STREAM_WRAPPER}"], cwd=ROOT)
    require(wrapper == previous and digest(wrapper) == STREAM_WRAPPER_SHA, "wrong source-bound stream driver")
    stream = runpy.run_path(str(borrowed))["stream_driver"].__globals__
    stream.update(HERE=HERE, ROOT=ROOT, NAME=name, BASE=MAIN, MANIFEST_SHA=MANIFEST_SHA, PATCH=PATCH)
    manifest = stream["load_manifest"]()
    require(set(manifest["diagnosticFixtures"]) == {GATEWAY, GENERATOR}, "wrong diagnostic fixture inventory")
    gateway, generator = (fixture(manifest, name) for name in (GATEWAY, GENERATOR))
    source, intermediate, typed, product = (
        manifest[key] for key in ("base", "candidateIntermediate", "candidateTyped", "candidate"))
    recipe = manifest["comparisons"][comparison]
    bindings = recipe["roles"]
    base_product, base_tree = ("A", source["tree"]) if comparison == "AC4" else ("H", intermediate["tree"])
    require(bindings["base"]["tree"] == base_tree and bindings["candidate"]["tree"] == product["tree"]
            and bindings["base"]["product"] == base_product and bindings["candidate"]["product"] == "C4"
            and recipe["semanticArms"] == {"A": base_product, "H": "C4"}
            and recipe["kind"] == comparison[:2], "wrong source comparison")
    rendered = {role: gateway_fixture(gateway, binding) for role, binding in bindings.items()}
    proxies = {role: {**manifest["generatedProxy"], **binding["generatedProxy"]} for role, binding in bindings.items()}
    driver = stream["stream_driver"]()
    network = HERE / NETWORK
    require(digest(network.read_bytes()) == manifest["networkSamplerSHA256"], "wrong namespace launcher source")
    isolation = runpy.run_path(str(network))
    materialize, compare, check_build, verify_group = (
        driver[key] for key in ("materialize", "compare", "check_build", "verify_group")
    )

    def checked_source(tree, repo, object_env, bindings):
        expected = source["lockfiles"] | manifest["fixtureBlobs"] | bindings
        require(all(driver["revision"]("rev-parse", f"{tree}:{path}", cwd=repo, env=object_env) == blob
                    for path, blob in expected.items()), "wrong compiler fixture, generator or lockfile blob")

    def main_tree(repo, object_env):
        require(driver["revision"]("rev-parse", MAIN + "^{tree}", cwd=repo, env=object_env) == source["tree"],
                "wrong current main tree")
        checked_source(source["tree"], repo, object_env, {})
        return source["tree"]

    def baseline_tree(index, repo=ROOT, object_env=None):
        tree = main_tree(repo, object_env)
        if base_product == "H":
            tree = apply_product_patch(tree, intermediate, PATCH, index, repo, object_env)
        proxy = proxies["base"]
        checked_source(tree, repo, object_env, {proxy["source"]: proxy["sourceBlob"]})
        return tree

    def product_tree(group, index, repo=ROOT, object_env=None):
        before = main_tree(repo, object_env)
        before = apply_product_patch(before, intermediate, PATCH, index, repo, object_env)
        checked_source(before, repo, object_env, {})
        before = apply_product_patch(before, typed, TYPED_PATCH, index, repo, object_env)
        checked_source(before, repo, object_env, {})
        tree = apply_product_patch(before, product, C4_PATCH, index, repo, object_env)
        proxy = proxies["candidate"]
        checked_source(tree, repo, object_env, {proxy["source"]: proxy["sourceBlob"]})
        require(tree == manifest["cases"][group]["tree"], "wrong candidate case tree")
        return tree

    def baseline_binding():
        return {"baseRevision": MAIN, "baseRevisionTree": source["tree"], "baseTree": base_tree,
                "basePatchSHA256": intermediate["patchSHA256"] if base_product == "H" else None,
                "candidateTree": product["tree"], "comparison": recipe,
                "candidatePatchChain": [
                    {"fromTree": source["tree"], "toTree": intermediate["tree"], "patchSHA256": intermediate["patchSHA256"]},
                    {"fromTree": intermediate["tree"], "toTree": typed["tree"], "patchSHA256": typed["patchSHA256"]},
                    {"fromTree": typed["tree"], "toTree": product["tree"], "patchSHA256": product["patchSHA256"]},
                ],
                "fixtureBlobs": manifest["fixtureBlobs"], "sourceArms": bindings,
                "measurementBoundary": manifest["measurementBoundary"],
                "baselineLockfiles": source["lockfiles"], "priorEvidence": manifest["prior"],
                "wholeReleaseAcceptance": False}

    def materialize_gateway(tree, dest):
        role, = (role for role, binding in bindings.items() if binding["tree"] == tree)
        materialize(tree, dest)
        with (dest / "pkg/lux/api" / GATEWAY).open("xb") as handle:
            handle.write(rendered[role])

    def compare_gateways(go, runtime, tools, wrapper, case, base, candidate, dest, work):
        for role, source in (("base", base), ("candidate", candidate)):
            require((source / "pkg/lux/api" / GATEWAY).read_bytes() == rendered[role], "linked gateway fixture changed")
            (dest / f"gateway-{role}.go.txt").write_bytes(rendered[role])
            generate_proxy(go, source, dest, role, generator, proxies[role])
        original = runtime["sample"]
        runtime["sample"] = isolation["wrap"](original, base, candidate, dest / "network-samples.jsonl")
        try:
            return compare(go, runtime, tools, wrapper, case, base, candidate, dest, work)
        finally:
            runtime["sample"] = original

    def check_timed_paths(read, case, runtime):
        stem = "pkg-lux-api-api-non-identity"
        dependency = manifest["candidateOnlyDependency"].encode() + b"\n"

        def read_shared_closure(path):
            data = read(path)
            if path == f"candidate/{stem}.dependencies.tsv":
                require(data.splitlines(keepends=True).count(dependency) == 1,
                        "missing or repeated typed close dependency")
                return data.replace(dependency, b"", 1)
            if path == f"base/{stem}.dependencies.tsv":
                require(dependency not in data.splitlines(keepends=True), "baseline unexpectedly linked typed close")
            return data

        overlay = check_build(read_shared_closure, case, runtime)
        for role in ("base", "candidate"):
            symbols = read(f"{role}/symbols.txt")
            require(all(symbol in symbols for symbol in (b"BenchmarkGeneratedGatewayTCPDisconnect", b"rpcStreamProxy",
                        b"(*Subscription).Close", b"(*connectionSubscriptions).close")), "timed binary missed actual close")
            if role == "candidate":
                require(b"(*Subscription).closeManaged" in symbols, "timed binary missed managed close")
            projection = read(f"{role}/{stem}.overlay.json")
            require(all(name.encode() not in projection for name in (GATEWAY, proxies[role]["output"])),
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
            proxy = proxies[role]
            require(digest(archive.read(f"{group}/generated-{role}.go.txt")) == proxy["sha256"]
                    and digest(archive.read(f"{group}/gateway-{role}.go.txt")) == bindings[role]["gatewayFixtureSHA256"]
                    and f"--- PASS: {proxy['generatorTest']} ".encode() in archive.read(f"{group}/generate-{role}.log"),
                    "missing per-arm gateway generation evidence")
        report.update(generatedProxies=proxies, diagnosticFixtures=manifest["diagnosticFixtures"],
                      primaryBoundary="client CloseNow through WebSocket HTTP handler return",
                      networkIsolation=isolation["verify"](lambda path: archive.read(f"{group}/{path}"),
                                                          result["processes"]),
                      namespacePreflight=preflight,
                      scopeOnly=True)
        return report

    modified = {str((HERE / filename).relative_to(ROOT)) for filename in ("run.py", "manifest.json")}
    inherited = {str((HERE / filename).resolve().relative_to(ROOT))
                 for filename in (GATEWAY + ".txt", GENERATOR + ".txt", PATCH, TYPED_PATCH, C4_PATCH, NETWORK)}
    inherited.add(STREAM_WRAPPER)
    driver.update(PARENT=PARENT, REF=f"refs/heads/diagnostics/{BRANCH}", MODIFIED=modified, ADDED={WORKFLOW},
                  FILES=modified | inherited | {WORKFLOW}, BASE_TREE=base_tree,
                  baseline_tree=baseline_tree, product_tree=product_tree, baseline_binding=baseline_binding,
                  materialize=materialize_gateway, compare=compare_gateways, check_build=check_timed_paths,
                  verify_group=verify_generated)
    return driver


if __name__ == "__main__":
    active = controller(os.environ["STREAM_CLOSE_COMPARISON"])
    if sys.argv[1:] == ["--network-preflight"]:
        runpy.run_path(str(HERE / NETWORK))["preflight"](active["OUT"])
    else:
        active["main"]()
