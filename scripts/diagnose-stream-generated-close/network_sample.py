"""Run the original timed executable in one fresh Linux loopback namespace."""

from collections import defaultdict
from hashlib import sha256
import csv
import json
import os
from pathlib import Path
import resource
import socket
import subprocess
import sys
from types import FunctionType


MARKER = b"luxo-network-sample "
SETUP = """
/usr/sbin/ip link set dev lo up
exec /usr/bin/setpriv --reuid "$1" --regid "$2" "$3" --no-new-privs \
    --inh-caps=-all --ambient-caps=-all --bounding-set=-all /usr/bin/python3 -I -B "$4"
"""
LIMITS = ("RLIMIT_NOFILE", "RLIMIT_NPROC", "RLIMIT_AS", "RLIMIT_STACK")
SYSCTLS = ("ip_local_port_range", "tcp_tw_reuse", "tcp_max_tw_buckets", "tcp_ehash_entries")
COUNTERS = ("TW", "TWKilled", "TCPTimeWaitOverflow")


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def identity():
    return {
        "uid": os.getuid(), "gid": os.getgid(), "groups": sorted(os.getgroups()),
        "affinity": sorted(os.sched_getaffinity(0)), "nice": os.getpriority(os.PRIO_PROCESS, 0),
        "limits": {name: list(resource.getrlimit(getattr(resource, name))) for name in LIMITS},
        "cgroup": Path("/proc/self/cgroup").read_text(),
        "umask": next(line.split()[1] for line in Path("/proc/self/status").read_text().splitlines()
                      if line.startswith("Umask:")),
    }


def namespace():
    return os.readlink("/proc/self/ns/net")


def tcp_settings():
    root = Path("/proc/sys/net/ipv4")
    return {name: [int(value) for value in (root / name).read_text().split()] for name in SYSCTLS}


def tcp_counters():
    sockstat = next(row.split() for row in Path("/proc/net/sockstat").read_text().splitlines()
                    if row.startswith("TCP: "))
    tcp = dict(zip(sockstat[1::2], sockstat[2::2], strict=True))
    tcpext = [row.split()[1:] for row in Path("/proc/net/netstat").read_text().splitlines()
              if row.startswith("TcpExt: ")]
    values = dict(zip(*tcpext, strict=True))
    return {"timeWait": int(tcp["tw"]), **{name: int(values[name]) for name in COUNTERS}}


def execute():
    payload = json.load(sys.stdin)
    current = identity()
    net = namespace()
    require(current == payload["identity"] and current["uid"] > 0 and current["gid"] > 0
            and os.geteuid() == current["uid"] and os.getegid() == current["gid"],
            "network namespace changed the benchmark user, CPU or process limits")
    require(net != payload["namespace"] and socket.if_nameindex() == [(1, "lo")],
            "expected a fresh loopback-only network namespace")
    settings = tcp_settings()
    require(settings == payload["settings"], f"isolated TCP settings differ from the parent kernel: {settings}")
    start = tcp_counters()
    require(not any(start.values()), "new network namespace contains prior TCP TIME_WAIT state")
    measured = subprocess.run(payload["command"], cwd=payload["cwd"], env=payload["environment"],
                              check=False, stdin=subprocess.DEVNULL)
    result = measured.returncode if measured.returncode >= 0 else 128 - measured.returncode
    evidence = {"identity": current, "parentNamespace": payload["namespace"], "namespace": net,
                "settings": settings, "start": start, "end": tcp_counters(), "returnCode": result}
    sys.stderr.buffer.write(MARKER + json.dumps(evidence, sort_keys=True).encode() + b"\n")
    return result


def check_telemetry(row):
    start, end = row["start"], row["end"]
    require(row["namespace"] != row["parentNamespace"] and not any(start.values()) and row["identity"]["uid"] > 0,
            "benchmark did not start in an unprivileged, empty network namespace")
    # Linux counts each initial TIME_WAIT timer under TW or TWKilled. Their sum bounds
    # simultaneous TIME_WAIT without polling, even if some sockets expire before exit.
    peak_upper_bound = end["TW"] + end["TWKilled"]
    cap, = row["settings"]["tcp_max_tw_buckets"]
    hash_entries, = row["settings"]["tcp_ehash_entries"]
    require(hash_entries < 0 and 0 <= end["timeWait"] <= peak_upper_bound < cap and end["TCPTimeWaitOverflow"] == 0,
            f"single-child TIME_WAIT capacity invalid: {end}, cap {cap}")
    return peak_upper_bound


