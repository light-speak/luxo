#!/usr/bin/env python3
"""Capture linked QueryFirst binaries on hosted Linux without timing samples."""

from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import struct
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ORIGINAL = HERE / "run.py"
if sha256(ORIGINAL.read_bytes()).hexdigest() != "6cffaa566f25e2e027b82edc9598255ce732293b355a0313c6f73a4538ea5efc":
    raise RuntimeError("reviewed QueryFirst harness changed")
prior = runpy.run_path(str(ORIGINAL))["compile_arm"].__globals__
ROOT = prior["ROOT"]
OUT = ROOT / ".tmp/pr83-query-first-linkage"
PARENT = "0bbbe20156af2fccc04f41e0b7401c06446bacc5"
REF = "refs/heads/diagnostics/pr83-query-first-linkage"
FILES = {".github/workflows/diagnose-pr83-query-first-linkage.yml", "scripts/diagnose-pr83-query-first/linkage.py"}
FORMAL_JOB = 141507570251
FORMAL_ARTIFACT = 15332600202
FORMAL_ARTIFACT_SHA = "580b39bc7babe76324d3251d2949257cddb9309e44a42442b74f1424445032de"
FORMAL_LOG_SHA = "2fc1336caf9554347cea0bdac3fda4670a9cf1fe2a5e68b433d9fd11bcf92933"
FORMAL_C_ENV = {"CC": "gcc", "CXX": "g++", "CGO_CFLAGS": "-O2 -g", "CGO_CPPFLAGS": "",
                "CGO_CXXFLAGS": "-O2 -g", "CGO_FFLAGS": "-O2 -g", "CGO_LDFLAGS": "-O2 -g"}
FIXTURE = "pkg/lux/pg/query_methods_bench_test.go"
FIXTURE_SHA = "6349849dc666666600b4ea427f13856a6fea3250f0c2a7b611e1177ffe14fa4d"
FIRST = r"pg\.\(\*queryReader\[.*\]\)\.First"
CASE = prior["SCOPES"]["07"]._replace(job=FORMAL_JOB, hot=r"BenchmarkQueryFirstContract|" + FIRST)
ALLOC = 0x2
EXECUTABLE = 0x4
NOBITS = 8
PT_LOAD = 1
ELF_HEADER = struct.Struct("<HHIQQQIHHHHHH")
ELF_PROGRAM = struct.Struct("<IIQQQQQQ")
ELF_SECTION = struct.Struct("<IIQQQQIIQQ")

need, call, git, text, write, sha = (prior[name] for name in ("need", "call", "git", "text", "write", "sha"))


def route():
    active = text(git("rev-parse", "HEAD"))
    expected = (active, prior["REPO"], "push", REF)
    env = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF")
    need(tuple(os.environ[key] for key in env) == expected, "unexpected diagnostic event")
    need(text(git("show", "-s", "--format=%P", active)) == PARENT, "unexpected diagnostic parent")
    delta = set(text(git("diff", "--no-renames", "--name-status", PARENT, active)).splitlines())
    need(delta == {"A\t" + path for path in FILES}, "unexpected diagnostic delta")
    need(all((ROOT / path).read_bytes() == git("show", f"{active}:{path}") for path in FILES),
         "diagnostic checkout differs from its commit")
    need(os.environ["RUNNER_ENVIRONMENT"] == "github-hosted" and text(call("uname", "-sm")) == "Linux x86_64"
         and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines()
         and text(call("getconf", "_NPROCESSORS_ONLN")) == "4", "expected a hosted Ubuntu 24.04 x86_64 runner with four CPUs")
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    need(len(models) == 1, "unexpected CPU model inventory")
    cpu = models.pop()
    return {"head": active, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "observedCPU": cpu, "referenceCPU": CASE.cpu, "referenceCPUMatched": cpu == CASE.cpu,
            "purpose": "linkage-and-1x-inventory", "referencePerformance": False, "timedProcesses": 0,
            "boot": prior["boot"]()}


