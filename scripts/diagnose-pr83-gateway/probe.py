#!/usr/bin/env python3
"""Compare ordinary linked Gateway/stream paths for the two exact #83 sources."""
import argparse
from hashlib import sha256
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
APP = HERE / "application.go.txt"
APP_SHA = "ba980b99c94766e9336dc42af7ea7e55284a7658d841a239db102bb1b6e5c603"
PRODUCT = {
    "A": ("92d5aa60af9924978a7a917dc8be02c5b7df8679", "658ba5b1e778c8a091cef4042ed86c33e27c0041"),
    "H": ("d98fbc8653c10121eb51206b36334bf1c70ce801", "9078e21065a71cd0c2582c07b525e60725e1af64"),
}
MODULE = "github.com/light-speak/luxo/pkg/lux/"
CHANGES = {"pkg/lux/api/request_log_async.go", "pkg/lux/api/request_log_async_test.go"}
CPU = {"INTEL(R) XEON(R) PLATINUM 8573C", "Intel(R) Xeon(R) 6975P-C"}
HOT = r"luvia\.(newGateway|AuthMiddleware)|api\.\(\*Router\)\.(bindHandler|PrepareInternalStream|prepareStreamHandler|identityFromCtx)|api\.\(\*asyncRequestLogs\)\.(run|finishWorker)"
MODES = ("authenticated", "cleared")
MARKS = {
    "middleware_verified": ("luvia/middleware.go", "ctx := context.WithValue(r.Context(), identityKey, &data)"),
    "middleware_cleared": ("luvia/middleware.go", "ctx := context.WithValue(r.Context(), identityKey, (*Claims)(nil))"),
    "extractor_called": ("luvia/luvia.go", "if identity := Identity(ctx); identity != nil {"),
    "unary": ("api/router.go", "req.Buf.Identity = rt.IdentityExtractor(ctx)"),
    "stream": ("api/stream.go", "prepared, identity, err := rt.prepareStreamHandler(ctx, req)"),
    "stream_prepare": ("api/stream_prepare.go", "identity = rt.identityFromCtx(ctx)"),
    "async_write": ("api/request_log_async.go", "n, err := l.writer.Write("),
}


def require(ok, problem):
    if not ok:
        raise ValueError(problem)


def call(*argv, directory=HERE, env=None):
    return subprocess.check_output(argv, cwd=directory, env=env)


def git(repo, *args):
    return call("git", "--no-replace-objects", "-C", repo, *args).decode().strip()


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf8")


def marks(read):
    result = {}
    for key, (path, marker) in MARKS.items():
        found = [(i, line.index(marker) + 1) for i, line in enumerate(read("pkg/lux/" + path).splitlines(), 1)
                 if marker in line]
        require(len(found) == 1, "ambiguous source anchor " + key)
        result[key] = (MODULE + path, found[0])
    return result


def bind(repo):
    require(sha256(APP.read_bytes()).hexdigest() == APP_SHA, "probe source changed")
    for commit, tree in PRODUCT.values():
        require(git(repo, "rev-parse", commit + "^{commit}") == commit and
                git(repo, "rev-parse", commit + "^{tree}") == tree, "wrong exact product tree")
    a, h = (PRODUCT[key][0] for key in ("A", "H"))
    require(set(git(repo, "diff", "--name-only", a, h).splitlines()) == CHANGES and
            git(repo, "show", "-s", "--format=%P", h).split() ==
            ["c4adf3cfdd12b789c5c28a47929dc2a8920a30b6", a], "wrong PR ancestry or scope")
    artifacts = {arm: marks(lambda path: git(repo, "show", revision + ":" + path))
                 for arm, (revision, _) in PRODUCT.items()}
    return {"revisions": PRODUCT, "appSHA256": APP_SHA, "anchors": artifacts, "untimed": True}


def cover_counts(raw, anchors):
    lines = raw.splitlines()
    require(lines.pop(0) == "mode: count", "wrong Go coverage mode")
    parser = re.compile(r"([^:]+):(\d+)\.(\d+),(\d+)\.(\d+) \d+ (\d+)")
    blocks = {}
    for line in lines:
        row = parser.fullmatch(line)
        require(row is not None, "unrecognized Go coverage row")
        file, sl, sc, el, ec, count = row.groups()
        blocks.setdefault(file, []).append(((int(sl), int(sc)), (int(el), int(ec)), int(count)))
    hits = {}
    for key, (file, point) in anchors.items():
        counts = [count for start, end, count in blocks.get(file, ()) if start <= point < end]
        require(len(counts) == 1, "missing or overlapping coverage anchor " + key)
        hits[key] = counts[0]
    return hits


def verify(mode, result, hits):
    require(result == {"mode": mode, "status": 200, "unary": 1, "prepared": 1, "logs": 1},
            "ordinary gateway outcome differs")
    require(hits == {"middleware_verified": 1, "middleware_cleared": int(mode == "cleared"),
                     "extractor_called": 2, "unary": 1, "stream": 1, "stream_prepare": 1, "async_write": 1},
            "unexpected physical Gateway/stream/logging route")


