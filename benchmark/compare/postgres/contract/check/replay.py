#!/usr/bin/env python3
"""Smoke-test standalone query servers and replay client. Never publish these timings."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

from run import ROOT, command, wait_ready


def build(artifact, verified, env):
    binaries = artifact / "bin"
    binaries.mkdir()
    for name in ("gin-gorm", "ent-gin", "luxo-binary", "query-client"):
        module = name if name in ("gin-gorm", "ent-gin") else "compare"
        targets = ["./cmd/query-client"] if name == "query-client" else ["."]
        if name == "luxo-binary":
            targets = [str(p) for p in sorted((verified / "generated").glob("*.go")) if not p.name.endswith("_test.go")]
        result = command(["go", "build", "-o", str(binaries / name), *targets], cwd=ROOT / "benchmark" / module, env=env)
        (artifact / f"{name}-build.log").write_text(result.stdout + result.stderr)
    return binaries


def address(process, log):
    for _ in range(150):
        if process.poll() is not None:
            raise RuntimeError(f"server exited: {log.read_text()}")
        for line in log.read_text().splitlines():
            if line.startswith("LISTEN "):
                return "http://" + line.removeprefix("LISTEN ")
        time.sleep(0.1)
    raise RuntimeError("server did not announce listener")


def exercise(artifact, verified, binaries, dsn):
    for name in ("gin-gorm", "ent-gin", "luxo-binary"):
        log = artifact / f"{name}-server.log"
        with log.open("wb") as output:
            process = subprocess.Popen([str(binaries / name), "-dsn", dsn, "-pool", "2"], stdout=output, stderr=output)
            try:
                origin = address(process, log)
                for protocol in ("h1", "h2"):
                    case_names = ("projected list", "wide list") if json.loads((verified / "metadata.json").read_text()).get("dataset") == "large" else ("get projection", "stable page", "empty")
                    for index, case in enumerate(case_names):
                        args = [str(binaries / "query-client"), "-cases", str(verified / f"{name}-{protocol}-cases.json"),
                                "-case", case, "-address", origin, "-protocol", protocol,
                                "-concurrency", "2", "-warmup", "50ms", "-duration", "100ms"]
                        result = subprocess.run(args, capture_output=True, timeout=20)
                        (artifact / f"{name}-{protocol}-{index}.json").write_bytes(result.stdout)
                        if result.returncode:
                            raise RuntimeError(f"{name}/{protocol}/{case} failed: {result.stdout!r} {result.stderr!r}")
                        report = json.loads(result.stdout)
                        if not report["Valid"] or report["Measurement"]["Failures"]:
                            raise RuntimeError("invalid smoke report")
                print(f"{name}: standalone replay cases passed", flush=True)
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=5)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("verified", type=Path)
    verified = parser.parse_args().verified.resolve()
    if not verified.is_relative_to(ROOT / ".tmp"):
        raise RuntimeError("verified fixture must be inside project .tmp")
    metadata = json.loads((verified / "metadata.json").read_text())
    if metadata.get("failed") != []:
        raise RuntimeError("require successful semantic verification")
    for name, expected in metadata["sources"].items():
        if hashlib.sha256((ROOT / name).read_bytes()).hexdigest() != expected:
            raise RuntimeError(f"source changed since semantic verification: {name}")
    for name, expected in json.loads((verified / "generated-sha256.json").read_text()).items():
        if hashlib.sha256((verified / "generated" / name).read_bytes()).hexdigest() != expected:
            raise RuntimeError(f"generated source changed: {name}")
    artifact = Path(tempfile.mkdtemp(prefix="query-replay-smoke.", dir=ROOT / ".tmp"))
    print(f"artifacts: {artifact}", flush=True)
    env = dict(os.environ, GOWORK="off", GOPROXY="off")
    binaries = build(artifact, verified, env)
    container = command(["docker", "run", "--rm", "-d", "--cpus=1", "--memory=512m", "-p", "127.0.0.1::5432",
                         "-e", "POSTGRES_USER=bench", "-e", "POSTGRES_PASSWORD=bench", "-e", "POSTGRES_DB=fixture", metadata["image"]]).stdout.strip()
    evidence = {"purpose": "functional replay smoke only; not performance evidence", "verified": str(verified),
                "image": metadata["image"], "binaries": {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in binaries.iterdir()}, "passed": False}
    try:
        wait_ready(container)
        command(["docker", "exec", "-i", container, "psql", "-h", "127.0.0.1", "-U", "bench", "-d", "fixture", "-v", "ON_ERROR_STOP=1"], input=(verified / "seed.sql").read_text())
        port = command(["docker", "port", container, "5432/tcp"]).stdout.strip().rsplit(":", 1)[1]
        exercise(artifact, verified, binaries, f"postgres://bench:bench@127.0.0.1:{port}/fixture?sslmode=disable")
        evidence["passed"] = True
    finally:
        (artifact / "metadata.json").write_text(json.dumps(evidence, indent=2) + "\n")
        command(["docker", "rm", "-fv", container])


if __name__ == "__main__":
    main()