def fingerprint(path):
    data = path.read_bytes()

    def region(offset, size):
        need(0 <= offset <= len(data) and 0 <= size <= len(data) - offset, "ELF file region is truncated")
        return data[offset:offset + size]

    need(region(0, 7) == b"\x7fELF\x02\x01\x01", "expected little-endian ELF64")
    kind, machine, version, entry, phoff, shoff, flags, ehsize, phsize, phnum, shsize, shnum, shnames = (
        ELF_HEADER.unpack(region(16, ELF_HEADER.size))
    )
    need(machine == 62 and kind in (2, 3) and version == 1 and ehsize == 64 and
         phsize == ELF_PROGRAM.size and shsize == ELF_SECTION.size and phnum > 0 and 0 < shnames < shnum,
         "unexpected x86_64 ELF header")
    segments = []
    for i in range(phnum):
        row = ELF_PROGRAM.unpack(region(phoff + i * phsize, phsize))
        ptype, perms, offset, address, physical, filesz, memsz, align = row
        if ptype == PT_LOAD:
            need(filesz <= memsz, "invalid ELF load segment")
            segments.append({"offset": offset, "address": address, "physicalAddress": physical, "flags": perms,
                             "fileSize": filesz, "memorySize": memsz, "alignment": align,
                             "sha256": sha(region(offset, filesz))})
    need(segments and any(item["flags"] & 1 for item in segments), "missing executable load segment")

    table = ELF_SECTION.unpack(region(shoff + shnames * shsize, shsize))
    need(table[1] == 3, "invalid ELF section names table")
    names = region(table[4], table[5])
    sections = {}
    for i in range(1, shnum):
        row = ELF_SECTION.unpack(region(shoff + i * shsize, shsize))
        name_offset, stype, attrs, address, offset, memsz, link, info, align, entsize = row
        end = names.find(b"\x00", name_offset)
        need(0 <= name_offset < end, "invalid ELF section name")
        name = names[name_offset:end].decode("ascii")
        need(name not in sections, "duplicate ELF section name")
        file_size = 0 if stype == NOBITS else memsz
        sections[name] = {"type": stype, "flags": attrs, "address": address, "offset": offset, "size": memsz,
                          "fileSize": file_size, "alignment": align, "link": link, "info": info, "entrySize": entsize,
                          "sha256": None if stype == NOBITS else sha(region(offset, file_size))}
    need(sections.get(".text", {}).get("flags", 0) & (ALLOC | EXECUTABLE) == (ALLOC | EXECUTABLE)
         and sections.get(".rodata", {}).get("flags", 0) & ALLOC, "missing executable or read-only ELF section")
    return {"fileSHA256": sha(data), "fileSize": len(data), "entry": entry, "type": kind, "machine": machine,
            "flags": flags, "loadSegments": segments, "sections": sections}


def compare(a, h):
    def subset(record, flag):
        return {name: section for name, section in record["sections"].items() if section["flags"] & flag}

    left, right = a["sections"], h["sections"]
    return {"wholeBinaryIdentical": (a["fileSHA256"], a["fileSize"]) == (h["fileSHA256"], h["fileSize"]),
            "loadSegmentsIdentical": a["loadSegments"] == h["loadSegments"],
            "allocatedSectionsIdentical": subset(a, ALLOC) == subset(h, ALLOC),
            "executableSectionsIdentical": subset(a, EXECUTABLE) == subset(h, EXECUTABLE),
            "entryAndELFFlagsIdentical": (a["entry"], a["type"], a["machine"], a["flags"]) ==
                                        (h["entry"], h["type"], h["machine"], h["flags"]),
            "differentSections": sorted(name for name in left.keys() | right.keys() if left.get(name) != right.get(name))}


def tool_receipt(command):
    path = shutil.which(command)
    need(path is not None, f"missing build tool {command}")
    return {"path": str(Path(path).resolve()), "sha256": sha(Path(path).read_bytes()),
            "version": text(call(path, "--version"))}


def compiler(go):
    fields = (*prior["GO_FIELDS"], *FORMAL_C_ENV, "GOGCCFLAGS")
    go_env = json.loads(call(go, "env", "-json", *fields))
    need(tuple(go_env[key] for key in prior["GO_FIELDS"]) == prior["NATIVE_GO"], "wrong reference Go version or flags")
    need({key: go_env[key] for key in FORMAL_C_ENV} == FORMAL_C_ENV, "wrong reference C compiler settings")
    linker = text(call(go_env["CC"], "-print-prog-name=ld"))
    go_tools = Path(text(call(go, "env", "GOTOOLDIR")))
    return {"goEnv": go_env, "goSHA256": sha(Path(go).read_bytes()),
            "goToolsSHA256": {name: sha((go_tools / name).read_bytes()) for name in ("compile", "link")},
            "cTools": {"cc": tool_receipt(go_env["CC"]), "cxx": tool_receipt(go_env["CXX"]), "ld": tool_receipt(linker)},
            "runnerImage": os.environ.get("ImageOS"), "runnerImageVersion": os.environ.get("ImageVersion")}


