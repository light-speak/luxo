"""Stage, build and run the public Luxo comparison workloads."""

import argparse
from contextlib import contextmanager
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

from cohorts import dedicated_runner
from docker_run import docker, pinned_image
from reports import paired
from stage_release import stage_release, verify_release


HERE = Path(__file__).resolve().parent
PROFILE = json.loads((HERE / "profile.json").read_text())
GO = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off", PYTHONDONTWRITEBYTECODE="1")
TRANSPORT = {
    "rest-h2c": (4, False, "stock"),
    "grpc-tls-stock": (4, True, "stock"),
    "optimized-grpc-h2c": (2, False, "tuned"),
    "optimized-grpc-tls": (2, True, "tuned"),
}
NATIVE_RPC_BASELINES = {
    "lrpc-grpc-cleartext": "grpc",
    "lrpc-http2-cleartext": "luxo-h2-prototype",
}
TRANSPORT.update(dict.fromkeys(NATIVE_RPC_BASELINES, (4, False, "stock")))
QUERIES = {"pg-projected": "projected list", "pg-wide": "wide list"}
QUERY_FRAMEWORKS = ("gin-gorm", "ent-gin", "luxo-binary", "gqlgen-pg")
CONNECT_CODECS = ("connect-pg", "connect-json-pg")


def save(path, value):
    path.write_text(json.dumps(value, indent=2, allow_nan=False) + "\n")


def build_command(arguments, cwd, prefix, workspace):
    result = subprocess.run(arguments, cwd=cwd, env=GO, text=True, stdout=subprocess.PIPE, check=True)
    directories = [line[len(prefix):] for line in result.stdout.splitlines() if line.startswith(prefix)]
    if len(directories) != 1:
        raise RuntimeError(f"expected one artifact path from {arguments[0]}")
    path = (cwd / directories[0]).resolve(strict=True)
    path.relative_to(workspace / ".tmp")
    return path


def workspace_path(path):
    workspace = path.resolve(strict=True)
    root = (HERE.parents[1] / ".tmp").resolve(strict=True)
    if workspace == root or not workspace.is_relative_to(root) or not (workspace / "release-source.json").is_file():
        raise ValueError("expected a prepared workspace in the repository .tmp directory")
    return workspace


def read_builds(workspace):
    path = workspace / ".tmp/builds.json"
    return json.loads(path.read_text()) if path.is_file() else {}


def image_ref(path):
    data = json.loads(path.read_text())[0]
    return {"id": data["Id"], "tag": data["RepoTags"][0]}


def prepare(args):
    core = args.core_checkout.resolve()
    output = args.workspace.resolve()
    (HERE.parents[1] / ".tmp").mkdir(exist_ok=True)
    stage_release(HERE, core, args.revision, output, offline=args.offline)
    print(output)


def build(args):
    if args.stock_only and args.group != "echo":
        raise ValueError("--stock-only requires the echo build")
    if args.group != "postgres" and (args.connect or args.connect_codecs or args.dataset != "large"):
        raise ValueError("Connect and seed options require the PostgreSQL build")
    workspace = workspace_path(args.workspace)
    verify_release(workspace)
    compare = workspace / "benchmark/compare"
    state = read_builds(workspace)
    if args.group in state:
        raise ValueError(f"{args.group} is already built")
    if args.group == "echo":
        command = ["bash", "build.sh"]
        if not args.stock_only:
            command.append("--go-http2=optimized")
        artifact = build_command(command, compare, "Prepared artifacts: ", workspace)
        stock_manifest = "image.json" if args.stock_only else "image-stock.json"
        state["echo"] = {"path": str(artifact), "stock": image_ref(artifact / stock_manifest)}
        if not args.stock_only:
            state["echo"]["tuned"] = image_ref(artifact / "image.json")
    else:
        database = pinned_image(args.db_image)["Id"]
        check = workspace / "benchmark/contract/check"
        verify = [sys.executable, "run.py", "--dataset", args.dataset, "--db-image", database]
        bundle = [sys.executable, "build_query.py", "--graphql"]
        if args.connect_codecs:
            bundle = [sys.executable, "build_query.py", "--connect-codecs"]
            for framework in CONNECT_CODECS:
                verify += ["--framework", framework]
        elif args.connect:
            bundle.append("--connect")
            for framework in (*QUERY_FRAMEWORKS, "connect-pg"):
                verify += ["--framework", framework]
        contract = build_command(verify, check, "artifacts: ", workspace)
        seed_key = "mixedSeedSHA256" if args.dataset == "mixed" else "seedSHA256"
        if sha256((contract / "seed.sql").read_bytes()).hexdigest() != PROFILE["postgresql"][seed_key]:
            raise ValueError("PostgreSQL seed differs from the published fixture")
        artifact = build_command([*bundle, str(contract)], check, "artifacts: ", workspace)
        state["postgres"] = {
            "path": str(artifact), "database": database,
            "connect": args.connect,
            "connect_codecs": args.connect_codecs,
            "dataset": args.dataset,
            "image": {"id": (artifact / "image-id.txt").read_text().strip(),
                      "tag": "luxo-query-benchmark:" + artifact.name.replace(".", "-")},
        }
    save(workspace / ".tmp/builds.json", state)
    print(artifact)


