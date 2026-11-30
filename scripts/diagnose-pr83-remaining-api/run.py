#!/usr/bin/env python3
"""Replay the remaining confirmed leaves using the formal stock profiles."""

from hashlib import sha256
import json
import os
import re
from pathlib import Path
import runpy
import shutil
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "pr83-remaining-api"
OUT = ROOT / ".tmp" / (NAME + "-native")
SUMMARY = OUT.parent / (NAME + "-summary.json")
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
HEAD = "4ef1b1a267ab24b35c1e97cdf752756c3ca14196"
SOURCE = {
    "A": {"sha": BASE, "tree": "a19a07dec0b57e1477a34b49971bda58ec4218e7"},
    "H": {"sha": HEAD, "tree": "81f806f21c98c989475de115056dac2042ef751e"},
}
ENGINE = "0bbbe20156af2fccc04f41e0b7401c06446bacc5"
ENGINE_SHA = "6cffaa566f25e2e027b82edc9598255ce732293b355a0313c6f73a4538ea5efc"
PROFILE_SHA = "91f603ea09eda28dfd60a961f19f1e3376b283789d20d78f4e43b59915d6f7d9"
SLOTS = range(1, 5)
FILES = {f".github/workflows/diagnose-{NAME}.yml", str(Path(__file__).resolve().relative_to(ROOT))}
REF = "refs/heads/diagnostics/" + NAME
REPO = "light-speak/luxo"
FORMAL_RUN = 46313958809
FORMAL = {
    "01": {"job": 141507570188, "artifact": 15331564843,
           "logSHA256": "cedf7acce9292be77e9527d1cfb0fc941f174fe50e81399a827c0d87cb7a413c",
           "sha256": "dead9d13270df86688c337eaf3e61e56f18056de54159730fb243f57c580c2d4"},
    "05": {"job": 141507570194, "artifact": 15332072546,
           "logSHA256": "1ce94925011453aed4c3e73184889f5ac28b0a1c42e837d300603c0db125cdcd",
           "sha256": "0bba8711ba1211b14af7d1fa23c9eed0d94b550aef69a9b4df02011b05631104"},
    "08": {"job": 141507570205, "artifact": 15331739656,
           "logSHA256": "fe47d40576e735791d5ec143c804f40f659d53f33f399553706d9ce788bea72e",
           "sha256": "72eedfb2c2f946abc9edfe327cd7dc45d782ca510189bac9016822c56d562bd6"},
}
PACKAGE = "pkg/lux/api"
INTEL = "Intel(R) Xeon(R) 6975P-C"
AMD = "AMD EPYC 7763 64-Core Processor"
FIXTURES = {
    "handler_panic_bench_test.go": "01122e4a09e5c6d6a20018f47566fb801ad4888db504fd9d2c932be56146e302",
    "request_unicode_bench_test.go": "19e7c0283fa89c679533f893b688eaacb345fd9bf01409017b15753759f7ddc4",
    "binary_selection_bench_test.go": "28b8dc4368329a2c150ad5d808c5cfdabdf584ee98981fe8eadb21ac28c3b46d",
}
LOG_FIXTURE = "request_log_async_test.go"
LOG_FIXTURE_SHA = {
    "A": "ce47aebb7d132885536fe9eb2fb4a12b1f08d7b0d68ecc3b5f24b10b4dd720dc",
    "H": "18953d4af73fe0cdc9d8cbced337215e73f2eade18d892a31322534ca3a9c022",
}
LOG_BENCH_SHA = "fb471af3aac33b78bc95c48e940b3895c3638e301f82e84026c471126d798fb6"
C_ENV = {"CC": "gcc", "CXX": "g++", "CGO_CFLAGS": "-O2 -g", "CGO_CPPFLAGS": "", "CGO_CXXFLAGS": "-O2 -g",
         "CGO_FFLAGS": "-O2 -g", "CGO_LDFLAGS": "-O2 -g", "GOEXPERIMENT": ""}
API_OVERLAY = "13ed9b58f43344fc4beee5c168faad0ba0fb4ab7d411541d9005b76d559a45d0"
OVERLAYS = {"01": "97de0ac5d2ed7d48121407c09f77362880de891ea94ec37bb3603e7e36464a81",
            "05": API_OVERLAY, "08": API_OVERLAY}
