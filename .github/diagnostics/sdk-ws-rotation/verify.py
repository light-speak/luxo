import gzip
import hashlib
import itertools
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import xml.etree.ElementTree as ET


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def read_json(path):
    return json.loads(path.read_bytes())


def save_json(path, data):
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def git(cwd, *args, input=None):
    return subprocess.check_output(["git", *args], cwd=cwd, input=input).decode().strip()


def check_source(candidate, base, product):
    require(git(candidate, "rev-parse", "HEAD") == base, "candidate base mismatch")
    require(git(candidate, "write-tree") == product["tree"], "candidate tree mismatch")
    files = git(candidate, "diff", "--cached", "--name-only", "--no-renames", "-z").rstrip("\0").split("\0")
    require(sorted(files) == sorted(product["paths"]), "candidate changed paths mismatch")
    require(git(candidate, "diff", "--name-only") == "", "tracked working tree has unstaged changes")
    for path, oid in product["blobs"].items():
        require(git(candidate, "rev-parse", f":{path}") == oid, f"unexpected blob for {path}")


def bind(inputs, candidate, sdk, manifest):
    require(git(candidate, "status", "--porcelain") == "", "candidate checkout is dirty")
    require(git(candidate, "rev-parse", "HEAD^{tree}") == manifest["baseTree"], "base tree mismatch")
    product = manifest["product"][sdk]
    compressed = (inputs / f"{sdk}.patch.gz").read_bytes()
    require(digest(compressed) == product["transportSHA256"], "compressed patch digest mismatch")
    patch = gzip.decompress(compressed)
    require(digest(patch) == product["patchSHA256"], "source patch digest mismatch")
    git(candidate, "apply", "--index", "--check", "--whitespace=error-all", "-", input=patch)
    git(candidate, "apply", "--index", "--whitespace=error-all", "-", input=patch)
    check_source(candidate, manifest["checkout"], product)


def check_named(names, cases, label):
    for name in names:
        statuses = [passed for title, passed in cases if title == name]
        require(statuses == [True], f"{label}: expected one non-skipped success for {name}: {statuses}")


def typescript_reports(evidence, names):
    vitest = read_json(evidence / "typescript.json")
    require(vitest["success"] is True and vitest["numFailedTests"] == 0, "Vitest suite did not pass")
    files = [file for file in vitest["testResults"] if file["name"].endswith("/src/transport.test.ts")]
    require(len(files) == 1, "Vitest transport test file missing or repeated")
    cases = [(case["title"], case["status"] == "passed") for case in files[0]["assertionResults"]]
    check_named(names, cases, "Vitest transport")

    gateway = read_json(evidence / "gateway.json")
    require(gateway["gatewayReapedAndAbsent"] is True, "test gateway was not reaped")
    expected = set(itertools.product(("json", "binary"), ("active", "connecting"), ("rotate", "clear", "same")))
    rows = gateway["results"]
    observed = {(row["mode"], row["phase"], row["scenario"]) for row in rows}
    require(len(rows) == len(expected) and observed == expected, "Go gateway scenario matrix mismatch")
    require(all(row["role"] == "candidate" and row["outcome"] == "green" for row in rows),
            "Go gateway returned a result outside the passing candidate matrix")
    return ["typescript.json", "gateway.json"]


def dart_report(path, filename, platform, names):
    with path.open(encoding="utf-8") as stream:
        events = [json.loads(line) for line in stream]
    require([event["success"] for event in events if event["type"] == "done"] == [True],
            f"{path.name}: Dart test run did not finish successfully")
    suites = [event["suite"]["id"] for event in events if event["type"] == "suite"
              and (event["suite"]["path"] or "").endswith(f"/{filename}")
              and event["suite"]["platform"] == platform]
    require(len(suites) == 1, f"{path.name}: expected one {platform} suite for {filename}: {suites}")
    finished = {event["testID"]: event for event in events if event["type"] == "testDone"}
    tests = [event["test"] for event in events if event["type"] == "testStart"
             and event["test"]["suiteID"] == suites[0]]
    cases = []
    for test in tests:
        result = finished.get(test["id"], {})
        passed = result.get("result") == "success" and not result.get("skipped") and not result.get("hidden")
        cases.append((test["name"], passed))
    check_named(names, cases, path.name)


def dart_node_report(path, names):
    # The GitHub reporter keeps trace collection off for Node/Wasm suite bootstrap.
    success = re.compile(r"✅ \[Node\.js, (Dart2Js|Dart2Wasm)\] (test/[^:]+\.dart): (.+)")
    completed = re.compile(r"🎉 (\d+) tests passed\.")
    cases = {"Dart2Js": [], "Dart2Wasm": []}
    totals = []
    for line in path.read_text(encoding="utf-8").splitlines():
        if match := success.fullmatch(line):
            compiler, suite, title = match.groups()
            cases[compiler].append((suite, title))
        if match := completed.fullmatch(line):
            totals.append(int(match[1]))
    require(totals == [648], f"{path.name}: expected one clean 648-test completion")
    for compiler, tests in cases.items():
        require(len(tests) == len(set(tests)) == 324, f"{compiler}: incomplete or duplicate passing cases")
        web = [(title, True) for suite, title in tests if suite == "test/socket_web_test.dart"]
        check_named(names, web, compiler)
    require(set(cases["Dart2Js"]) == set(cases["Dart2Wasm"]), "Dart JS and Wasm test inventories differ")


def dart_reports(evidence, names):
    vm, node = "dart-vm.jsonl", "dart-node.log"
    dart_report(evidence / vm, "websocket_subscription_test.dart", "vm", names["dart"])
    dart_node_report(evidence / node, names["dartWeb"])
    return [vm, node]