@contextmanager
def control_paths(workspace, final, assets, shared):
    base = workspace / "benchmark/compare"
    if shared is None:
        yield base, final, assets
        return
    shared = shared.resolve(strict=True)
    if "," in str(shared):
        raise ValueError("Docker bind paths must not contain commas")
    with TemporaryDirectory(prefix="luxo-compare-", dir=shared) as external, \
            TemporaryDirectory(prefix="control-", dir=workspace / ".tmp") as local:
        external, local = Path(external), Path(local)
        base = local / "benchmark/compare"
        base.mkdir(parents=True)
        (local / ".tmp").symlink_to(external, target_is_directory=True)
        if assets:
            fixed = external / "query-assets"
            fixed.mkdir()
            names = ["bundle-sha256.json", "image-id.txt", "seed.sql", "query-client"]
            frameworks = json.loads((assets / "verification.json").read_text())["frameworks"]
            if set(frameworks) == set(CONNECT_CODECS):
                names.append("same-sql.json")
            elif set(frameworks) not in (set(QUERY_FRAMEWORKS), {*QUERY_FRAMEWORKS, "connect-pg"}):
                raise ValueError("unexpected query bundle framework inventory")
            for name in frameworks:
                if name != "connect-json-pg":
                    names.append(name)
                names.extend((f"{name}-h1-cases.json", f"{name}-h2-cases.json"))
            for name in names:
                shutil.copy2(assets / name, fixed / name)
            assets = fixed
        result = external / final.name
        try:
            yield base, result, assets
        finally:
            if result.exists():
                shutil.move(result, final)


def probe_mount(path, image, entry):
    try:
        docker("run", "--rm", "--pull=never", "--network=none", "--read-only",
               "--mount", f"type=bind,src={path},dst=/control,readonly",
               "--entrypoint", entry, image, "-help", stderr=subprocess.STDOUT)
    except subprocess.CalledProcessError as error:
        raise RuntimeError(f"Docker cannot use the control directory {path}: {error.output.strip()}") from error


def measurement_shape(workload, size=None, concurrency=None):
    native_rpc = workload in NATIVE_RPC_BASELINES
    if not native_rpc and (size is not None or concurrency is not None):
        raise ValueError("payload and concurrency overrides require a native RPC workload")
    echo = PROFILE["echo"]
    size = echo["bytes"] if size is None else size
    concurrency = echo["concurrency"] if concurrency is None else concurrency
    output_name = f"{workload}-{size}b-c{concurrency}" if native_rpc else workload
    return size, concurrency, output_name


def paired_transport_args(workload, stock_image):
    native_baseline = NATIVE_RPC_BASELINES.get(workload)
    return [
        "-baseline-image", stock_image,
        "-baseline-framework", native_baseline or "grpc",
        "-candidate-framework", "luxo-rpc" if native_baseline else "luxo-h2-prototype",
        "-observe-host-cpu", "-min-host-idle", "85",
    ]


