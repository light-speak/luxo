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
QUERIES = {"pg-projected": "projected list", "pg-wide": "wide list"}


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
    workspace = workspace_path(args.workspace)
    verify_release(workspace)
    compare = workspace / "benchmark/compare"
    state = read_builds(workspace)
    if args.group in state:
        raise ValueError(f"{args.group} is already built")
    if args.group == "echo":
        artifact = build_command(["bash", "build.sh", "--go-http2=optimized"], compare,
                                 "Prepared artifacts: ", workspace)
        state["echo"] = {
            "path": str(artifact), "stock": image_ref(artifact / "image-stock.json"),
            "tuned": image_ref(artifact / "image.json"),
        }
    else:
        database = pinned_image(args.db_image)["Id"]
        check = workspace / "benchmark/contract/check"
        contract = build_command([sys.executable, "run.py", "--dataset", "large", "--db-image", database],
                                 check, "artifacts: ", workspace)
        if sha256((contract / "seed.sql").read_bytes()).hexdigest() != PROFILE["postgresql"]["seedSHA256"]:
            raise ValueError("PostgreSQL seed differs from the published fixture")
        artifact = build_command([sys.executable, "build_query.py", "--graphql", str(contract)],
                                 check, "artifacts: ", workspace)
        state["postgres"] = {
            "path": str(artifact), "database": database,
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
            for name in ("luxo-binary", "gin-gorm", "ent-gin", "gqlgen-pg"):
                names.extend((name, f"{name}-h1-cases.json", f"{name}-h2-cases.json"))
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


def run_matrix(args):
    workspace = workspace_path(args.workspace)
    verify_release(workspace)
    base = workspace / "benchmark/compare"
    builds = read_builds(workspace)
    output = workspace / ".tmp" / args.workload
    if output.exists():
        raise FileExistsError(output)
    observer = args.resource_observer.resolve(strict=True) if args.resource_observer else None
    if args.workload in TRANSPORT and args.workload != "rest-h2c" and observer is None:
        raise ValueError("paired transport requires --resource-observer for synchronized host and guest samples")
    command = ["-size", str(PROFILE["echo"]["bytes"]), "-concurrency", str(PROFILE["echo"]["concurrency"]),
               "-settle-timeout", "5m"]
    assets = None
    if observer:
        command += ["-resource-observer", str(observer)]
    if args.workload in QUERIES:
        query = builds["postgres"]
        artifact = Path(query["path"])
        assets = artifact
        runner = artifact / "runner"
        image, client = query["image"]["id"], "/query-client"
        command += ["-image", image, "-rounds", "4", "-query-db-image", query["database"],
                    "-query-protocol", "h2", "-query-graphql", "-query-case", QUERIES[args.workload]]
    else:
        echo = builds["echo"]
        artifact = Path(echo["path"])
        runner = artifact / "runner"
        rounds, tls, role = TRANSPORT[args.workload]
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
            command += ["-baseline-image", echo["stock"]["id"], "-baseline-framework", "grpc",
                        "-candidate-framework", "luxo-h2-prototype", "-observe-host-cpu", "-min-host-idle", "85"]
        if tls:
            command.append("-tls")
    with control_paths(workspace, output, assets, args.shared_scratch) as (cwd, destination, assets):
        probe_mount(destination.parent, image, client)
        command += ["-output", str(destination)]
        if assets:
            command += ["-query-assets", str(assets)]
        save(workspace / ".tmp" / f"{args.workload}.argv.json", [str(runner), *command])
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
    if "echo" in state:
        images.extend(state["echo"][role] for role in ("stock", "tuned"))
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
    building.add_argument("--db-image", default=PROFILE["postgres"], help="local PostgreSQL image")
    building.set_defaults(action=build)
    measure = sub.add_parser("measure", help="run one Go or PostgreSQL cohort")
    measure.add_argument("workspace", type=Path)
    measure.add_argument("workload", choices=(*TRANSPORT, *QUERIES))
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
