#!/usr/bin/env python3
"""Run the original 9V45 trace-header witness with the staged decoder repair."""

from base64 import b64decode
from functools import lru_cache
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ORIGINAL = HERE / "run.py"
PARENT = "d7c310eddb4618171abafabe509415c655f2ef4d"
PARENT_TREE = "aa90dd1fa4cb89992c71b0913d75890bab045856"
PRIOR_SHA = "dc775b4ef9ad7dc39ee64d5ffd6601fddb124ad7bf3193f93a8ebd93e19b2688"
if sha256(ORIGINAL.read_bytes()).hexdigest() != PRIOR_SHA:
    raise RuntimeError("previous benchmark harness source differs")
prior = runpy.run_path(str(ORIGINAL))["main"].__globals__
ROOT = prior["ROOT"]
NAME = "pr84-bounded-header-native"
REF = "refs/heads/diagnostics/" + NAME
OUT = ROOT / ".tmp" / NAME
PACKAGE = prior["PACKAGE"]
MODULE = "github.com/light-speak/luxo/" + PACKAGE
ORIGINAL_HEAD = prior["HEAD"]
CANDIDATE_TREE = "e1de3770c8c4ee5ff1828459af5cec37204ffaa9"
PATCH_SHA = "093b687972075b60ac7d2d637e73579ed00013e02c3caca62b23243f522b7e3f"
PATCH_PATH = HERE / "bounded-header.patch.b64"
PATCH_FILES = {
    f"{PACKAGE}/trace.go": "aca61c0701ea0ad2836d6e588059726be7786db722024953e1e4591158812b83",
    str(prior["TRACE_TEST"]): "2dbf3213a08eb80a9d7b4240ebf217915a0913f8c2bc5f6e1f89ba10cda6d5f7",
}
FILES = {f".github/workflows/diagnose-{NAME}.yml", str(Path(__file__).resolve().relative_to(ROOT)),
         str(PATCH_PATH.relative_to(ROOT))}
PREVIOUS_TRACE_HEADER = {"run": 46318809368, "attempt": 1, "artifact": 15332964733,
                         "sha256": "d7734455cfe8729767c786229463b52d898b3f1a202c38e210a04b5571bc6f19"}
REGRESSION_SELECTOR = "^TestDebugTrace"
REGRESSION_COUNT = 27
REGRESSION_REQUIRED = {
    "TestDebugTraceHeaderKeepsCurrentBoundaryAndHistoricalValues",
    "TestDebugTraceRejectsOutOfBudgetInputBeforeParsing",
    "TestDebugTraceLargeHeaderValidatesBase64AndVersion",
    "TestDebugTraceNewlinePaddedHeaderAllocatesOnlyDecodedSize",
    "TestDebugTraceFailureMarkerValidation",
}
COVERAGE_RANGE = (643, 689)
need, call, git, text, write, sha = (prior[key] for key in ("need", "call", "git", "text", "write", "sha"))
old_binding, old_archive, old_execute, old_verify = (
    prior[key] for key in ("binding", "archive_source", "execute_mode", "verify_sample")
)


