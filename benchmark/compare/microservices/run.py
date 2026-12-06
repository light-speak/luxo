"""Run cleartext framework cohorts with fixed CPU budgets and immutable images."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

from colima_diagnostics import run as diagnose

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from docker_run import containers, docker
from framework_report import PAIRS, SIZE
from reports import paired, read
from run import control_paths, probe_mount, save, workspace_path
from stage_release import sha256, verify_release


def go_build(compare, output, target, env, *options):
    subprocess.run(["go", "build", "-p", "2", "-mod=readonly", "-trimpath", "-buildvcs=false",
                    *options, "-o", output, target], cwd=compare, env=env, check=True)
    return output


def binary_plan(compare, stage, env, chain):
    linux = dict(env, GOOS="linux", GOARCH="arm64", CGO_ENABLED="0")
    if chain:
        binaries = {}
        for kind in ("luxo-rpc", "grpc"):
            binary = go_build(compare, stage / kind, "./microservices/native", linux, "-ldflags=-X main.framework=" + kind)
            binaries[kind] = (binary, binary)
    else:
        binaries = {"control": tuple(go_build(compare, stage / role, "./cmd/" + role, linux)
                                     for role in ("server", "client"))}
    for name, _, _ in PAIRS:
        binary = go_build(compare / "microservices" / name, stage / name, ".", linux)
        binaries[name] = (binary, binary)
    return binaries


def framework_image(stage, name, binaries, owned):
    context = stage / ("image-" + name)
    context.mkdir()
    roles = ("server", "client")
    for binary, role in zip(binaries, roles):
        shutil.copy2(binary, context / role)
    (context / "Dockerfile").write_text('FROM scratch\nCOPY server /server\nCOPY client /client\n'
                                       'USER 65534:65534\nENTRYPOINT ["/server"]\n')
    tag = "luxo-benchmark:" + stage.name + "-" + name
    docker("build", "--network=none", "--pull=false", "--tag", tag, context)
    image, = json.loads(docker("image", "inspect", tag))
    owned[tag] = image["Id"]
    if (image["Os"], image["Architecture"]) != ("linux", "arm64"):
        raise ValueError(f"expected a Linux ARM64 image for {name}")
    return {"id": image["Id"], "binarySHA256": {role: sha256(binary) for role, binary in zip(roles, binaries)}}


def measure(workspace, output, tool, args, images):
    for workers in args.workers:
        for adapter, candidate, baseline in PAIRS:
            label = f"{adapter}-{baseline}-{SIZE}b-c{workers}"
            target = output / label
            baseline_image = images[baseline if args.chain else "control"]["id"]
            candidate_image = images[adapter]["id"]
            with control_paths(workspace, target, None, args.shared_scratch) as (cwd, destination, _):
                probe_mount(destination.parent, candidate_image, "/client")
                argv = [str(tool), "-baseline-image", baseline_image, "-image", candidate_image,
                        "-baseline-framework", baseline, "-candidate-framework", candidate, "-size", str(SIZE),
                        "-rounds", "4", "-concurrency", str(workers), "-settle-timeout", "5m",
                        "-observe-host-cpu", "-min-host-idle", "85", "-resource-observer", str(args.observer),
                        "-retry-clock-alignment", "3", "-output", str(destination)]
                if args.chain:
                    argv.append("-service-chain")
                save(target.with_suffix(".argv.json"), argv)
                subprocess.run(argv, cwd=cwd, check=True)
            save(target / "report.json", paired(target))
            print(target, flush=True)


def run(args):
    workspace = workspace_path(args.workspace)
    core = verify_release(workspace)
    compare = workspace / "benchmark/compare"
    output = workspace / ".tmp" / ("framework-chain" if args.chain else "framework-direct")
    output.mkdir()
    with TemporaryDirectory(prefix="framework-", dir=workspace / ".tmp") as temporary:
        stage = Path(temporary)
        env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", TMPDIR=str(stage), GOTMPDIR=str(stage))
        tool = go_build(compare, stage / "runner", "./cmd/runner", dict(env, CGO_ENABLED="1"))
        owned = {}
        try:
            binaries = binary_plan(compare, stage, env, args.chain)
            images = {name: framework_image(stage, name, files, owned) for name, files in binaries.items()}
            source = read(workspace / "release-source.json")
            save(output / "builds.json", {"core": core, "go": source["goVersion"], "images": images,
                                          "coordinatorSHA256": sha256(tool)})
            for name, files in binaries.items():
                for role, binary in zip(("server", "client"), files):
                    (output / f"{name}-{role}-build.txt").write_bytes(
                        subprocess.check_output(["go", "version", "-m", binary], env=env))
            if args.socket_diagnostics:
                diagnose(containers, images, output)
            measure(workspace, output, tool, args, images)
        finally:
            for tag, identity in owned.items():
                if docker("image", "inspect", "--format", "{{.Id}}", tag) == identity:
                    docker("image", "rm", tag)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("--observer", type=Path, required=True, help="launcher for the Linux ARM64 resource stream")
    parser.add_argument("--shared-scratch", type=Path, help="Docker-visible directory shared with the host")
    parser.add_argument("--workers", type=int, choices=(1, 8, 32), nargs="+")
    parser.add_argument("--chain", action="store_true", help="measure a separate upstream and downstream service")
    parser.add_argument("--socket-diagnostics", action="store_true", help="check warm sockets and downstream call counts in Colima")
    args = parser.parse_args()
    args.observer = args.observer.resolve(strict=True)
    args.workers = args.workers or ([8] if args.chain else [8, 1, 32])
    if len(args.workers) != len(set(args.workers)):
        parser.error("each worker count must be unique")
    if args.socket_diagnostics and not args.chain:
        parser.error("--socket-diagnostics uses the two-hop binaries")
    run(args)
