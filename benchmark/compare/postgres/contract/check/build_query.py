#!/usr/bin/env python3
"""Build a fixed Linux query benchmark bundle without downloading images or modules."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import tempfile

from run import CONNECT_CODECS, ROOT, command


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def sources():
    result = {}
    for directory in (ROOT / "benchmark", ROOT / "luxo/pkg", ROOT / "luxo/internal"):
        for path in sorted(directory.rglob("*")):
            if path.is_file() and (path.suffix in (".go", ".py", ".sql", ".txt", ".luxo", ".graphqls", ".proto", ".yml") or path.name in ("go.mod", "go.sum")):
                result[str(path.relative_to(ROOT))] = digest(path)
    return result


def build():
    parser = argparse.ArgumentParser()
    parser.add_argument("verified", type=Path)
    parser.add_argument("--graphql", action="store_true")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--connect", action="store_true")
    mode.add_argument("--connect-codecs", action="store_true")
    args = parser.parse_args()
    if args.connect_codecs and args.graphql:
        parser.error("--connect-codecs uses only the shared Connect-Go service")
    verified = args.verified.resolve()
    frameworks = ["gin-gorm", "ent-gin", "luxo-binary"]
    if args.graphql:
        frameworks.append("gqlgen-pg")
    if args.connect:
        frameworks.append("connect-pg")
    if args.connect_codecs:
        frameworks = list(CONNECT_CODECS)
    if not verified.is_relative_to(ROOT / ".tmp"):
        raise RuntimeError("require project .tmp verification directory")
    metadata = json.loads((verified / "metadata.json").read_text())
    if metadata.get("failed") != []:
        raise RuntimeError("require successful semantic verification")
    if not set(frameworks).issubset(metadata.get("frameworks", ())):
        raise RuntimeError("require semantic verification for every bundled framework")
    if args.connect_codecs and set(metadata.get("matchingSQL", {})) != {"h1", "h2"}:
        raise RuntimeError("require matching SQL traces for the Connect codecs")
    for framework in frameworks:
        for protocol in ("h1", "h2"):
            if not (verified / f"{framework}-{protocol}-cases.json").is_file():
                raise RuntimeError(f"missing verified fixture: {framework}/{protocol}")
    for name, expected in metadata["sources"].items():
        if digest(ROOT / name) != expected:
            raise RuntimeError(f"verified source changed: {name}")
    for name, expected in json.loads((verified / "generated-sha256.json").read_text()).items():
        if digest(verified / "generated" / name) != expected:
            raise RuntimeError(f"generated source changed: {name}")
    architecture = command(["docker", "info", "--format", "{{.Architecture}}"] ).stdout.strip()
    arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[architecture]
    artifact = Path(tempfile.mkdtemp(prefix="query-build.", dir=ROOT / ".tmp"))
    print(f"artifacts: {artifact}", flush=True)
    before = sources()
    env = dict(os.environ, GOWORK="off", GOPROXY="off", CGO_ENABLED="0", GOOS="linux", GOARCH=arch)
    binaries = [name for name in frameworks if name != "connect-json-pg"]
    for name in [*binaries, "query-client"]:
        module = name if name in ("gin-gorm", "ent-gin", "gqlgen-pg") else "compare"
        targets = ["./cmd/query-client"] if name == "query-client" else ["."]
        if name == "gqlgen-pg":
            targets = ["./cmd/server"]
        if name == "connect-pg":
            module, targets = "gqlgen-pg", ["./cmd/connect-server"]
        if name == "luxo-binary":
            targets = [str(p) for p in sorted((verified / "generated").glob("*.go")) if not p.name.endswith("_test.go")]
        result = command(["go", "build", "-p", "2", "-trimpath", "-buildvcs=false", "-o", str(artifact / name), *targets], cwd=ROOT / "benchmark" / module, env=env)
        (artifact / f"{name}-build.log").write_text(result.stdout + result.stderr)
        (artifact / f"{name}-modules.txt").write_text(command(["go", "version", "-m", str(artifact / name)]).stdout)
    command(["go", "build", "-p", "2", "-trimpath", "-o", str(artifact / "runner"), "./cmd/runner"], cwd=ROOT / "benchmark/compare", env=dict(os.environ, GOWORK="off", GOPROXY="off"))
    for path in verified.glob("*-cases.json"):
        shutil.copyfile(path, artifact / path.name)
    shutil.copyfile(verified / "seed.sql", artifact / "seed.sql")
    if args.connect_codecs:
        (artifact / "same-sql.json").write_text(json.dumps(metadata["matchingSQL"], indent=2) + "\n")
    entrypoint = "connect-pg" if args.connect_codecs else "luxo-binary"
    (artifact / "Dockerfile").write_text("FROM scratch\nCOPY " + " ".join([*binaries, "query-client"]) +
                                         f" /\nUSER 65534:65534\nENTRYPOINT [\"/{entrypoint}\"]\n")
    tag = "luxo-query-benchmark:" + artifact.name.replace(".", "-")
    result = command(["docker", "build", "--network=none", "--pull=false", "-t", tag, str(artifact)])
    (artifact / "docker-build.log").write_text(result.stdout + result.stderr)
    image = command(["docker", "image", "inspect", tag, "--format", "{{.Id}}"]).stdout.strip()
    (artifact / "image-id.txt").write_text(image + "\n")
    hashes = {p.name: digest(p) for p in artifact.iterdir() if p.is_file()}
    (artifact / "bundle-sha256.json").write_text(json.dumps(hashes, indent=2) + "\n")
    if before != sources():
        raise RuntimeError("sources changed during build")
    (artifact / "sources.json").write_text(json.dumps(before, indent=2) + "\n")
    (artifact / "verification.json").write_text(json.dumps({"verified": str(verified), "frameworks": frameworks, "dataset": metadata["dataset"], "go": command(["go", "version"]).stdout.strip(), "image": image}, indent=2) + "\n")
    print(image, flush=True)


if __name__ == "__main__":
    build()
