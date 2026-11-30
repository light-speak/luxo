#!/usr/bin/env python3
"""Replay the remaining confirmed leaves using the formal stock profiles."""

from hashlib import sha256
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "pr84-confirmed-leaves"
OUT = ROOT / ".tmp" / (NAME + "-native")
SUMMARY = OUT.parent / (NAME + "-summary.json")
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
HEAD = "e995aac7e6c2c3173d57879ea418d118e60c7103"
FORMAL_HEAD = "a18031f1c3d9f395989cc9ae197568ef788f3a24"
FORMAL_TREE = "e1de3770c8c4ee5ff1828459af5cec37204ffaa9"
SOURCE = {
    "A": {"sha": BASE, "tree": "a19a07dec0b57e1477a34b49971bda58ec4218e7"},
    "H": {"sha": HEAD, "tree": "60c533fbaab3390abb67b7ac5ca1aa7d7c0d2cba"},
}
ENGINE = "0bbbe20156af2fccc04f41e0b7401c06446bacc5"
ENGINE_SHA = "6cffaa566f25e2e027b82edc9598255ce732293b355a0313c6f73a4538ea5efc"
PROFILE_SHA = "7d212d3a143c70f8978c46ccd56b12e5aaa184cb06bdb061b1dbade9a1e5dad3"
SLOTS = range(1, 5)
FILES = {f".github/workflows/diagnose-{NAME}.yml", str(Path(__file__).relative_to(ROOT))}
REF = "refs/heads/diagnostics/" + NAME
REPO = "light-speak/luxo"
DIAGNOSTIC_PARENT = "a1d7276703d0bb871f4f24a337d179ae2bf08f3c"
FORMAL_RUN = 46330758742
QUALIFIED_RUNNER = {'run': 46335844321,
 'attempt': 1,
 'diagnostic': 'a1d7276703d0bb871f4f24a337d179ae2bf08f3c',
 'scope': '08',
 'cpu': 'AMD EPYC 7763 64-Core Processor',
 'artifacts': [{'artifact': 15339594429,
                'digest': 'sha256:2d8d45686ef834c371508dabd4825b428338f31977bbe99204413fadfe6014e3',
                'boot': '4f757e3b-23c2-4bef-be10-ca78d90ff6ce',
                'slot': 1},
               {'artifact': 15340545392,
                'digest': 'sha256:7a20bd46adf7e5ac9714321ac7073331c176ebdad84e259b9806749ed2468fae',
                'boot': '4534dcf4-f056-4f63-8121-a9170552f507',
                'slot': 2},
               {'artifact': 15339504557,
                'digest': 'sha256:aa4fd8a405c965d7d357d47d2ed8fac39ff5b69a2537ffa4bff62b2467fa643e',
                'boot': 'bd6e815b-a171-4046-b7be-aefcbdeaa9eb',
                'slot': 3}]}
FORMAL = {
    "01": {"artifact": 15338666490, "logSHA256": "94a88f95b653776a06c0663a7cc6098c954a0c87c7d27f58038dd7ccad99bd6b",
           "sha256": "625768ac5875da309b179dda65321408ef5cd1a04acc6b182cb739d0f4e6ec05"},
    "07": {"artifact": 15338896511, "logSHA256": "25bf9ba26f28ef32fae1aef6eea68eb4cc6cbab5087541fe995cc45f9a927e6f",
           "sha256": "1b378273afb2c626f1596484b1a0f2aad281e923ee1ddc8fa4dbf0dff3bc71a1"},
    "08": {"artifact": 15338811463, "logSHA256": "70e26fceb96450e5731e9be74df224b7b126f9883e41059070c8947fcaf23aaf",
           "sha256": "a0199adede78de333f019771714c8887f67ab319e98b8b96588a5e8cb87c863a"},
}
FIXTURES = {
    "pkg/lux/api/stream_bench_test.go": "7b25510f1e0dd365682002af9d64985a5a4700b6d1cc4b5371ca7f732517f8a7",
    "pkg/lux/api/protocol_bench_test.go": "c693f55e6eb129196c5803be1aa625c075c5661d4ba50acb36dd375aae5bf10b",
    "pkg/lux/rpc/error_data_bench_test.go": "cf9bc86385b1c6d292d28d797e19ca9a6a9240f47b3597d1c402a3d481d53c12",
}
C_ENV = {"CC": "gcc", "CXX": "g++", "CGO_CFLAGS": "-O2 -g", "CGO_CPPFLAGS": "", "CGO_CXXFLAGS": "-O2 -g",
         "CGO_FFLAGS": "-O2 -g", "CGO_LDFLAGS": "-O2 -g", "GOEXPERIMENT": ""}
