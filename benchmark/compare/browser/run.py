"""Build and measure the React/Vue browser journeys against five query servers."""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from docker_run import containers, docker, local_port, wait_port
from reports import browser
from run import PROFILE, read_builds, save, workspace_path
from sdk.prepare import pnpm_install_flags, stage_core_node


FRAMEWORKS = ("luxo-binary", "gin-gorm", "ent-gin", "gqlgen-pg", "connect-pg")
LIMITS = ("--cpus", "1", "--memory", "512m", "--memory-swap", "512m", "--pids-limit", "128")


def command(argv, cwd, env):
    subprocess.run(argv, cwd=cwd, env=env, check=True)


def generate_connect(workspace, directory, protoc, include, env):
    proto_root = workspace / "benchmark/gqlgen-pg/connectposts"
    options = ["-I", str(proto_root)]
    if include is not None:
        options += ["-I", str(include)]
    plugin = directory / "node_modules/.bin/protoc-gen-es"
    command([protoc, *options, "--plugin=protoc-gen-es=" + str(plugin), "--es_out=generated",
             "--es_opt=target=ts,import_extension=js", str(proto_root / "posts.proto")], directory, env)


def build(workspace, directory, offline, protoc, proto_include, pnpm_store=None):
    pnpm_store = pnpm_store.resolve() if pnpm_store is not None else None
    source = workspace / "benchmark/compare/browser"
    shutil.copytree(source, directory, ignore=shutil.ignore_patterns("node_modules", "dist", "__pycache__"))
    temporary = directory / "tmp"
    temporary.mkdir()
    env = dict(os.environ, TMPDIR=str(temporary))
    core = workspace / "luxo"
    stage_core_node(core, offline, pnpm_store=pnpm_store)
    command(["pnpm", "build"], core / "packages/client", env)
    flags = pnpm_install_flags(offline, pnpm_store)
    command(["pnpm", "install", "--frozen-lockfile", "--ignore-scripts", *flags], directory, env)
    runtime = directory / "node_modules/@luxojs/client"
    runtime.mkdir(parents=True)
    shutil.copytree(core / "packages/client/dist", runtime / "dist")
    shutil.copyfile(core / "packages/client/package.json", runtime / "package.json")
    plugin = core / "packages/vite-plugin"
    codegen = directory / "codegen-build"
    command([plugin / "node_modules/.bin/tsdown", "src/codegen.ts", "--no-config",
             "--no-dts", "--format", "esm", "--deps.never-bundle", "@luxojs/client", "--out-dir", codegen], plugin, env)
    shutil.copyfile(codegen / "codegen.mjs", directory / "codegen.mjs")
    command(["node", "generate.mjs", "posts.schema.json", "generated"], directory, env)
    generate_connect(workspace, directory, protoc, proto_include, env)
    command([directory / "node_modules/.bin/tsc", "--target", "ES2022", "--module", "ESNext",
             "--moduleResolution", "Bundler", "--strict", "--noEmit", "react.ts", "vue.ts"], directory, env)
    command([directory / "node_modules/.bin/esbuild", "react.ts", "vue.ts", "--bundle", "--minify",
             '--define:process.env.NODE_ENV="production"',
             "--alias:vue=./node_modules/vue/dist/vue.runtime.esm-browser.prod.js", "--format=esm",
             "--entry-names=[name].production", "--outdir=dist"], directory, env)


def wait_database(container):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        probe = subprocess.run(["docker", "exec", container, "pg_isready", "-h", "127.0.0.1",
                                "-U", "bench", "-d", "fixture", "-q"], timeout=5)
        if probe.returncode == 0:
            return
        time.sleep(.25)
    raise TimeoutError("browser fixture PostgreSQL did not become ready")


def measure(workspace, directory, edge, rounds, check_version):
    query = read_builds(workspace)["postgres"]
    if not query.get("connect") or query.get("dataset") != "large":
        raise ValueError("browser journeys require the verified original PostgreSQL fixture built with --connect")
    artifact = Path(query["path"])
    seed = (artifact / "seed.sql").read_text()
    with containers("browser") as start:
        publish = [item for port in range(8080, 8080 + len(FRAMEWORKS)) for item in ("-p", f"127.0.0.1::{port}")]
        db = start("db", *LIMITS, "--cpuset-cpus", "2", *publish, "-e", "POSTGRES_USER=bench",
                   "-e", "POSTGRES_PASSWORD=bench", "-e", "POSTGRES_DB=fixture", query["database"])
        wait_database(db)
        docker("exec", "-i", db, "psql", "-h", "127.0.0.1", "-U", "bench", "-d", "fixture",
               "-v", "ON_ERROR_STOP=1", input=seed)
        ports = {}
        for index, kind in enumerate(FRAMEWORKS, 8080):
            start(kind, *LIMITS, "--cpuset-cpus", "0", "--read-only", "--network",
                  "container:" + db, "-e", "GOMAXPROCS=1", "--entrypoint", "/" + kind,
                  query["image"]["id"], "-dsn", "postgres://bench:bench@127.0.0.1:5432/fixture?sslmode=disable",
                  "-pool", str(PROFILE["postgresql"]["connectionPool"]), "-listen", f"0.0.0.0:{index}")
            ports[kind] = local_port(db, index)
            wait_port(ports[kind])
        save(directory / "ports.json", ports)
        env = dict(os.environ, LUXO_BENCH_EDGE=str(edge), TMPDIR=str(directory / "tmp"))
        if check_version:
            env["LUXO_BENCH_EDGE_VERSION"] = PROFILE["browser"]["edge"]
        process = subprocess.Popen(["node", "measure.mjs", str(rounds)], cwd=directory, env=env)
        try:
            status = process.wait(timeout=max(120, rounds * 25))
        except BaseException:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
            raise
        if status:
            raise RuntimeError(f"browser workload exited {status}")
    path = directory / f"measurements-{rounds}.json"
    save(directory / "report.json", browser(path, FRAMEWORKS, rounds, detailed=True))
    print(path)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("--edge", type=Path, required=True, help="installed Microsoft Edge executable")
    parser.add_argument("--rounds", type=int, default=PROFILE["browser"]["rounds"])
    parser.add_argument("--protoc", type=Path, default=shutil.which("protoc"), help="Protobuf compiler for the Connect-Web client")
    parser.add_argument("--proto-include", type=Path, help="optional Protobuf standard include directory")
    parser.add_argument("--pnpm-store", type=Path, help="use an existing pnpm store for the benchmark fixture")
    parser.add_argument("--offline", action="store_true")
    parser.add_argument("--different-edge-version", action="store_true",
                        help="run a new measurement instead of matching the archived Edge version")
    args = parser.parse_args()
    variants = 2 * len(FRAMEWORKS)
    if args.rounds != 1 and (args.rounds < variants or args.rounds % variants):
        parser.error(f"one smoke round or a multiple of {variants} measurement rounds is required")
    if args.protoc is None:
        parser.error("protoc or --protoc is required")
    workspace = workspace_path(args.workspace)
    directory = workspace / ".tmp" / f"browser-{args.rounds}"
    edge = args.edge.resolve(strict=True)
    expected = subprocess.check_output(["node", "--version"], text=True).strip()
    if expected != PROFILE["node"]:
        parser.error(f"expected Node {PROFILE['node']}, got {expected}")
    include = args.proto_include.resolve(strict=True) if args.proto_include else None
    build(workspace, directory, args.offline, args.protoc.resolve(strict=True), include, args.pnpm_store)
    measure(workspace, directory, edge, args.rounds, not args.different_edge_version)
