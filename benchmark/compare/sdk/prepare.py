"""Build measured SDK executables from the prepared source workspace."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from run import PROFILE, save, workspace_path


def run(args, cwd, env=None, **kwargs):
    subprocess.run(args, cwd=cwd, env=env, check=True, **kwargs)


def tool_version(args):
    return subprocess.check_output(args, stderr=subprocess.STDOUT, text=True).strip()


def pnpm_install_flags(offline, pnpm_store):
    flags = ["--offline"] if offline else []
    if pnpm_store is not None:
        flags += ["--store-dir", str(pnpm_store)]
    return flags


def stage_core_node(core, offline, *, pnpm_store=None):
    flags = pnpm_install_flags(offline, pnpm_store)
    for package in ("client", "vite-plugin"):
        directory = core / "packages" / package
        if not (directory / "node_modules").exists():
            run(["pnpm", "install", "--frozen-lockfile", *flags], directory)


def node(workspace, source, out, schema, args, env):
    executable = shutil.which("node")
    version = tool_version([executable, "--version"])
    if version != PROFILE["node"]:
        raise ValueError(f'expected Node {PROFILE["node"]}, got {version}')
    stage_core_node(workspace / "luxo", args.offline)
    run([executable, source / "ts/generate.mjs", schema, out / "luxo"], workspace, env)
    compare = source / "ts/grpc"
    flags = ["--offline"] if args.offline else []
    if not (compare / "node_modules").exists():
        run(["npm", "ci", "--ignore-scripts", "--omit=dev", *flags], compare, env)
    generated = out / "grpc"
    shutil.copytree(compare / "generated", generated)
    (generated / "node_modules").symlink_to(compare / "node_modules", target_is_directory=True)
    return {"executable": executable, "runtime": version}


def dart(workspace, source, out, schema, args, env):
    executable = str(Path(shutil.which(args.dart)).resolve(strict=True))
    version = tool_version([executable, "--version"]).removeprefix("Dart SDK version: ")
    if version.split()[0] != PROFILE["dart"]:
        raise ValueError(f'expected Dart {PROFILE["dart"]}, got {version}')
    luxo = out / "luxo"
    shutil.copytree(source / "dart/luxo", luxo)
    shutil.copytree(workspace / "luxo/packages/dart", luxo / "runtime",
                    ignore=shutil.ignore_patterns(".dart_tool", "build"))
    for name in ("generate.dart", "echo.dart", "measurement_phase.dart"):
        shutil.copy2(source / "dart" / name, luxo / name)
    grpc = out / "grpc"
    shutil.copytree(source / "dart/grpc", grpc)
    shutil.copy2(source / "dart/measurement_phase.dart", grpc / "lib/measurement_phase.dart")
    flags = ["--offline"] if args.offline else []
    for name, directory, entry in (("luxo", luxo, "echo.dart"), ("grpc", grpc, "bin/echo.dart")):
        run([executable, "--suppress-analytics", "pub", "get", "--enforce-lockfile", *flags], directory, env)
        if name == "luxo":
            run([executable, "--suppress-analytics", "run", "generate.dart", schema, "generated"], directory, env)
        run([executable, "--suppress-analytics", "compile", "exe", entry, "-o", out / f"echo-{name}"], directory, env)
    return {"executable": executable, "runtime": version}


def kotlin(workspace, source, out, schema, args, env):
    executable = shutil.which("java")
    version = tool_version([executable, "-version"]).split('"')[1]
    if version != PROFILE["jdk"]:
        raise ValueError(f'expected JDK {PROFILE["jdk"]}, got {version}')
    options = dict(env, LUXO_BENCH_OFFLINE="1" if args.offline else "0")
    run([sys.executable, source / "kotlin/build.py", schema, out / "luxo"], workspace, options)
    wrapper = workspace / "luxo/packages/kotlin/gradlew"
    command = [wrapper, "-p", source / "kotlin/grpc", "--no-daemon", "--max-workers=2", "--warning-mode", "fail",
               "--project-cache-dir", out / "grpc-cache", "-Pkotlin.compiler.execution.strategy=in-process",
               "installDist"]
    if args.offline:
        command.append("--offline")
    run(command, workspace, options)
    return {"executable": executable, "runtime": version}


def swift(workspace, source, out, schema, args, env):
    revision = PROFILE["swiftCore"]
    checkout = workspace / "luxo-swift"
    if not checkout.exists():
        checkout.mkdir()
        run(["git", "init", "-q"], checkout, env)
        run(["git", "fetch", "--quiet", "--depth=1", "--no-tags", "--", args.swift_checkout, revision], checkout, env)
        run(["git", "checkout", "--quiet", "--detach", revision], checkout, env)
    if tool_version(["git", "-C", checkout, "rev-parse", "HEAD"]) != revision or tool_version(
        ["git", "-C", checkout, "status", "--porcelain"]
    ):
        raise ValueError("Swift SDK checkout differs from the pinned source")
    compiler = tool_version(["swift", "--version"]).splitlines()[0]
    comparison = tool_version([args.grpc_swift, "--version"]).splitlines()[0]
    command = [sys.executable, source / "swift/build.py", schema, out / "luxo"]
    if args.platform == "swift-transports":
        version = f' Swift version {PROFILE["swift"]} '
        if version not in compiler or version not in comparison:
            raise ValueError(f'both Swift builds require Swift {PROFILE["swift"]}')
        command += ["--nio-output", out / "luxonio"]
    run(command, workspace, env)
    run([sys.executable, source / "swift/grpc/build.py", out / "grpc", "--swift", args.grpc_swift],
        workspace, env)
    os_version = tool_version(["sw_vers", "-productVersion"])
    return {"runtime": f"macOS {os_version}; Luxo: {compiler}; gRPC: {comparison}"}


BUILD = {"node": node, "dart": dart, "kotlin": kotlin, "swift": swift, "swift-transports": swift}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("platform", choices=tuple(BUILD))
    parser.add_argument("--offline", action="store_true", help="use preloaded Node, Dart and Kotlin dependencies")
    parser.add_argument("--dart", default="dart")
    parser.add_argument("--swift-checkout", default="https://github.com/light-speak/luxo-swift.git")
    parser.add_argument("--grpc-swift", default="swift", help="Swift executable for the comparison client")
    args = parser.parse_args()

    workspace = workspace_path(args.workspace)
    compare = workspace / "benchmark/compare"
    out = workspace / ".tmp/sdk-build" / args.platform
    out.mkdir(parents=True)
    temporary = out / "tmp"
    temporary.mkdir()
    env = dict(os.environ, TMPDIR=str(temporary), GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off",
               PYTHONDONTWRITEBYTECODE="1", CLANG_MODULE_CACHE_PATH=str(temporary / "swift-modules"),
               SWIFT_MODULECACHE_PATH=str(temporary / "swift-modules"))
    schema = out / "echo.schema.json"
    with schema.open("x") as handle:
        run(["go", "run", "./cmd/sdk-schema"], compare, env, stdout=handle)
    receipt = BUILD[args.platform](workspace, compare / "sdk", out, schema, args, env)
    save(out / "build.json", receipt)
    print(out)