def run_matrix(args):
    workspace = workspace_path(args.workspace)
    verify_release(workspace)
    base = workspace / "benchmark/compare"
    builds = read_builds(workspace)
    size, concurrency, output_name = measurement_shape(args.workload, args.payload_bytes, args.concurrency)
    query = builds["postgres"] if args.workload in QUERIES else None
    include_connect = query is not None and query.get("connect", False)
    compare_connect_codecs = query is not None and query.get("connect_codecs", False)
    if include_connect:
        output_name += "-connect"
    if compare_connect_codecs:
        output_name += "-connect-codecs"
    if query is not None and query.get("dataset") == "mixed":
        output_name += "-mixed"
    output = workspace / ".tmp" / output_name
    if output.exists():
        raise FileExistsError(output)
    observer = args.resource_observer.resolve(strict=True) if args.resource_observer else None
    if args.workload in TRANSPORT and args.workload != "rest-h2c" and observer is None:
        raise ValueError("paired transport requires --resource-observer for synchronized host and guest samples")
    command = ["-size", str(size), "-concurrency", str(concurrency), "-settle-timeout", "5m"]
    assets = None
    if observer:
        command += ["-resource-observer", str(observer)]
    if query is not None:
        artifact = Path(query["path"])
        assets = artifact
        runner = artifact / "runner"
        image, client = query["image"]["id"], "/query-client"
        command += ["-image", image, "-rounds", "5" if include_connect else "4", "-query-db-image", query["database"],
                    "-query-protocol", "h2", "-query-case", QUERIES[args.workload]]
        if compare_connect_codecs:
            command.append("-query-connect-codecs")
        else:
            command.append("-query-graphql")
        if include_connect:
            command.append("-query-connect")
    else:
        echo = builds["echo"]
        artifact = Path(echo["path"])
        runner = artifact / "runner"
        rounds, tls, role = TRANSPORT[args.workload]
        if role not in echo:
            raise ValueError(f"{args.workload} requires the tuned echo build")
        image, client = echo[role]["id"], "/client"
        command += ["-image", image, "-rounds", str(rounds)]
        if args.workload == "rest-h2c":
            runner = artifact / "runner-dedicated"
            if not runner.exists():
                overlay = dedicated_runner(base, artifact / "dedicated")
                for tool in ("runner", "report"):
                    subprocess.run(["go", "build", "-trimpath", "-overlay", overlay, "-o",
                                    artifact / f"{tool}-dedicated", f"./cmd/{tool}"], cwd=base, env=GO, check=True)
        else:
            command += paired_transport_args(args.workload, echo["stock"]["id"])
        if tls:
            command.append("-tls")
    with control_paths(workspace, output, assets, args.shared_scratch) as (cwd, destination, assets):
        probe_mount(destination.parent, image, client)
        command += ["-output", str(destination)]
        if assets:
            command += ["-query-assets", str(assets)]
        save(workspace / ".tmp" / f"{output_name}.argv.json", [str(runner), *command])
        subprocess.run([runner, *command], cwd=cwd, check=True)
    if args.workload in QUERIES:
        with (output / "report.json").open("x") as receipt:
            subprocess.run(["go", "run", "./cmd/report", "-queries", "-input", output, "-query-assets", artifact],
                           cwd=base, env=GO, check=True, stdout=receipt)
    elif args.workload == "rest-h2c":
        with (output / "report.md").open("x") as receipt:
            subprocess.run([artifact / "report-dedicated", "-input", output], check=True, stdout=receipt)
    else:
        save(output / "report.json", paired(output))
    print(output)


def cleanup(args):
    workspace = workspace_path(args.workspace)
    state = read_builds(workspace)
    images = []
    echo = state.get("echo", {})
    images.extend(echo[role] for role in ("stock", "tuned") if role in echo)
    if "postgres" in state:
        images.append(state["postgres"]["image"])
    for image in images:
        tag = image["tag"]
        if not re.fullmatch(r"(luxo-benchmark:release-[A-Za-z0-9]+-(?:stock|optimized)|luxo-query-benchmark:query-build-[A-Za-z0-9_-]+)", tag):
            raise ValueError("refusing to remove an unrelated image tag")
        ids = docker("image", "ls", "--no-trunc", "--format", "{{.ID}}", "--filter", f"reference={tag}").splitlines()
        if ids == [image["id"]]:
            docker("image", "rm", tag)
        elif ids:
            raise ValueError(f"image tag changed: {tag}")
    (workspace / ".tmp/builds.json").unlink(missing_ok=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(required=True)
    staging = sub.add_parser("prepare", help="stage a clean benchmark workspace")
    staging.add_argument("workspace", type=Path)
    staging.add_argument("--core-checkout", type=Path, default=HERE.parents[1])
    staging.add_argument("--revision", default=PROFILE["core"])
    staging.add_argument("--offline", action="store_true")
    staging.set_defaults(action=prepare)
    building = sub.add_parser("build", help="build the echo or verified PostgreSQL fixture images")
    building.add_argument("workspace", type=Path)
    building.add_argument("group", choices=("echo", "postgres"))
    building.add_argument("--stock-only", action="store_true", help="build only the stock echo image")
    query_mode = building.add_mutually_exclusive_group()
    query_mode.add_argument("--connect", action="store_true", help="include Connect-Go in the PostgreSQL fixture")
    query_mode.add_argument("--connect-codecs", action="store_true", help="compare Protobuf and JSON with identical SQL")
    building.add_argument("--dataset", choices=("large", "mixed"), default="large", help="PostgreSQL seed profile")
    building.add_argument("--db-image", default=PROFILE["postgres"], help="local PostgreSQL image")
    building.set_defaults(action=build)
    measure = sub.add_parser("measure", help="run one Go or PostgreSQL cohort")
    measure.add_argument("workspace", type=Path)
    measure.add_argument("workload", choices=(*TRANSPORT, *QUERIES))
    measure.add_argument("--payload-bytes", type=int, choices=(128, 4096, 65536), help="native RPC echo payload")
    measure.add_argument("--concurrency", type=int, choices=(1, 8, 32), help="native RPC in-flight calls")
    measure.add_argument("--resource-observer", type=Path, help="resource stream launcher for a remote Docker host")
    measure.add_argument("--shared-scratch", type=Path,
                         help="existing Docker-visible directory when the VM cannot see the checkout")
    measure.set_defaults(action=run_matrix)
    clean = sub.add_parser("clean", help="remove images owned by this workspace")
    clean.add_argument("workspace", type=Path)
    clean.set_defaults(action=cleanup)
    options = parser.parse_args()
    try:
        options.action(options)
    except (KeyError, OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")