def activation():
    active = text(git("rev-parse", "HEAD"))
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF")
    need(tuple(os.environ[key] for key in keys) == (active, prior["REPO"], "push", REF), "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == PARENT, "unexpected diagnostic parent")
    need(text(git("rev-parse", PARENT + "^{tree}")) == PARENT_TREE, "unexpected diagnostic parent tree")
    delta = set(text(git("diff", "--no-renames", "--name-status", PARENT, active)).splitlines())
    need(delta == {"A\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


@lru_cache(maxsize=1)
def checked_product():
    patch = b64decode(b"".join(PATCH_PATH.read_bytes().splitlines()), validate=True)
    need(sha(patch) == PATCH_SHA, "staged product patch differs")
    OUT.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix="pr84-product-index-", dir=OUT.parent) as location:
        env = {**os.environ, "GIT_INDEX_FILE": str(Path(location) / "index")}
        call("git", "--no-replace-objects", "read-tree", ORIGINAL_HEAD, env=env)
        subprocess.run(["git", "--no-replace-objects", "apply", "--cached", "--whitespace=error", "-"],
                       cwd=ROOT, env=env, input=patch, check=True)
        tree = text(call("git", "--no-replace-objects", "write-tree", env=env))
    need(tree == CANDIDATE_TREE, "wrong staged product tree")
    paths = set(text(git("diff", "--no-renames", "--name-status", ORIGINAL_HEAD, tree)).splitlines())
    need(paths == {"M\t" + path for path in PATCH_FILES}, "unexpected staged product paths")
    content = {path: git("show", f"{tree}:{path}") for path in PATCH_FILES}
    need({path: sha(data) for path, data in content.items()} == PATCH_FILES, "wrong staged product content")
    return content


def binding():
    formal = old_binding()
    checked_product()
    return {**formal, "source": {"A": formal["source"]["A"], "H": {"tree": CANDIDATE_TREE}},
            "formalSource": formal["source"],
            "candidate": {"parent": ORIGINAL_HEAD, "patchSHA256": PATCH_SHA, "fileSHA256": PATCH_FILES,
                          "tree": CANDIDATE_TREE},
            "previousTraceHeader": PREVIOUS_TRACE_HEADER,
            "regression": {"selector": REGRESSION_SELECTOR, "count": REGRESSION_COUNT,
                           "required": sorted(REGRESSION_REQUIRED), "coverageRange": list(COVERAGE_RANGE),
                           "measured": False}}


def archive_source(role, target):
    old_archive(role, target)
    if role == "H":
        for path, data in checked_product().items():
            (target / path).write_bytes(data)


def verify_regression(raw, cover):
    rows = [json.loads(line) for line in raw.splitlines()]
    need(rows and all(row.get("Package") == MODULE and row["Action"] not in {"fail", "skip", "build-fail"}
                      for row in rows), "native debug-trace correctness test failed")
    passed = [row.get("Test") for row in rows if row["Action"] == "pass"]
    ran = [row["Test"] for row in rows if row["Action"] == "run"]
    need(passed.count(None) == 1 and len(ran) == len(set(ran)) == REGRESSION_COUNT and
         sorted(name for name in passed if name is not None) == sorted(ran) and REGRESSION_REQUIRED <= set(ran),
         "native debug-trace regression inventory differs")
    lines = cover.decode().splitlines()
    need(lines and lines[0] == "mode: set", "wrong native coverage mode")
    blocks = [tuple(map(int, match)) for match in re.findall(
        rf"^{re.escape(MODULE)}/trace\.go:(\d+)\.\d+,(\d+)\.\d+ (\d+) ([01])$", cover.decode(), flags=re.MULTILINE)]
    targeted = [row for row in blocks if COVERAGE_RANGE[0] <= row[0] <= row[1] <= COVERAGE_RANGE[1]]
    need(targeted and sum(row[2] * row[3] for row in targeted) > 0, "native coverage for header decoder missing")
    return {"passed": sorted(ran), "statements": sum(row[2] for row in targeted),
            "coveredStatements": sum(row[2] * row[3] for row in targeted),
            "uncoveredBlocks": [list(row[:2]) for row in targeted if row[3] == 0]}


def regression(go, head, work, output):
    profile = work / "bounded-header.cover"
    raw = output / "regression.jsonl"
    env = {**os.environ, "GOWORK": str(head / "go.work")}
    with raw.open("xb") as stream:
        subprocess.run([go, "test", "-p", "1", "-json", "-count=1", "-run", REGRESSION_SELECTOR,
                        "-coverprofile=" + str(profile), "./" + PACKAGE],
                       cwd=head, env=env, stdout=stream, stderr=subprocess.STDOUT, check=True)
    cover = profile.read_bytes()
    (output / "regression.cover").write_bytes(cover)
    write(output / "regression.json", verify_regression(raw.read_bytes(), cover))


def execute_mode(go, tools, wrapper, runtime, projector, arms, work, mode, native):
    need(native and mode == "trace-header", "only the native trace-header scope is enabled")
    result = old_execute(go, tools, wrapper, runtime, projector, arms, work, mode, native)
    regression(go, arms["H"], work, OUT / mode)
    return result


def verify_sample(archive, route_record, runtime):
    result = old_verify(archive, route_record, runtime)
    prefix = "trace-header/"
    tested = verify_regression(archive.read(prefix + "regression.jsonl"), archive.read(prefix + "regression.cover"))
    need(tested == json.loads(archive.read(prefix + "regression.json")), "wrong native regression receipt")
    result["trace-header"]["regression"] = tested
    return result


prior.update(NAME=NAME, OUT=OUT, MODES=("trace-header",), activation=activation, binding=binding,
             archive_source=archive_source, execute_mode=execute_mode, verify_sample=verify_sample)
prior["TRACE_TEST_SHA"] = {**prior["TRACE_TEST_SHA"], "H": PATCH_FILES[str(prior["TRACE_TEST"])]}
prior["HEADER_SPANS"] = {**prior["HEADER_SPANS"], "H": [[255, 269]]}


if __name__ == "__main__":
    need(sys.argv[1:] in ([], ["--probe"], ["--summarize"]), "use --probe or --summarize")
    prior["main"]()