def ordinary_elf(directory, work, binary, env):
    require((directory / "deps.txt").read_text().splitlines().count(MODULE + "luvia") == 1 and
            "testing" not in (directory / "deps.txt").read_text().splitlines(), "test package leaked into the app")
    for name, args in (("buildinfo", ["go", "version", "-m"]),
                       ("symbols", ["go", "tool", "nm", "-size"]),
                       ("hot", ["go", "tool", "objdump", "-s", HOT])):
        result = call(*args, binary, env=env)
        if name == "symbols":
            result = b"\n".join(line for line in result.splitlines() if re.search(HOT, line.decode())) + b"\n"
        require(result.strip(), "missing ordinary " + name)
        (directory / (name + ".txt")).write_bytes(result)
    require("go1.27.1" in (directory / "buildinfo.txt").read_text().splitlines()[0], "wrong ordinary binary Go")
    copied = work / "sections.elf"
    sections = [work / name for name in ("text", "rodata")]
    call("objcopy", *(f"--dump-section=.{section.name}={section}" for section in sections), binary, copied, env=env)
    return {section.name: sha256(section.read_bytes()).hexdigest() for section in sections}


def run_arm(repo, arm, anchors, work, output, env):
    source = work / arm
    source.mkdir()
    with tarfile.open(fileobj=io.BytesIO(call("git", "--no-replace-objects", "-C", repo, "archive", PRODUCT[arm][0]))) as tar:
        require(not any(Path(name).name == ".gitattributes" for name in tar.getnames()), "archive rules obscure input")
        tar.extractall(source, filter="data")
    require(marks(lambda path: (source / path).read_text()) == anchors, "staged source anchors changed")
    fixture = source / "gateway_witness.go"
    fixture.write_bytes(APP.read_bytes())
    ordinary, covered = (work / (arm + "-" + name) for name in ("ordinary", "covered"))
    build = ["go", "build", "-trimpath", "-buildvcs=false"]
    destination = output / arm
    destination.mkdir()
    (destination / "deps.txt").write_bytes(call("go", "list", "-deps", fixture, directory=source, env=env))
    call(*build, "-o", ordinary, fixture, directory=source, env=env)
    elf = ordinary_elf(destination, work, ordinary, env)
    main_package = call("go", "list", fixture, directory=source, env=env).decode().strip()
    require(main_package == "command-line-arguments", "wrong executable coverage package")
    covered_pkgs = ",".join((main_package, MODULE + "api", MODULE + "luvia"))
    call(*build, "-cover", "-covermode=count", "-coverpkg=" + covered_pkgs, "-o", covered, fixture, directory=source, env=env)
    for mode in MODES:
        pro = work / (arm + "-" + mode)
        pro.mkdir()
        raw = call(ordinary, mode, directory=source, env=env)
        other = call(covered, mode, directory=source, env={**env, "GOCOVERDIR": str(pro)})
        require(raw == other, "instrumentation changed the response")
        require(all(len(files) == 1 and files[0].stat().st_size > 0 for files in
                    (list(pro.glob("covmeta.*")), list(pro.glob("covcounters.*")))), "incomplete native coverage data")
        report = destination / (mode + ".cover.txt")
        call("go", "tool", "covdata", "textfmt", "-i=" + str(pro), "-o=" + str(report), directory=source, env=env)
        hits = cover_counts(report.read_text(), anchors)
        verify(mode, json.loads(raw), hits)
        save(destination / (mode + ".json"), {"response": json.loads(raw), "rawCoverageCounts": hits})
    return elf


def run(repo, output, binding):
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    require(call("uname", "-sm").strip() == b"Linux x86_64" and len(models) == 1 and models <= CPU,
            "expected original 6975P-C or 8573C native CPU")
    output = output.resolve()
    require(".tmp" in output.parent.parts and output.parent.is_dir(), "use a new output in project .tmp")
    output.mkdir()
    boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    result = {"binding": binding, "cpu": models.pop(), "boot": boot}
    save(output / "binding.json", result)
    with TemporaryDirectory(prefix="private-", dir=output) as temporary:
        work = Path(temporary)
        env = {**os.environ, "GOWORK": "off", "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOAMD64": "v1",
               "CGO_ENABLED": "1", "GOOS": "linux", "GOARCH": "amd64", "GOPROXY": "off", "GOSUMDB": "off",
               "TMPDIR": str(work), "GOTMPDIR": str(work), "GOCACHE": str(work / "cache")}
        env.pop("GOEXPERIMENT", None)
        env.pop("GOCOVERDIR", None)
        require(call("go", "env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", env=env) ==
                b"go1.27.1\nlinux\namd64\n", "wrong native compiler")
        result["ordinaryELF"] = {arm: run_arm(repo, arm, binding["anchors"][arm], work, output, env) for arm in PRODUCT}
    require(Path("/proc/sys/kernel/random/boot_id").read_text().strip() == boot, "runner changed")
    save(output / "result.json", {**result, "privateRemoved": True})


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("repository", type=Path, help="read-only checkout containing both exact objects")
    cli.add_argument("--run", type=Path, metavar="NEW_PROJECT_TMP_OUTPUT")
    args = cli.parse_args()
    binding = bind(args.repository.resolve())
    if args.run:
        run(args.repository.resolve(), args.run, binding)
    else:
        print(json.dumps(binding, indent=2, sort_keys=True))
