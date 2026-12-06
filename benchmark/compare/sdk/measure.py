"""Run compiled SDK clients over the same verified TLS echo workload."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from docker_run import containers, local_port, wait_port
from run import PROFILE, read_builds, workspace_path
from results import PAIRED_CLIENTS, SWIFT_CLIENTS, measurement_orders
from run_pairs import collect


def files(path):
    if path.is_file():
        return [path]
    return [file for file in sorted(path.rglob("*")) if file.is_file()]


def command_for(workspace, platform, role, build, tools, url):
    luxo = role != "grpc"
    src = workspace / "benchmark/compare/sdk"
    build_meta = json.loads((build / "build.json").read_text())
    ca = tools / "server.crt"
    http = url + "/luvia" if luxo else url
    executable = build_meta.get("executable")
    directory = build / ("luxo" if role == "urlsession" else role)
    artifacts = [tools / "server", ca, build / "echo.schema.json", build / "build.json"]
    if platform == "node":
        harness = src / "ts" / ("echo.mjs" if luxo else "grpc/echo.mjs")
        node = [executable, "--dns-result-order=ipv4first", harness, directory, "esm", http]
        if luxo:
            command = ["env", "LUXO_BENCH_HTTP_BACKEND=node-h2", f"NODE_EXTRA_CA_CERTS={ca}", *node]
            artifacts += files(directory / "esm/out")
            artifacts += files(directory / "esm/node_modules/@luxojs/client/dist")
        else:
            command = [*node, ca]
            artifacts += files(directory) + files(src / "ts/grpc/node_modules")
        artifacts += [harness, src / "ts/measurement-phase.mjs", src / "ts/payload.mjs"]
    elif platform == "dart":
        command = [build / f"echo-{role}", http, ca]
        artifacts += [command[0]]
    elif platform == "kotlin":
        if luxo:
            paths = [directory / "classes", *map(Path, (directory / "classpath.txt").read_text().strip().split(os.pathsep))]
        else:
            paths = sorted((workspace / ".tmp/grpc-kotlin-build/install/luxo-grpc-kotlin-benchmark/lib").glob("*.jar"))
        if not paths:
            raise ValueError("Kotlin classpath is empty")
        command = [executable, "-XX:ActiveProcessorCount=4", "-Xms256m", "-Xmx256m",
                   f"-Djava.io.tmpdir={build / 'tmp'}", "--enable-native-access=ALL-UNNAMED",
                   "-cp", os.pathsep.join(map(str, paths)), "EchoKt", http, ca]
        artifacts += [file for entry in paths for file in files(entry)]
    else:
        executable = directory / "echo" if luxo else Path((directory / "executable.txt").read_text().strip())
        command = [executable, http, ca]
        artifacts += [executable]
        if role == "luxonio":
            artifacts += [directory / "Package.swift", directory / "Package.resolved"]
        elif luxo:
            artifacts += [directory / "runtime/libLuxoClient.dylib"]
    return command, sorted(set(artifacts)), build_meta["runtime"]


def measure(workspace, platform, calls, warmup, rounds, *, startup=False):
    if startup and (calls != 1 or warmup != 1 or rounds % 2):
        raise ValueError("startup requires single-call phases and an even number of rounds")
    swift_transports = platform == "swift-transports"
    roles = SWIFT_CLIENTS if swift_transports else PAIRED_CLIENTS
    platform_name = {"node": "node-esm", "dart": {"darwin": "macos", "linux": "linux"}[sys.platform],
                     "kotlin": "kotlin-jvm", "swift": "swift-macos", "swift-transports": "swift-macos"}[platform]
    measurement_orders(roles, rounds, platform_name)
    echo = read_builds(workspace)["echo"]
    tools = Path(echo["path"])
    build = workspace / ".tmp/sdk-build" / platform
    image = echo["stock"]["id"]
    configuration = PROFILE["echo"]
    size, concurrency = configuration["bytes"], configuration["concurrency"]
    if startup:
        concurrency = 1
    payload = bytes((index * 31 + 7) & 255 for index in range(size))
    clients, urls = {}, {}
    with containers(platform) as start:
        for role in PAIRED_CLIENTS:
            framework = "luxo-h2-prototype" if role == "luxo" else "grpc"
            if platform_name == "swift-macos" and role == "grpc":
                framework = "grpc-static-window"
            server = start(role, "--cpuset-cpus", "0", "--cpus", "1", "--memory", "512m",
                           "--memory-swap", "512m", "--pids-limit", "128", "--read-only",
                           "-p", "127.0.0.1::8080", "-e", "LUXO_BENCH_TLS=1", "-e", "GOMAXPROCS=1",
                           image, "-framework", framework)
            port = local_port(server, 8080)
            wait_port(port)
            urls[role] = f"https://localhost:{port}"
        for role in roles:
            argv, artifacts, runtime = command_for(workspace, platform, role, build, tools,
                                                   urls["grpc" if role == "grpc" else "luxo"])
            time_prefix = ["/usr/bin/time", "-l"] if sys.platform == "darwin" and not startup else []
            clients[role] = {"command": [*time_prefix, *map(str, argv), *map(str, (size, concurrency, calls, warmup))],
                             "artifacts": list(map(str, artifacts))}
        config = {"clients": clients, "measured_calls": concurrency * calls, "rounds": rounds, "timeout_seconds": 240,
                  "expected": {"platform": platform_name, "runtime": runtime, "workload": "echo-bytes",
                               "payload_bytes": size, "payload_sha256": sha256(payload).hexdigest(), "transport": "h2-tls",
                               "concurrency": concurrency, "warmup_calls": concurrency * warmup,
                               "connection_mode": "warm"}}
        if startup:
            config["measure_startup"] = True
        name = f"sdk-{platform}-startup-{rounds}" if startup else f"sdk-{platform}-{calls}x{rounds}"
        output = workspace / ".tmp" / name
        result = collect(config, output)
        print(output / "comparison.json")
        return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("platform", choices=("node", "dart", "kotlin", "swift", "swift-transports"))
    parser.add_argument("--calls", type=int)
    parser.add_argument("--warmup", type=int)
    parser.add_argument("--rounds", type=int)
    parser.add_argument("--startup", action="store_true", help="fresh-process time to the first verified echo")
    args = parser.parse_args()
    calls = args.calls if args.calls is not None else (1 if args.startup else PROFILE["sdk"]["measuredCallsPerWorker"])
    warmup = args.warmup if args.warmup is not None else (1 if args.startup else PROFILE["sdk"]["warmupCallsPerWorker"])
    if min(calls, warmup) < 1:
        parser.error("positive call counts required")
    rounds = args.rounds
    if rounds is None:
        key = "swiftTransportRounds" if args.platform == "swift-transports" else "rounds"
        rounds = PROFILE["sdk"]["startupRounds"] if args.startup else PROFILE["sdk"][key]
    measure(workspace_path(args.workspace), args.platform, calls, warmup, rounds, startup=args.startup)
