#!/usr/bin/env python3
"""Verify native source arms before the incremental path-index comparison."""

from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
D = runpy.run_path(str(HERE / "run.py"))
ROOT = D["ROOT"]
OUT = ROOT / ".tmp" / "path-claims-native"
REQUIRED = {
    "TestGenerationPublicationRejectsAliasedDestinations",
    "TestGenerationPublicationRejectsLateRedirectCollision",
    "TestInspectGenerationOperationsSkipsWithoutClaimingAPath",
    "TestInspectGenerationOperationsReportsSkippedLogicalDuplicateBeforeRootError",
    "TestDeployComposeRetainedPropagatesNativeIOFaults",
}
PATTERN = r"^(TestGenerationPublicationRejectsAliasedDestinations|TestInspectGenerationOperations.*|TestGenerationPublicationRejectsLateRedirectCollision|TestDeployCompose.*|TestGenerationPreparationHonorsCancellationAfterInspection)$"
BASE_BINARY = "f8715abcc31998093450cb0922c61f0528fecb5076c7f2a6dfdf27d18336aead"


def main():
    OUT.mkdir(parents=True)
    manifest = json.loads((HERE / "binding.json").read_bytes())
    require, cmd, save = (D[key] for key in ("require", "cmd", "save"))
    require(sha256((HERE / "run.py").read_bytes()).hexdigest() == manifest["diagnosticRunnerSHA256"],
            "the release comparison runner changed")
    require(os.geteuid() > 0 and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS"),
            "noncanonical test environment")
    go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(go == manifest["go"], "wrong native Go toolchain")
    revision = D["event"](manifest)
    scope = manifest["comparisonScopes"]["path-claims"]
    results = {}
    with TemporaryDirectory(dir=ROOT / ".tmp", prefix="path-claims-native-") as temporary, ExitStack() as resources:
        work = Path(temporary)
        sources = D["checkout_layer"](manifest, scope, resources, work)
        tools, scratch = work / "tools", work / "scratch"
        tools.mkdir()
        scratch.mkdir()
        for arm, source in sources.items():
            binary = D["compile_cli"](source, arm, tools, manifest, "gen")
            binary_sha = sha256(binary.read_bytes()).hexdigest()
            proc = subprocess.run(
                [binary, "-test.v", "-test.count=1", "-test.timeout=4m", "-test.run=" + PATTERN],
                cwd=source / "cmd/luxo", env={**os.environ, "TMPDIR": str(scratch)}, check=False,
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=280,
            )
            (OUT / (arm + ".log")).write_text(proc.stdout)
            passed = re.findall(r"^\s*--- PASS: (\S+)", proc.stdout, re.M)
            require(proc.returncode == 0 and not re.search(r"^\s*--- (FAIL|SKIP):", proc.stdout, re.M)
                    and REQUIRED <= set(passed), "native focused test failed or skipped")
            require(sha256(binary.read_bytes()).hexdigest() == binary_sha, "functional binary changed")
            results[arm] = {"sha256":binary_sha, "testsPassed":sorted(passed)}
        base_tests = set(results["Main"]["testsPassed"])
        trial_tests = set(results["Gen"]["testsPassed"])
        new_test = "TestInspectGenerationOperationsSkipsWithoutClaimingAPath/redirect_after_direct"
        require(new_test not in base_tests and trial_tests == base_tests | {new_test},
                "the path-index candidate must keep every baseline test and add the late redirect case")
    save(OUT / "result.json", {
        "nativeFunctionalPassed":True, "sourceTrees":{
            scope["baseRole"]: scope["baseTree"],
            "Gen":manifest["sourceArms"][scope["candidateArm"]]["tree"],
        },
        "revision":revision, "run":os.environ["GITHUB_RUN_ID"], "attempt":os.environ["GITHUB_RUN_ATTEMPT"],
        "earlierC2BinaryMatches":results["Main"]["sha256"]==BASE_BINARY,
        "binaries":results, "scratchRemoved":not work.exists(),
    })


if __name__ == "__main__":
    main()
