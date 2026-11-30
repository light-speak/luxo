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
REJECTION = b"luxo-network-rejection "
SETUP = """
/usr/sbin/ip link set dev lo up
exec /usr/bin/setpriv --reuid "$1" --regid "$2" "$3" --no-new-privs \
    --inh-caps=-all --ambient-caps=-all --bounding-set=-all /usr/bin/python3 -I -B "$4"
"""
LIMITS = ("RLIMIT_NOFILE", "RLIMIT_NPROC", "RLIMIT_AS", "RLIMIT_STACK")
RESTORABLE_LIMITS = ("RLIMIT_NOFILE", "RLIMIT_STACK")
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


def public_identity(current):
    return {**current, "cgroup": sha256(current["cgroup"].encode()).hexdigest()}


def identity_differences(expected, current):
    old, new = public_identity(expected), public_identity(current)
    fields = {key: {"expected": old[key], "observed": new[key]} for key in old
              if key != "limits" and old[key] != new[key]}
    for name in LIMITS:
        if old["limits"][name] != new["limits"][name]:
            fields["limits." + name] = {"expected": old["limits"][name], "observed": new["limits"][name]}
    for name, effective in (("uid", os.geteuid()), ("gid", os.getegid())):
        if effective != current[name]:
            fields["effective_" + name] = {"expected": current[name], "observed": effective}
        if current[name] <= 0:
            fields["unprivileged_" + name] = {"expected": "positive", "observed": current[name]}
    return fields


def checked_detail(condition, phase, message, fields):
    if not condition:
        sys.stderr.buffer.write(REJECTION + json.dumps({"phase": phase, "differences": fields},
                                                       sort_keys=True).encode() + b"\n")
        raise RuntimeError(message)


def restore_runner_limits(expected, current):
    # This runs after setpriv. Reject any other drift before changing a limit.
    differences = identity_differences(expected, current)
    allowed = {"limits." + name for name in RESTORABLE_LIMITS}
    if not differences or differences.keys() - allowed:
        return current, {}

    adjustments = {name: tuple(expected["limits"][name]) for name in RESTORABLE_LIMITS
                   if "limits." + name in differences}
    for name, target in adjustments.items():
        inherited_hard = current["limits"][name][1]
        within_hard_limit = inherited_hard == resource.RLIM_INFINITY or all(0 <= limit <= inherited_hard for limit in target)
        checked_detail(within_hard_limit, "identity", f"cannot restore {name} within the inherited hard limit",
                       differences)
    for name, target in adjustments.items():
        try:
            resource.setrlimit(getattr(resource, name), target)
        except (OSError, ValueError) as error:
            checked_detail(False, "identity", f"could not restore the runner's {name}: {error}", differences)
    return identity(), differences


def execute():
    payload = json.load(sys.stdin)
    current, restored = restore_runner_limits(payload["identity"], identity())
    net = namespace()
    if not (current == payload["identity"] and current["uid"] > 0 and current["gid"] > 0
            and os.geteuid() == current["uid"] and os.getegid() == current["gid"]):
        checked_detail(False, "identity", "network namespace changed the benchmark user, CPU or process limits",
                       identity_differences(payload["identity"], current))
    interfaces = socket.if_nameindex()
    checked_detail(net != payload["namespace"] and interfaces == [(1, "lo")], "namespace",
                   "expected a fresh loopback-only network namespace",
                   {"parentNamespace": payload["namespace"], "observedNamespace": net, "interfaces": interfaces})
    settings = tcp_settings()
    checked_detail(settings == payload["settings"], "tcp-settings", "isolated TCP settings differ from the parent kernel",
                   {key: {"expected": payload["settings"][key], "observed": observed}
                    for key, observed in settings.items() if observed != payload["settings"][key]})
    start = tcp_counters()
    checked_detail(not any(start.values()), "tcp-start", "new network namespace contains prior TCP TIME_WAIT state", start)
    measured = subprocess.run(payload["command"], cwd=payload["cwd"], env=payload["environment"],
                              check=False, stdin=subprocess.DEVNULL)
    result = measured.returncode if measured.returncode >= 0 else 128 - measured.returncode
    evidence = {"identity": current, "parentNamespace": payload["namespace"], "namespace": net,
                "settings": settings, "start": start, "end": tcp_counters(), "returnCode": result}
    if restored:
        evidence["restoredLimits"] = restored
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