def verify_arm(evidence):
    overlay = (evidence / (CASE.stem + ".overlay.json")).read_bytes()
    need(sha(overlay) == prior["OVERLAY_DIGESTS"]["07"], "formal PostgreSQL overlay differs")
    info = (evidence / "buildinfo.txt").read_bytes()
    required = (b"-compiler=gc", b"-trimpath=true", b"GOOS=linux", b"GOARCH=amd64", b"GOAMD64=v1", b"CGO_ENABLED=1")
    need(info.splitlines()[0].endswith(b": go1.27.1") and all(b"\tbuild\t" + field + b"\n" in info for field in required),
         "linked binary differs from reference Go settings")
    symbols = (evidence / "symbols.txt").read_text()
    hot = (evidence / "hot.txt").read_text()
    need(all(CASE.symbol in sample and re.search(FIRST + r"-fm\b", sample)
             and re.search(FIRST + r"Required-fm\b", sample) for sample in (symbols, hot)),
         "original hot witnesses absent")
    generated_main = b"github.com/light-speak/luxo/pkg/lux/pg.test\t"
    return [line for line in (evidence / (CASE.stem + ".dependencies.tsv")).read_bytes().splitlines()
            if not line.startswith(generated_main)]


def run():
    OUT.mkdir(parents=True, exist_ok=True)
    state = route()
    write(OUT / "route.json", state)
    os.environ.update(GOWORK="off")
    need(not os.environ.get("GOMAXPROCS"), "runner overrides the Go startup CPU count")
    go = shutil.which("go")
    need(go is not None, "missing Go compiler")
    runtime, harness = prior["harness"]()
    proof = prior["binding"]()
    proof["scopes"]["07"] = CASE._asdict()
    proof["formalJobLogSHA256"] = FORMAL_LOG_SHA
    proof["formalArtifact"] = {"id": FORMAL_ARTIFACT, "sha256": FORMAL_ARTIFACT_SHA}
    proof["fixtureSHA256"] = {FIXTURE: FIXTURE_SHA}
    write(OUT / "binding.json", {**proof, "route": state, **compiler(go)})
    (OUT / "lscpu.json").write_bytes(call("lscpu", "--json"))
    prior["OUT"] = OUT
    scope = OUT / "07"
    scope.mkdir()
    records, dependencies = {}, {}
    with TemporaryDirectory(prefix="pr83-query-first-link-", dir=OUT.parent) as directory:
        work = Path(directory)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        arms = {role: work / role for role in prior["SOURCE"]}
        for role, source in arms.items():
            prior["archive_source"](role, source)
            need(sha((source / FIXTURE).read_bytes()) == FIXTURE_SHA, "original QueryFirst fixture differs")
        need((arms["A"] / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(), "Go workspaces differ")
        tools = prior["build_tools"](go, work, arms["H"], False)
        prior["plan"](tools, scope, CASE)
        wrapper = work / "go-wrapper/go"
        wrapper.parent.mkdir()
        shutil.copyfile(harness / "go-capture.py", wrapper)
        wrapper.chmod(0o700)
        inventory_case = CASE._replace(cpu=state["observedCPU"])
        for role, source in arms.items():
            binary = prior["compile_arm"](go, tools, wrapper, runtime, role, source, work, scope, inventory_case, True)
            evidence = scope / role
            dependencies[role] = verify_arm(evidence)
            records[role] = fingerprint(binary)
            legacy = json.loads((evidence / "elf.json").read_bytes())
            expected = {"fileSHA256": records[role]["fileSHA256"]}
            expected.update({name: records[role]["sections"]["." + name]["sha256"] for name in ("text", "rodata")})
            need(legacy == expected, "independent ELF digest readers disagree")
            write(evidence / "elf-layout.json", records[role])
    need(prior["boot"]() == state["boot"], "runner changed during linkage witness")
    write(OUT / "comparison.json", {"route": state, "privateWorkRemoved": True,
                                    "dependencyInventoryIdentical": dependencies["A"] == dependencies["H"],
                                    **compare(records["A"], records["H"])})


if __name__ == "__main__":
    run()