def kotlin_cases(evidence, simple_name):
    name = f"com.luxo.client.{simple_name}"
    path = evidence / f"TEST-{name}.xml"
    suite = ET.parse(path).getroot()
    require(suite.tag == "testsuite" and suite.attrib["name"] == name, f"unexpected suite for {path.name}")
    require(int(suite.attrib["failures"]) == 0 and int(suite.attrib["errors"]) == 0,
            f"{name}: failed Kotlin tests")
    cases = [(case.attrib["name"].removesuffix("()"),
              all(case.find(status) is None for status in ("skipped", "failure", "error")))
             for case in suite.findall("testcase") if case.attrib["classname"] == name]
    return path.name, cases


def kotlin_reports(evidence, names):
    renewal, cases = kotlin_cases(evidence, "WebSocketRenewalTest")
    check_named(names, cases, "JUnit WebSocketRenewalTest")
    precision, cases = kotlin_cases(evidence, "WebSocketPrecisionTest")
    require(any(passed for _, passed in cases), "JUnit WebSocketPrecisionTest did not execute any passing tests")
    gateway = "kotlin-gateway.log"
    require((evidence / gateway).stat().st_size > 0, "missing Kotlin gateway integration log")
    return [renewal, precision, gateway]


def main():
    sdk = os.environ["ROTATION_SDK"]
    inputs = Path(os.environ["ROTATION_INPUTS"])
    evidence = Path(os.environ["ROTATION_EVIDENCE"])
    candidate = Path(os.environ["ROTATION_CANDIDATE"])
    manifest_path = inputs / "manifest.json"
    manifest = read_json(manifest_path)
    expected_ref = "refs/heads/diagnostics/sdk-ws-rotation"
    require(os.environ["GITHUB_REPOSITORY"] == "light-speak/luxo" and os.environ["GITHUB_REF"] == expected_ref,
            "unexpected diagnostic repository or branch")
    require(os.environ["GITHUB_EVENT_NAME"] == "push", "unexpected diagnostic trigger")
    workspace = Path(os.environ["GITHUB_WORKSPACE"])
    revision = os.environ["GITHUB_SHA"]
    require(git(workspace, "rev-parse", "HEAD") == revision, "diagnostic checkout mismatch")
    parent = "fed7294e33a6f6b30d5806e5708161fd75e49548"
    header = git(workspace, "cat-file", "-p", "HEAD").split("\n\n", 1)[0].splitlines()
    require([line for line in header if line.startswith("parent ")] == [f"parent {parent}"],
            "wrong SDK gateway re-anchor parent")
    prior = git(workspace, "cat-file", "-p", parent).split("\n\n", 1)[0].splitlines()
    require([line for line in prior if line.startswith("parent ")] == ["parent 39238e3ff92e247c643d93fbfde9ea1249f5ed82"],
            "wrong original reporter diagnostic ancestry")
    changed = git(workspace, "diff", "--name-only", "--no-renames", parent, "HEAD").splitlines()
    require(changed == [".github/diagnostics/sdk-ws-rotation/manifest.json",
                        ".github/diagnostics/sdk-ws-rotation/verify.py",
                        ".github/workflows/diagnose-sdk-ws-rotation.yml"], "re-anchor changed diagnostic fixture inputs")
    for name, sha in manifest["goFixtureSHA256"].items():
        require(digest((inputs / name).read_bytes()) == sha, f"Go fixture digest mismatch: {name}")

    runtime = manifest["gatewayRuntimeObjects"]
    require(all(git(candidate, "rev-parse", "HEAD:" + path) == oid for path, oid in runtime.items()),
            "unexpected current Go gateway source")
    product = manifest["product"][sdk]
    source = {
        "diagnostic": revision,
        "runID": os.environ["GITHUB_RUN_ID"],
        "runAttempt": os.environ["GITHUB_RUN_ATTEMPT"],
        "runnerOS": os.environ["RUNNER_OS"],
        "runnerArch": os.environ["RUNNER_ARCH"],
        "checkout": manifest["checkout"],
        "baseTree": manifest["baseTree"],
        "manifestSHA256": digest(manifest_path.read_bytes()),
        "sourceReplaySHA256": manifest["sourceReplaySHA256"],
        "gatewayRuntimeObjects": runtime,
        "sdk": sdk,
        "product": product,
    }
    mode = sys.argv[1]
    if mode == "bind":
        bind(inputs, candidate, sdk, manifest)
        evidence.mkdir(parents=True, exist_ok=False)
        save_json(evidence / "source.json", source)
        return
    require(mode == "verify", f"unexpected command: {mode}")
    require(read_json(evidence / "source.json") == source, "source changed between bind and verify")
    check_source(candidate, manifest["checkout"], product)
    names = manifest["testNames"]
    if sdk == "typescript":
        reports = typescript_reports(evidence, names[sdk])
    elif sdk == "dart":
        reports = dart_reports(evidence, names)
    else:
        reports = kotlin_reports(evidence, names[sdk])
    if sdk != "dart":
        link = "gateway-package-trees.tsv"
        direct = ("pkg/lux/api", "pkg/lux/auth", "pkg/lux/luvia", "pkg/lux/rpc")
        linked = (evidence / link).read_text(encoding="utf-8").splitlines()
        require(linked == [f"{path}\t{runtime[path]}" for path in direct], "gateway did not link the current Go packages")
        reports.append(link)
    save_json(evidence / "verification.json", {
        **source,
        "namedTests": names[sdk] if sdk != "dart" else {"vm": names["dart"], "node": names["dartWeb"]},
        "reportSHA256": {name: digest((evidence / name).read_bytes()) for name in reports},
    })


if __name__ == "__main__":
    main()