def wrap(sample, base, candidate, evidence):
    require(sample.__code__.co_names == ("call",) and not sample.__code__.co_freevars,
            "pinned benchmark command has a new dependency")
    parent = identity()
    parent_net, settings = namespace(), tcp_settings()
    # A negative count identifies the shared initial TCP hash table in the child.
    settings["tcp_ehash_entries"] = [-abs(settings["tcp_ehash_entries"][0])]
    require(parent["uid"] > 0 and parent["gid"] > 0, "benchmark must be launched by the runner user")
    groups = "--groups=" + ",".join(str(group) for group in parent["groups"]) if parent["groups"] else "--clear-groups"
    command = ["/usr/bin/sudo", "-n", "/usr/bin/unshare", "--net", "--", "/bin/sh", "-eu", "-c", SETUP,
               "luxo-loopback", str(parent["uid"]), str(parent["gid"]), groups, str(Path(__file__).resolve())]
    roles = {base / "pkg/lux/api": "A", candidate / "pkg/lux/api": "H"}

    def in_fresh_namespace(*args, cwd):
        request = {"identity": parent, "namespace": parent_net, "settings": settings, "environment": dict(os.environ),
                   "cwd": os.fspath(cwd), "command": [os.fspath(arg) for arg in args]}
        run = subprocess.run(command, input=json.dumps(request).encode(), capture_output=True, check=False, timeout=190)
        telemetry = []
        for line in run.stderr.splitlines(keepends=True):
            if line.startswith(MARKER):
                telemetry.append(json.loads(line[len(MARKER):]))
            else:
                sys.stderr.buffer.write(line)
        require(len(telemetry) <= 1, "duplicate network isolation telemetry")
        if telemetry:
            row, = telemetry
            require(row["returnCode"] == run.returncode and row["identity"] == parent
                    and row["parentNamespace"] == parent_net and row["settings"] == settings,
                    "benchmark namespace wrapper reported a different process configuration")
            row.update(arm=roles[cwd],
                       benchtime=next(arg for arg in request["command"] if arg.startswith("-test.benchtime=")),
                       stdoutSHA256=sha256(run.stdout).hexdigest())
            with evidence.open("a", encoding="utf-8") as sink:
                sink.write(json.dumps(row, sort_keys=True) + "\n")
        run.check_returncode()
        require(len(telemetry) == 1, "missing isolated TCP benchmark telemetry")
        try:
            check_telemetry(row)
        except RuntimeError as error:
            raise subprocess.CalledProcessError(125, [*args, str(error)], output=run.stdout) from error
        return run.stdout

    return FunctionType(sample.__code__, {"call": in_fresh_namespace}, name=sample.__name__)


def verify(read, processes):
    records = [json.loads(line) for line in read("network-samples.jsonl").splitlines()]
    order = list(csv.DictReader(read("samples/order.tsv").decode().splitlines(), delimiter="\t"))
    require(len(order) == processes == 120 and len(records) == processes + 2, "wrong network-isolated process inventory")
    expected = [(arm, "-test.benchtime=1x", read(f"{role}/full-inventory.raw"))
                for role, arm in (("base", "A"), ("candidate", "H"))]
    raw, offsets = {}, defaultdict(int)
    for step in order:
        name = f"samples/{step['comparison']}-{step['block']}.{step['side']}.raw"
        if name not in raw:
            chunks = read(name).split(b"goos: linux\n")
            require(chunks[0] == b"" and len(chunks) == 11, "wrong namespace sample stdout inventory")
            raw[name] = chunks[1:]
        expected.append((step["arm"], "-test.benchtime=200ms", b"goos: linux\n" + raw[name][offsets[name]]))
        offsets[name] += 1
    peak_upper_bounds = []
    for row, (arm, benchtime, stdout) in zip(records, expected, strict=True):
        require(row["arm"] == arm and row["benchtime"] == benchtime and row["returnCode"] == 0
                and row["stdoutSHA256"] == sha256(stdout).hexdigest() and row["settings"] == records[0]["settings"]
                and row["identity"] == records[0]["identity"] and row["parentNamespace"] == records[0]["parentNamespace"],
                "network isolation record and archived benchmark output disagree")
        peak_upper_bounds.append(check_telemetry(row))
    return {"isolatedProcesses": len(records), "settings": records[0]["settings"],
            "maxTimeWaitUpperBound": max(peak_upper_bounds), "maxExitTimeWait": max(row["end"]["timeWait"] for row in records)}


if __name__ == "__main__":
    sys.exit(execute())