DIFF = {
    "internal/benchlayout/layout_test.go", "internal/benchlayout/profile.go",
    "pkg/lux/api/request_log_async.go", "pkg/lux/api/request_log_async_test.go",
    "scripts/benchplan/inventory.go", "scripts/benchplan/profiles_test.go",
    "scripts/benchrun/linked_fixtures_test.go", "scripts/benchrun/main.go",
    "scripts/benchrun/transport_fixtures.go", "scripts/benchrun/transport_fixtures_test.go",
}


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call("git", "--no-replace-objects", *args, cwd=cwd)


def text(data):
    return data.decode().strip()


def sha(data):
    return sha256(data).hexdigest()


def scopes(Scope):
    widths = (1, 128, 16)
    return {
        "01": Scope(INTEL, FORMAL["01"]["job"], PACKAGE, "api-handler-panic",
                    ("BenchmarkHandlerResponseBuffer/Empty",), "BenchmarkHandlerResponseBuffer",
                    r"BenchmarkHandlerResponseBuffer|callHandler"),
        "05": Scope(INTEL, FORMAL["05"]["job"], PACKAGE, "api-non-identity",
                    ("BenchmarkWSJSONEnvelopeUnicode/ascii1024/before",), "BenchmarkWSJSONEnvelopeUnicode",
                    r"BenchmarkWSJSONEnvelopeUnicode|parseWSEnvelopeBeforeUnicode|parseWSEnvelopeUnicode"),
        "08": Scope(AMD, FORMAL["08"]["job"], PACKAGE, "api-non-identity",
                    tuple(f"BenchmarkBinarySelection/width={width}/selected=1/branches=0/request" for width in widths)
                    + ("BenchmarkHTTPCompletionSampling/0",), "BenchmarkBinarySelection",
                    r"BenchmarkBinarySelection|BenchmarkHTTPCompletionSampling|ParseBinaryRequestInto|decodeFieldMask|logHTTPCompletion"),
    }