def launcher():
    parent = identity()
    parent_net, settings = namespace(), tcp_settings()
    # A negative count identifies the shared initial TCP hash table in the child.
    settings["tcp_ehash_entries"] = [-abs(settings["tcp_ehash_entries"][0])]
    require(parent["uid"] > 0 and parent["gid"] > 0, "benchmark must be launched by the runner user")
    groups = "--groups=" + ",".join(str(group) for group in parent["groups"]) if parent["groups"] else "--clear-groups"
    command = ["/usr/bin/sudo", "-n", "/usr/bin/unshare", "--net", "--", "/bin/sh", "-eu", "-c", SETUP,
               "luxo-loopback", str(parent["uid"]), str(parent["gid"]), groups, str(Path(__file__).resolve())]
    return command, {"identity": parent, "namespace": parent_net, "settings": settings}


def request_context(context, argv, cwd):
    return {**context, "environment": dict(os.environ), "cwd": os.fspath(cwd),
            "command": [os.fspath(arg) for arg in argv]}


def preflight(output):
    route = json.loads((output / "route.json").read_bytes())
    require(route["groups"] == ["close"], "wrong matched-host preflight route")
    report = {"route": route, "command": ["/bin/true"], "passed": False, "rejections": []}
    try:
        command, original = launcher()
        request = request_context(original, report["command"], output)
        completed = subprocess.run(command, input=json.dumps(request).encode(), capture_output=True,
                                   check=False, timeout=30)
        report["returnCode"] = completed.returncode
        telemetry = []
        for line in completed.stderr.splitlines(keepends=True):
            if line.startswith(MARKER):
                telemetry.append(json.loads(line[len(MARKER):]))
            elif line.startswith(REJECTION):
                report["rejections"].append(json.loads(line[len(REJECTION):]))
            else:
                sys.stderr.buffer.write(line)
        for rejection in report["rejections"]:
            print("Namespace preflight differences:", json.dumps(rejection, sort_keys=True), file=sys.stderr)
        require(completed.returncode == 0 and not completed.stdout and len(telemetry) == 1 and not report["rejections"],
                "matched-host /bin/true namespace preflight rejected")
        row, = telemetry
        require(row["identity"] == original["identity"] and row["settings"] == original["settings"]
                and row["parentNamespace"] == original["namespace"] and row["returnCode"] == 0,
                "namespace preflight telemetry does not match the original process")
        check_telemetry(row)
        report["telemetry"] = {**row, "identity": public_identity(row["identity"])}
        report["passed"] = True
    except (RuntimeError, OSError, subprocess.SubprocessError, KeyError, ValueError) as error:
        report["error"] = str(error)
        failure = {"error": report["error"], "stage": "namespace-preflight", "rejections": report["rejections"]}
        (output / "failure.json").write_text(json.dumps(failure, indent=2) + "\n")
        raise
    finally:
        (output / "namespace-preflight.json").write_text(json.dumps(report, indent=2) + "\n")


def wrap(sample, base, candidate, evidence):
    require(sample.__code__.co_names == ("call",) and not sample.__code__.co_freevars,
            "pinned benchmark command has a new dependency")
    command, initial = launcher()
    parent, parent_net, settings = (initial[key] for key in ("identity", "namespace", "settings"))
    roles = {base / "pkg/lux/api": "A", candidate / "pkg/lux/api": "H"}

    def in_fresh_namespace(*args, cwd):
        request = request_context(initial, args, cwd)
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
    if sys.argv[1:] == ["--preflight"]:
        preflight(Path(__file__).resolve().parents[2] / ".tmp/stream-generated-close-witness-native")
    else:
        require(not sys.argv[1:], "unknown namespace sampler command")
        sys.exit(execute())
