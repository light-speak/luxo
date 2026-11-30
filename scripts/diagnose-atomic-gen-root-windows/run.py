#!/usr/bin/env python3
"""Qualify the ca52 Gen root boundary on native Windows; never measure performance."""
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/atomic-gen-root-windows-evidence"
PRODUCT = ROOT / ".tmp/atomic-gen-root-windows-product"


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def cmd(*arguments, cwd=ROOT, env=None):
    proc = subprocess.run(arguments, cwd=cwd, env=env,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    require(proc.returncode == 0, "command failed: " + " ".join(map(str, arguments)) + "\n" +
            proc.stderr.decode("utf-8", errors="backslashreplace"))
    return proc.stdout.decode("utf-8").strip()


def save(name, data):
    (OUT / name).write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def apply_source(bundle, packed_sha, raw_sha, tree, name):
    packed = bundle.read_bytes()
    require(sha(packed) == packed_sha, "wrong compressed " + name)
    raw = gzip.decompress(packed)
    require(sha(raw) == raw_sha, "wrong source " + name)
    path = OUT / (name + ".patch")
    path.write_bytes(raw)
    cmd("git", "apply", "--index", "--whitespace=error-all", str(path), cwd=PRODUCT)
    require(cmd("git", "write-tree", cwd=PRODUCT) == tree, "wrong exact " + name + " tree")


def run():
    manifest = json.loads((HERE / "binding.json").read_text(encoding="utf-8"))
    require(sha(Path(__file__).read_bytes()) == manifest["driverSHA256"], "wrong native driver")
    require(sys.platform == "win32", "native Windows execution required")
    require((os.environ["GITHUB_REPOSITORY"], os.environ["GITHUB_REF"], os.environ["GITHUB_EVENT_NAME"]) ==
            ("light-speak/luxo", manifest["ref"], "push"), "wrong native workflow event")
    require(cmd("git", "rev-parse", "HEAD") == os.environ["GITHUB_SHA"], "wrong native checkout")
    header = cmd("git", "cat-file", "-p", "HEAD").split("\n\n", 1)[0]
    require([line for line in header.splitlines() if line.startswith("parent ")] ==
            ["parent " + manifest["parent"]], "wrong native workflow parent")
    require(cmd("git", "rev-parse", "HEAD", cwd=PRODUCT) == manifest["mainCommit"] and
            cmd("git", "write-tree", cwd=PRODUCT) == manifest["mainTree"], "wrong original product checkout")
    actual_go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(actual_go == manifest["go"] and not os.getenv("GOFLAGS"), "wrong Windows toolchain")
    source = manifest["source"]
    apply_source(ROOT / source["bundle"], source["gzipSHA256"], source["patchSHA256"],
                 source["tree"], "product")
    overlay = manifest["testOverlay"]
    apply_source(HERE / overlay["bundle"], overlay["gzipSHA256"], overlay["patchSHA256"],
                 overlay["tree"], "tests-only")
    paths = cmd("git", "diff", "--cached", "--name-only", source["tree"], cwd=PRODUCT).splitlines()
    require(paths == overlay["paths"] and all(path.endswith("_test.go") for path in paths),
            "native tests changed product source")
    require(cmd("git", "rev-parse", ":go.mod", ":go.sum", cwd=PRODUCT).splitlines() ==
            manifest["moduleBlobs"], "native module graph changed")
    workspace = OUT / "native.work"
    modules = [PRODUCT, PRODUCT / "cmd/luxo", PRODUCT / "pkg/lux/pg"]
    uses = "".join("  " + json.dumps(str(path)) + "\n" for path in modules)
    replace = "".join("  " + module + " v1.0.0-beta.1 => " + json.dumps(str(path)) + "\n"
                      for module, path in zip(("github.com/light-speak/luxo", "github.com/light-speak/luxo/pkg/lux/pg"),
                                              (modules[0], modules[2])))
    workspace.write_text("go 1.27.4\nuse (\n" + uses + ")\nreplace (\n" + replace + ")\n", encoding="utf-8")
    scratch = OUT / "test-scratch"
    scratch.mkdir()
    env = {**os.environ, "GOWORK": str(workspace), "TMPDIR": str(scratch), "TEMP": str(scratch), "TMP": str(scratch)}
    for module, expected in zip(("github.com/light-speak/luxo", "github.com/light-speak/luxo/pkg/lux/pg"),
                                (modules[0], modules[2])):
        require(Path(cmd("go", "list", "-m", "-f", "{{.Dir}}", module, cwd=modules[1], env=env)).resolve() ==
                expected.resolve(), "native build used an external module")
    save("source.json", {**manifest, "workflow": os.environ["GITHUB_SHA"], "actualGo": actual_go,
                          "productionTreeUnchanged": True, "performanceMeasured": False})
    args = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=10m",
            "-coverprofile=" + str(OUT / "cli.cover"), "-run", manifest["testPattern"], "."]
    save("command.json", {"argv": args, "cwd": str(modules[1])})
    proc = subprocess.run(args, cwd=modules[1], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (OUT / "tests.jsonl").write_bytes(proc.stdout)
    test_output = proc.stdout.decode("utf-8")
    events = [json.loads(line) for line in test_output.splitlines() if line.startswith("{")]
    passed = {event["Test"] for event in events if event.get("Action") == "pass" and "Test" in event}
    save("passed.json", sorted(passed))
    require(proc.returncode == 0, "native Gen tests failed; preserve raw output")
    require(not any(event.get("Action") in ("fail", "skip") for event in events), "native failure or skip")
    require(set(manifest["requiredTests"]) <= passed, "missing exact native PASS names")
    require(not (set(manifest["nonWindowsOnlyTests"]) & passed), "rename prevention miscounted as identity coverage")
    text = "".join(event.get("Output", "") for event in events)
    observed = re.findall(r"stage=prepare/rename identityCheckReached=false controlErrno=(\d+) resultErrno=(\d+)", text)
    require(len(observed) == 3 and all(a == b and int(a) in (5, 32) for a, b in observed),
            "native rename stage or exact control errno mismatch")
    coverage = (OUT / "cli.cover").read_text(encoding="utf-8")
    identity = [line for line in coverage.splitlines()
                if line.startswith("github.com/light-speak/luxo/cmd/luxo/gen_plan.go:69.3,70.1 ")]
    require(len(identity) == 1 and int(identity[0].split()[2]) > 0,
            "real cwd change did not reach the project identity rejection")
    cmd("git", "diff", "--exit-code", "--", cwd=PRODUCT)
    require(cmd("git", "write-tree", cwd=PRODUCT) == overlay["tree"], "native source changed while testing")
    require(not list(scratch.iterdir()), "native tests retained their owned scratch")
    save("result.json", {"namedTestsPassed": True, "realCwdIdentityBlockHit": True,
                          "blockedRenameObservedErrnos": observed, "blockedRenameIsIdentityCoverage": False,
                          "performanceMeasured": False, "fullGenReleaseQualified": False})


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    save("started.json", {"workflow": os.getenv("GITHUB_SHA"),
                          "driverSHA256": sha(Path(__file__).read_bytes())})
    try:
        run()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n", encoding="utf-8")
        raise SystemExit(str(error))