def activation():
    active = text(git("rev-parse", "HEAD"))
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF")
    need(tuple(os.environ[key] for key in keys) == (active, REPO, "push", REF), "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == HEAD, "unexpected diagnostic parent")
    delta = set(text(git("diff", "--no-renames", "--name-status", HEAD, active)).splitlines())
    need(delta == {"A\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


def binding(engine):
    need(text(git("merge-base", BASE, HEAD)) == BASE, "formal product revisions are unrelated")
    need(set(text(git("diff", "--no-renames", "--name-only", BASE, HEAD)).splitlines()) == DIFF, "unexpected product delta")
    for role, arm in SOURCE.items():
        revision = arm["sha"]
        need(text(git("rev-parse", revision + "^{tree}")) == arm["tree"], "wrong formal product tree")
        need(all(sha(git("show", f"{revision}:{PACKAGE}/{path}")) == digest for path, digest in FIXTURES.items()),
             "formal benchmark fixture differs")
        log_fixture = git("show", f"{revision}:{PACKAGE}/{LOG_FIXTURE}")
        benchmark = re.search(rb"^func BenchmarkHTTPCompletionSampling\([^\n]+\n.*?^}\n", log_fixture, re.M | re.S)
        need(sha(log_fixture) == LOG_FIXTURE_SHA[role] and benchmark is not None and sha(benchmark[0]) == LOG_BENCH_SHA,
             "HTTP completion fixture differs")
    return {"source": SOURCE, "formalRun": FORMAL_RUN, "formalAttempt": 1, "harness": engine["HARNESS"],
            "pairedEngine": ENGINE, "pairedEngineSHA256": ENGINE_SHA, "formalArtifacts": FORMAL,
            "compilerEnvironment": C_ENV, "fixtureSHA256": FIXTURES, "logFixtureSHA256": LOG_FIXTURE_SHA,
            "completionBenchmarkSHA256": LOG_BENCH_SHA, "overlaySHA256": OVERLAYS,
            "scopes": {key: {**case._asdict(), "selectors": list(case.selectors)} for key, case in engine["SCOPES"].items()}}


def normalized_dependencies(raw, package):
    prefix = ("github.com/light-speak/luxo/" + package + ".test\t").encode()
    rows, count = [], 0
    for row in raw.splitlines():
        if row.startswith(prefix):
            fields = row.split(b"\t")
            need(len(fields) == 4 and fields[-1].startswith(b"/") and b"," not in fields[-1], "invalid generated test main")
            row = b"\t".join((*fields[:-1], b"<generated test main>"))
            count += 1
        rows.append(row)
    need(count == 1, "expected one generated test main")
    return b"\n".join(rows) + b"\n"


def compiler_receipt(go):
    settings = json.loads(call(go, "env", "-json", *C_ENV, "GOGCCFLAGS"))
    need({name: settings[name] for name in C_ENV} == C_ENV, "formal C or Go flags differ")
    return {"goEnv": settings, "ccVersion": text(call(settings["CC"], "--version")),
            "runnerImageVersion": os.environ.get("ImageVersion")}


def check_compiler_receipt(data):
    need(all(data["goEnv"].get(name) == value for name, value in C_ENV.items()), "archived compiler flags differ")
    need(data["ccVersion"] and data["runnerImageVersion"], "archived compiler identity missing")


def configure(checkout):
    need(text(git("rev-parse", "HEAD", cwd=checkout)) == ENGINE, "wrong paired engine revision")
    entry = checkout / "scripts/diagnose-pr83-query-first/run.py"
    need(sha(entry.read_bytes()) == ENGINE_SHA, "reviewed engine source differs")
    engine = runpy.run_path(str(entry))["main"].__globals__
    selected = scopes(engine["Scope"])
    compile_arm, verify_scope, run, write = (engine[key] for key in ("compile_arm", "verify_scope", "run", "write"))

    def compile_with_record(go, tools, wrapper, runtime, role, source, work, output, case, native):
        binary = compile_arm(go, tools, wrapper, runtime, role, source, work, output, case, native)
        path = output / role / (case.stem + ".dependencies.tsv")
        raw = path.with_suffix(".raw.tsv")
        path.rename(raw)
        path.write_bytes(normalized_dependencies(raw.read_bytes(), case.package))
        return binary

    def verify_record(archive, runtime, key, case, result):
        check_compiler_receipt(json.loads(archive.read("compiler-settings.json")))
        for role in SOURCE:
            path = f"{key}/{role}/{case.stem}.dependencies"
            need(archive.read(path + ".tsv") == normalized_dependencies(archive.read(path + ".raw.tsv"), case.package),
                 "archived dependency normalization differs")
            if key == "08":
                for label in ("symbols", "hot"):
                    need(b"BenchmarkHTTPCompletionSampling" in archive.read(f"{key}/{role}/{label}.txt"),
                         "linked HTTP completion benchmark missing")
        return verify_scope(archive, runtime, key, case, result)

    def run_with_record(runtime, path, route):
        need(route is not None and route["matched"], "timing requires a matching runner")
        go = shutil.which("go")
        need(go is not None, "missing Go compiler")
        compiler = compiler_receipt(go)
        check_compiler_receipt(compiler)
        write(OUT / "compiler-settings.json", compiler)
        run(runtime, path, route)

    def write_named(path, data):
        old_summary = OUT.parent / "pr83-query-first-summary.json"
        write(SUMMARY if path == old_summary else path, data)

    engine.update(ROOT=ROOT, OUT=OUT, NAME=NAME, REF=REF, FILES=FILES, BASE=BASE, HEAD=HEAD, SOURCE=SOURCE,
                  SLOTS=SLOTS, SCOPES=selected, CPUS={case.cpu for case in selected.values()},
                  PROFILE_SHA=PROFILE_SHA, OVERLAY_DIGESTS=OVERLAYS, call=call, git=git, activation=activation,
                  binding=lambda: binding(engine), compile_arm=compile_with_record, verify_scope=verify_record,
                  run=run_with_record, write=write_named)
    return engine


if __name__ == "__main__":
    need(sys.argv[1:] in ([], ["--probe"], ["--summarize"]), "use --probe or --summarize")
    configure(OUT.parent / "pr83-remaining-engine")["main"]()
