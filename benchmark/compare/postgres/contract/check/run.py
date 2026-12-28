#!/usr/bin/env python3
"""Verify query fixtures over H1/H2 against an owned PostgreSQL container."""
import argparse
import json
import hashlib
import os
import shutil
from pathlib import Path
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[3]
FRAMEWORKS = ("gin-gorm", "ent-gin", "luxo-binary", "gqlgen-pg")
CONNECT_CODECS = ("connect-pg", "connect-json-pg")


def command(args, **kwargs):
    return subprocess.run(args, check=True, text=True, capture_output=True, **kwargs)


def run():
    parser = argparse.ArgumentParser()
    parser.add_argument("--dataset", choices=("small", "large", "mixed"), default="small")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--db-image", help="local PostgreSQL image or digest")
    mode.add_argument("--prepare-only", type=Path, help="generate the Luxo fixture into a new directory")
    parser.add_argument("--framework", action="append", choices=(*FRAMEWORKS, *CONNECT_CODECS))
    args = parser.parse_args()
    if args.prepare_only is not None:
        artifact = args.prepare_only.resolve()
        artifact.mkdir(parents=True)
        try:
            prepare_luxo(artifact)
        except subprocess.CalledProcessError as error:
            raise SystemExit(error.stderr or error.stdout or str(error))
        return
    dataset = args.dataset
    frameworks = args.framework or FRAMEWORKS
    artifact = Path(tempfile.mkdtemp(prefix="orm-contract.", dir=ROOT / ".tmp"))
    generated = prepare_luxo(artifact)
    image = command(["docker", "image", "inspect", args.db_image,
                     "--format", "{{.Id}}"] ).stdout.strip()
    metadata = {"dataset": dataset, "frameworks": list(frameworks), "image": image, "go": command(["go", "version"]).stdout.strip(), "sources": source_hashes()}
    container = command(["docker", "run", "--rm", "-d", "--cpus=1", "--memory=512m",
                         "-p", "127.0.0.1::5432", "-e", "POSTGRES_USER=bench",
                         "-e", "POSTGRES_PASSWORD=bench", "-e", "POSTGRES_DB=fixture",
                         image]).stdout.strip()
    metadata["container"] = container
    print(f"artifacts: {artifact}", flush=True)
    try:
        wait_ready(container)
        address = command(["docker", "port", container, "5432/tcp"]).stdout.strip()
        port = int(address.rsplit(":", 1)[1])
        seed = Path(__file__).with_name("seed.sql").read_text()
        if dataset in ("large", "mixed"):
            seed += "\n" + Path(__file__).with_name("large.sql").read_text()
        if dataset == "mixed":
            seed += "\n" + Path(__file__).with_name("mixed.sql").read_text()
        (artifact / "seed.sql").write_text(seed)
        result = command(["docker", "exec", "-i", container, "psql", "-h", "127.0.0.1", "-U", "bench",
                          "-d", "fixture", "-v", "ON_ERROR_STOP=1"], input=seed)
        (artifact / "seed.log").write_text(result.stdout + result.stderr)
        env = dict(os.environ, GOWORK="off", GOPROXY="off", BENCH_TEST_DATASET=dataset,
                   BENCH_TEST_DSN=f"postgres://bench:bench@127.0.0.1:{port}/fixture?sslmode=disable")
        failures = []
        for protocol in ("h1", "h2"):
            env["BENCH_TEST_PROTOCOL"] = protocol
            for fixture in frameworks:
                test_run = "^Test(PostgresContract|UserIDSQLProjection)$"
                pass_marker = b"--- PASS: TestPostgresContract "
                module = "compare" if fixture == "luxo-binary" else fixture
                targets = [str(file) for file in sorted(generated.glob("*.go"))] if fixture == "luxo-binary" else ["."]
                if fixture in CONNECT_CODECS:
                    module, targets = "gqlgen-pg", ["./connectposts"]
                if fixture == "connect-json-pg":
                    test_run, pass_marker = "^TestPostgresJSONContract$", b"--- PASS: TestPostgresJSONContract "
                env["BENCH_CASE_FILE"] = str(artifact / f"{fixture}-{protocol}-cases.json")
                result = subprocess.run(["go", "test", "-timeout=60s", "-count=1", "-v", "-run",
                                         test_run, *targets],
                                        cwd=ROOT / "benchmark" / module, env=env,
                                        capture_output=True)
                name = f"{fixture}-{protocol}"
                (artifact / f"{name}.log").write_bytes(result.stdout + result.stderr)
                if result.returncode or b"--- SKIP" in result.stdout or pass_marker not in result.stdout:
                    failures.append(name)
                print(f"{name}: exit {result.returncode}", flush=True)
        metadata["failed"] = failures
        if failures:
            raise RuntimeError(f"contract verification failed: {failures}; see {artifact}")
        if set(CONNECT_CODECS).issubset(frameworks):
            metadata["matchingSQL"] = prove_matching_sql(artifact)
        if metadata["sources"] != source_hashes():
            raise RuntimeError("fixture sources changed during verification")
    except subprocess.CalledProcessError as error:
        (artifact / "command-error.log").write_text((error.stdout or "") + (error.stderr or ""))
        raise
    finally:
        (artifact / "metadata.json").write_text(json.dumps(metadata, indent=2) + "\n")
        command(["docker", "rm", "-fv", container])


