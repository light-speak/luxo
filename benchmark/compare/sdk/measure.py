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
from run import PROFILE, read_builds, save, workspace_path
from run_pairs import collect


def files(path):
    if path.is_file():
        return [path]
    return [file for file in sorted(path.rglob("*")) if file.is_file()]


def command_for(workspace, platform, role, build, tools, url):
    luxo = role == "luxo"
    src = workspace / "benchmark/compare/sdk"
    build_meta = json.loads((build / "build.json").read_text())
    ca = tools / "server.crt"
    http = url + "/luvia" if luxo else url
    executable = build_meta.get("executable")
    directory = build / role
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
        if luxo:
            artifacts += [directory / "runtime/libLuxoClient.dylib"]
    return command, sorted(set(artifacts)), build_meta["runtime"]


def measure(workspace, platform, calls, warmup, rounds):
    echo = read_builds(workspace)["echo"]
    tools = Path(echo["path"])
    build = workspace / ".tmp/sdk-build" / platform
    image = echo["stock"]["id"]
    configuration = PROFILE["echo"]
    size, concurrency = configuration["bytes"], configuration["concurrency"]
    payload = bytes((index * 31 + 7) & 255 for index in range(size))
    clients = {}
    platform_name = {"node": "node-esm", "dart": {"darwin": "macos", "linux": "linux"}[sys.platform],
                     "kotlin": "kotlin-jvm", "swift": "swift-macos"}[platform]
    with containers(platform) as start:
        for role in ("luxo", "grpc"):
            framework = "luxo-h2-prototype" if role == "luxo" else "grpc"
            if platform == "swift" and role == "grpc":
                framework = "grpc-static-window"
            server = start(role, "--cpuset-cpus", "0", "--cpus", "1", "--memory", "512m",
                           "--memory-swap", "512m", "--pids-limit", "128", "--read-only",
                           "-p", "127.0.0.1::8080", "-e", "LUXO_BENCH_TLS=1", "-e", "GOMAXPROCS=1",
                           image, "-framework", framework)
            port = local_port(server, 8080)
            wait_port(port)
            argv, artifacts, runtime = command_for(workspace, platform, role, build, tools,
                                                   f"https://localhost:{port}")
            time_prefix = ["/usr/bin/time", "-l"] if sys.platform == "darwin" else []
            clients[role] = {"command": [*time_prefix, *map(str, argv), *map(str, (size, concurrency, calls, warmup))],
                             "artifacts": list(map(str, artifacts))}
        config = {"clients": clients, "measured_calls": concurrency * calls, "rounds": rounds, "timeout_seconds": 240,
                  "expected": {"platform": platform_name, "runtime": runtime, "workload": "echo-bytes",
                               "payload_bytes": size, "payload_sha256": sha256(payload).hexdigest(), "transport": "h2-tls",
                               "concurrency": concurrency, "warmup_calls": concurrency * warmup,
                               "connection_mode": "warm"}}
        output = workspace / ".tmp" / f"sdk-{platform}-{calls}x{rounds}"
        result = collect(config, output)
        print(output / "comparison.json")
        return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("platform", choices=("node", "dart", "kotlin", "swift"))
    parser.add_argument("--calls", type=int, default=PROFILE["sdk"]["measuredCallsPerWorker"])
    parser.add_argument("--warmup", type=int, default=PROFILE["sdk"]["warmupCallsPerWorker"])
    parser.add_argument("--rounds", type=int, default=PROFILE["sdk"]["rounds"])
    args = parser.parse_args()
    if min(args.calls, args.warmup) < 1 or args.rounds < 3:
        parser.error("positive call counts and at least three paired rounds required")
    measure(workspace_path(args.workspace), args.platform, args.calls, args.warmup, args.rounds)