API_OVERLAY = "13ed9b58f43344fc4beee5c168faad0ba0fb4ab7d411541d9005b76d559a45d0"
OVERLAYS = {"01": API_OVERLAY, "07": "1ed917899c87524c8984d393b70c48fd8bc6c141a9c83f6f3cce6109e4ece23e", "08": API_OVERLAY}
DIFF = {"pkg/lux/api/trace.go", "pkg/lux/api/trace_encoding_test.go"}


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
    return {
        "01": Scope("AMD EPYC 9V45 96-Core Processor", 141560607156, "pkg/lux/api", "api-non-identity",
                    ("BenchmarkStreamEncodingErrors/subscribers=64/checked=true",), "BenchmarkStreamEncodingErrors",
                    r"BenchmarkStreamEncodingErrors|DispatchPreparedEvent|cachedStreamEncoding|enqueueStreamData|api\.DecodeDebugTrace"),
        "07": Scope("AMD EPYC 9V74 80-Core Processor", 141560607159, "pkg/lux/rpc", "default",
                    ("BenchmarkRPCErrorReaderReuse/text/label/reuse",), "BenchmarkRPCErrorReaderReuse",
                    r"BenchmarkRPCErrorReaderReuse|benchmarkRPCErrorReaderText|rpcErrorData.*AppendText|decodeTracedResponse|api\.DecodeDebugTrace"),
    }


def activation():
    active = text(git("rev-parse", "HEAD"))
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF")
    need(tuple(os.environ[key] for key in keys) == (active, REPO, "push", REF), "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == DIAGNOSTIC_PARENT, "unexpected diagnostic parent")
    delta = set(text(git("diff", "--no-renames", "--name-status", DIAGNOSTIC_PARENT, active)).splitlines())
    need(delta == {"M\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    return active, os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"]


def binding(engine):
    need(text(git("merge-base", BASE, HEAD)) == BASE, "formal product revisions are unrelated")
    need(set(text(git("diff", "--no-renames", "--name-only", BASE, HEAD)).splitlines()) == DIFF, "unexpected product delta")
    need(text(git("rev-parse", FORMAL_HEAD + "^{tree}")) == FORMAL_TREE and
         text(git("show", "-s", "--format=%P", HEAD)) == FORMAL_HEAD and
         text(git("diff", "--no-renames", "--name-only", FORMAL_HEAD, HEAD)) == "pkg/lux/api/trace_encoding_test.go",
         "candidate differs outside the reviewed follow-up test")
    for arm in SOURCE.values():
        revision = arm["sha"]
        need(text(git("rev-parse", revision + "^{tree}")) == arm["tree"], "wrong formal product tree")
        need(all(sha(git("show", f"{revision}:{path}")) == digest for path, digest in FIXTURES.items()), "formal benchmark fixture differs")
    return {"source": SOURCE, "formalSource": {"base": BASE, "head": FORMAL_HEAD, "headTree": FORMAL_TREE},
            "previouslyQualifiedRunner": QUALIFIED_RUNNER,
            "formalRun": FORMAL_RUN, "formalAttempt": 1, "harness": engine["HARNESS"],
            "pairedEngine": ENGINE, "pairedEngineSHA256": ENGINE_SHA, "formalArtifacts": FORMAL,
            "compilerEnvironment": C_ENV, "fixtureSHA256": FIXTURES, "overlaySHA256": OVERLAYS,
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
    configure(OUT.parent / "pr84-witness-engine")["main"]()