def prove_matching_sql(artifact):
    proof = {}
    for protocol in ("h1", "h2"):
        traces = []
        for framework in CONNECT_CODECS:
            cases = json.loads((artifact / f"{framework}-{protocol}-cases.json").read_text())
            log = (artifact / f"{framework}-{protocol}.log").read_text().splitlines()
            sql = [json.loads(line.split("CONTRACT_OBSERVATION ", 1)[1])["sql"]
                   for line in log if "CONTRACT_OBSERVATION " in line]
            if not sql or len(sql) != len(cases):
                raise ValueError(f"missing SQL observations for {framework}/{protocol}")
            traces.append({case["name"]: statements for case, statements in zip(cases, sql)})
        if traces[0] != traces[1]:
            raise ValueError(f"Connect codec SQL differed for {protocol}")
        proof[protocol] = traces[0]
    return proof


def prepare_luxo(artifact):
    generated = artifact / "generated"
    env = dict(os.environ, GOWORK="off", GOPROXY="off")
    result = command(["go", "run", "./cmd/generate", "-source", "fixture/posts.luxo",
                      "-out", str(generated), "-package", "main"],
                     cwd=ROOT / "benchmark/compare", env=env)
    (artifact / "generate.log").write_text(result.stdout + result.stderr)
    shutil.copyfile(ROOT / "benchmark/compare/fixture/posts_test.go.txt", generated / "contract_test.go")
    shutil.copyfile(ROOT / "benchmark/compare/fixture/posts_main.go.txt", generated / "main.go")
    hashes = {file.name: hashlib.sha256(file.read_bytes()).hexdigest() for file in sorted(generated.iterdir())}
    (artifact / "generated-sha256.json").write_text(json.dumps(hashes, indent=2) + "\n")
    return generated


def source_hashes():
    result = {}
    for module in ("contract", "gin-gorm", "ent-gin", "gqlgen-pg"):
        for file in sorted((ROOT / "benchmark" / module).rglob("*")):
            if file.is_file() and (file.suffix in (".go", ".sql", ".py", ".graphqls", ".proto", ".yml") or file.name in ("go.mod", "go.sum")):
                result[str(file.relative_to(ROOT))] = hashlib.sha256(file.read_bytes()).hexdigest()
    files = list((ROOT / "benchmark/compare/cmd/generate").glob("*.go"))
    files += [ROOT / "benchmark/compare" / name for name in ("go.mod", "go.sum", "fixture/posts.luxo", "fixture/posts_test.go.txt", "fixture/posts_main.go.txt")]
    for directory in ("luxo/pkg", "luxo/internal"):
        files += list((ROOT / directory).rglob("*.go"))
    for file in sorted(files):
        result[str(file.relative_to(ROOT))] = hashlib.sha256(file.read_bytes()).hexdigest()
    return result


def wait_ready(container):
    for _ in range(60):
        result = subprocess.run(["docker", "exec", container, "pg_isready", "-h", "127.0.0.1", "-U", "bench", "-d", "fixture"],
                                capture_output=True)
        if result.returncode == 0:
            return
        time.sleep(0.5)
    raise RuntimeError("owned PostgreSQL container did not become ready")


if __name__ == "__main__":
    run()
