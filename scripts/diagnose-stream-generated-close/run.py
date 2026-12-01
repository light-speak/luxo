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
BRANCH = "stream-generated-close-c7-4a34073"
WORKFLOW = f".github/workflows/diagnose-{BRANCH}.yml"
PARENT = "1610365ba4f747bd9574d94bf1bd7f45e516fc94"
MAIN = "4a34073c82bb71356187556a7830570c8da20a0a"
MANIFEST_SHA = "4a8adf7a3f426e37131c12f0d634cdd08408c4d9d33117af9c099bb911ab8466"
STREAM_WRAPPER = "scripts/diagnose-stream-callbacks/run.py"
STREAM_WRAPPER_SHA = "09f0eaa62572c6b69f2119f83c5aedfed11154630501ef9f77fb793749c0276a"
GATEWAY = "gateway_disconnect_test.go"
GENERATOR = "generate_proxy_test.go"
NETWORK = "network_sample.py"
C6_PATCH = "c6-on-latest-main.patch.gz"
C7_PATCH = "c7-after-c6.patch.gz"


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
    if binding["product"] in {"C6", "C7"}:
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
    base_products = {"AC7": "A", "C6C7": "C6"}
    require(comparison in base_products, "unknown C7 comparison")
    base_product = base_products[comparison]
    name = "stream-generated-close-c7-" + comparison.lower()
    borrowed = ROOT / STREAM_WRAPPER
    wrapper = borrowed.read_bytes()
    previous = subprocess.check_output(["git", "--no-replace-objects", "show", f"{PARENT}:{STREAM_WRAPPER}"], cwd=ROOT)
    require(wrapper == previous and digest(wrapper) == STREAM_WRAPPER_SHA, "wrong source-bound stream driver")
    stream = runpy.run_path(str(borrowed))["stream_driver"].__globals__
    stream.update(HERE=HERE, ROOT=ROOT, NAME=name, BASE=MAIN, MANIFEST_SHA=MANIFEST_SHA, PATCH=C7_PATCH)
    manifest = stream["load_manifest"]()
    require(set(manifest["diagnosticFixtures"]) == {GATEWAY, GENERATOR}, "wrong diagnostic fixture inventory")
    gateway, generator = (fixture(manifest, name) for name in (GATEWAY, GENERATOR))
    source, previous, product = (
        manifest[key] for key in ("base", "candidatePrevious", "candidate")
    )
    recipe = manifest["comparisons"][comparison]
    bindings = recipe["roles"]
    base_tree = source["tree"] if base_product == "A" else previous["tree"]
    require(bindings["base"]["tree"] == base_tree and bindings["candidate"]["tree"] == product["tree"]
            and bindings["base"]["product"] == base_product and bindings["candidate"]["product"] == "C7"
            and recipe["semanticArms"] == {"A": base_product, "H": "C7"}
            and recipe["kind"] == ("AC" if base_product == "A" else "HC"), "wrong source comparison")
    managed_roles = {role for role, binding in bindings.items() if binding["product"] in {"C6", "C7"}}
    rendered = {role: gateway_fixture(gateway, binding) for role, binding in bindings.items()}
    proxies = {role: {**manifest["generatedProxy"], **binding["generatedProxy"]} for role, binding in bindings.items()}
    driver = stream["stream_driver"]()
    required_tests = driver["required_tests"]

    def require_release_cases(case, role):
        observed = required_tests(case, role)
        if role == "candidate":
            observed.setdefault("pkg/lux/rpc", set()).add(case["candidateRPCRegression"])
        if role == "base" and base_product == "C6":
            observed.setdefault("pkg/lux/api", set()).add("TestStreamHubUnsubscribeRunsOwnedRelease")
        return observed

    driver["required_tests"] = require_release_cases
    network = HERE / NETWORK
    require(digest(network.read_bytes()) == manifest["networkSamplerSHA256"], "wrong namespace launcher source")
    isolation = runpy.run_path(str(network))
    materialize, compare, check_build, verify_group = (
        driver[key] for key in ("materialize", "compare", "check_build", "verify_group")
    )

    def checked_source(tree, repo, object_env, bindings):
        expected = source["lockfiles"] | manifest["fixtureBlobs"] | manifest["compilerSourceProof"]["baseToolTrees"] | bindings
        require(all(driver["revision"]("rev-parse", f"{tree}:{path}", cwd=repo, env=object_env) == blob
                    for path, blob in expected.items()), "wrong compiler fixture, generator or lockfile blob")

    def main_tree(repo, object_env):
        require(driver["revision"]("rev-parse", MAIN + "^{tree}", cwd=repo, env=object_env) == source["tree"],
                "wrong current main tree")
        checked_source(source["tree"], repo, object_env, {})
        return source["tree"]

    def c6_tree(index, repo, object_env):
        base = main_tree(repo, object_env)
        return apply_product_patch(base, previous, C6_PATCH, index, repo, object_env)

    def baseline_tree(index, repo=ROOT, object_env=None):
        tree = main_tree(repo, object_env) if base_product == "A" else c6_tree(index, repo, object_env)
        proxy = proxies["base"]
        checked_source(tree, repo, object_env, {proxy["source"]: proxy["sourceBlob"]})
        return tree

    def product_tree(group, index, repo=ROOT, object_env=None):
        before = c6_tree(index, repo, object_env)
        checked_source(before, repo, object_env, {})
        tree = apply_product_patch(before, product, C7_PATCH, index, repo, object_env)
        proxy = proxies["candidate"]
        checked_source(tree, repo, object_env, {proxy["source"]: proxy["sourceBlob"]})
        require(tree == manifest["cases"][group]["tree"], "wrong candidate case tree")
        return tree

    def baseline_binding():
        c6BaselinePatch = {"fromTree": source["tree"], "toTree": previous["tree"], "patchSHA256": previous["patchSHA256"]}
        c7_patch = {"fromTree": previous["tree"], "toTree": product["tree"], "patchSHA256": product["patchSHA256"]}
        return {"baseRevision": MAIN, "baseRevisionTree": source["tree"], "baseTree": base_tree,
                "basePatchSHA256": previous["patchSHA256"] if base_product == "C6" else None,
                "basePatchChain": [c6BaselinePatch] if base_product == "C6" else [],
                "candidateTree": product["tree"], "comparison": recipe,
                "candidatePatchChain": [c6BaselinePatch, c7_patch],
                "fixtureBlobs": manifest["fixtureBlobs"], "sourceArms": bindings,
                "measurementBoundary": manifest["measurementBoundary"], "prProjection": manifest["projection"],
                "compilerSourceProof": manifest["compilerSourceProof"],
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
        dependency = manifest["managedCloseDependency"].encode() + b"\n"

        def read_shared_closure(path):
            data = read(path)
            for role in bindings:
                if path == f"{role}/{stem}.dependencies.tsv":
                    expected = int(role in managed_roles)
                    require(data.splitlines(keepends=True).count(dependency) == expected,
                            f"wrong typed close dependency for {role}")
                    if expected:
                        return data.replace(dependency, b"", 1)
            return data

        overlay = check_build(read_shared_closure, case, runtime)
        for role in ("base", "candidate"):
            symbols = read(f"{role}/symbols.txt")
            require(all(symbol in symbols for symbol in (b"BenchmarkGeneratedGatewayTCPDisconnect", b"rpcStreamProxy",
                        b"(*Subscription).Close", b"(*connectionSubscriptions).close")), "timed binary missed actual close")
            if role in managed_roles:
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

    modified = {str((HERE / name).relative_to(ROOT)) for name in ("run.py", "manifest.json")}
    added = {WORKFLOW, *(str((HERE / name).relative_to(ROOT)) for name in (C6_PATCH, C7_PATCH))}
    inherited = {STREAM_WRAPPER, *(str((HERE / name).relative_to(ROOT))
                                  for name in (GATEWAY + ".txt", GENERATOR + ".txt", NETWORK))}
    driver.update(PARENT=PARENT, REF=f"refs/heads/diagnostics/{BRANCH}", MODIFIED=modified, ADDED=added,
                  FILES=modified | inherited | added, BASE_TREE=base_tree,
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
