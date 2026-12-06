"""Record warm TCP sockets and verify forwarding call counts outside timed cohorts."""

import json
import subprocess
import time


def command(*args):
    return subprocess.check_output(args, text=True, timeout=30).strip()


def sockets(pid, ports, state):
    paths = [f"/proc/{pid}/net/{family}" for family in ("tcp", "tcp6")]
    lines = command("colima", "ssh", "--", "sudo", "-n", "cat", *paths).splitlines()
    matches = {}
    for line in lines:
        fields = line.split()
        if len(fields) < 4 or fields[3] != state:
            continue
        local, remote = fields[1:3]
        port = int(local.split(":")[1], 16)
        if port in ports:
            matches.setdefault(port, []).append([local, remote])
    return {str(port): sorted(matches.get(port, [])) for port in ports}


def pid(container):
    result = int(command("docker", "inspect", "--format", "{{.State.Pid}}", container))
    if result <= 0:
        raise ValueError("framework diagnostic container exited")
    return result


def loopback_bytes(leader):
    raw = command("colima", "ssh", "--", "sudo", "-n", "cat", f"/proc/{leader}/net/dev")
    fields, = (line.split(":", 1)[1].split() for line in raw.splitlines() if line.lstrip().startswith("lo:"))
    return int(fields[0]), int(fields[8])


def wait_ready(leader, port):
    end = time.monotonic() + 8
    while time.monotonic() < end:
        if sockets(leader, (port,), "0A")[str(port)]:
            return
        time.sleep(.15)
    raise TimeoutError(f"framework diagnostic listener is missing on port {port}")


def reference_count(container):
    command("docker", "stop", "--time", "8", container)
    raw = command("docker", "logs", container)
    records = [json.loads(line) for line in raw.splitlines() if line.startswith('{"ServerCalls":')]
    record, = records
    return record["ServerCalls"]


def diagnostic(containers, image, framework, workers, chain):
    downstream_args = ("-listen", "127.0.0.1:8081", "-transform", "-count-calls")
    limits = ["--read-only", "--pids-limit", "128", "--memory", "512m", "--memory-swap", "512m"]
    server_budget = ["--cpuset-cpus", "0", "--cpus", "1", "-e", "GOMAXPROCS=1"] if chain else [
        "--cpuset-cpus", "0,1", "--cpus", "2", "-e", "GOMAXPROCS=2"]
    with containers("rpc-diagnostic") as start:
        forwarding = ()
        if chain:
            down = start("downstream", *limits, "--cpuset-cpus", "1", "--cpus", "1", "-e", "GOMAXPROCS=1",
                         "--network", "none", image, "-framework", framework, *downstream_args)
            namespace = ["--network", "container:" + down]
            leader = pid(down)
            wait_ready(leader, 8081)
            forwarding = ("-downstream", "127.0.0.1:8081", "-count-calls")
        else:
            namespace = ["--network", "none"]
        server = start("server", *limits, *server_budget, *namespace, image, "-framework", framework, *forwarding)
        if not chain:
            leader = pid(server)
            namespace = ["--network", "container:" + server]
        wait_ready(leader, 8080)
        rx_before, tx_before = loopback_bytes(leader)
        client = start("client", *limits, *namespace, "--entrypoint", "/client", "--cpuset-cpus", "2,3", "--cpus", "2",
                       "-e", "GOMAXPROCS=2", image, "-framework", framework, "-size", "4096", "-concurrency",
                       str(workers), "-warmup", "1s", "-duration", "3s", *(("-transform",) if chain else ()))
        ports = (8080, 8081) if chain else (8080,)
        observations = []
        for delay in (1.45, .65):
            time.sleep(delay)
            observations.append(sockets(leader, ports, "01"))
        result = json.loads(command("docker", "logs", client)) if command("docker", "wait", client) == "0" else None
        rx_after, tx_after = loopback_bytes(leader)
        if not result or not result["Valid"] or any(result[phase]["Failures"] for phase in ("Warmup", "Measurement")):
            raise ValueError(f"invalid diagnostic verification for {framework}")
        count = sum(result[phase]["Success"] for phase in ("Warmup", "Measurement"))
        if count <= 0 or any(not records for sample in observations for records in sample.values()):
            raise ValueError(f"missing diagnostic observations for {framework}")
        calls = {}
        if chain:
            calls = {"server": reference_count(server), "downstream": reference_count(down)}
            if any(value != count for value in calls.values()):
                raise ValueError(f"forwarding call counts differ from {count}: {calls}")
    return {"framework": framework, "workers": workers, "topology": "two-hop" if chain else "direct",
            "socketCount": [{port: len(rows) for port, rows in obs.items()} for obs in observations],
            "sameSocketsInBothSamples": observations[0] == observations[1], "verifiedCalls": count,
            "calls": calls, "socketEndpoints": observations,
            "loopbackBytes": {"rx": rx_after - rx_before, "tx": tx_after - tx_before}}


def run(containers, images, output):
    rows = []
    for adapter, framework in (("kitex", "kitex-ttheader"), ("kratos", "kratos-grpc"), ("luxo-rpc", "luxo-rpc"), ("grpc", "grpc")):
        for workers, chain in ((1, False), (8, False), (32, False), (8, True)):
            rows.append(diagnostic(containers, images[adapter]["id"], framework, workers, chain))
            (output / "socket-diagnostics.json").write_text(json.dumps(rows, indent=2) + "\n")
            print(f"Socket diagnostic passed: {framework}, {workers} workers, chain={chain}", flush=True)
