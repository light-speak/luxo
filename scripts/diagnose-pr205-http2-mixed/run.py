#!/usr/bin/env python3
"""Qualify PR #205 mixed response headers against exact A/H/C controls on one host."""

import argparse
from collections import Counter
import gzip
from hashlib import sha256
import json
import os
from pathlib import Path
import re
from statistics import median
import subprocess
from tempfile import TemporaryDirectory
from time import monotonic_ns

BASE = "eac40330133a7230475fd5239adf671c3866fb10"
HEAD = "7ac12dea78a26553304cae22d8e32f961925a8cf"
TREES = {
    "A": "4987c612b9711f23bffee4da25ccd106cdfe5cca",
    "H": "4e99833a08a4cb9a8fe94a81c1be97231fbd834b",
    "R": "a13382b7696cf35e7269c18bf63f87b3ed645499",
    "C": "7a8d20c2d40f96251c2eb960b664ca2c85147d04",
    "D": "c988b5e9634c45d2cd2cfebe3c962bdc462bbc45",
}
GO_VERSION = "go1.27.4"
PACKAGE = "./pkg/lux/h2transport"
LIFECYCLE_BLOB = "b2eaa77fcd049cc5c492dfbfc068af219a92447e"
WORKFLOW_REF = "refs/heads/diagnostics/pr205-http2-mixed-headers"
LIFECYCLE_REF = "refs/heads/diagnostics/pr205-linux-lifecycle"
LIFECYCLE_PARENT = "3023671079184dc9c839a7692a54266accab8200"
HISTORICAL_LINUX_CPU = "Intel(R) Xeon(R) 6975P-C"
FAILED_LINUX_CPU = "INTEL(R) XEON(R) PLATINUM 8573C"
PREVIOUS_FAILURE = {
    "run": 46342220717, "attempt": 1, "job": 141596284398, "head": LIFECYCLE_PARENT,
    "artifact": 15342564628, "sha256": "3796622d6c41f8d19205447709925603a5268c31699259dcb9118e20943689a7",
    "cpu": FAILED_LINUX_CPU, "sample": "lifecycle/2-9-AD-1.raw",
}
PAIRS = ("AA", "HH", "CC", "DD", "AD", "HD", "CD")
CONTROL_PAIRS = ("AA", "HH", "CC", "DD")
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"
INPUTS = {
    "mixed-header-regression.patch.gz": "b7d04c0172a7aa98b254df9c32dc96d469c2e298b32bf6a77fddc10eaaede18a",
    "mixed-header-candidate.patch.gz": "840d25971736d9d7733bdf0c4d7245141aae8b08e5ad0a8add5f875d12aee6e5",
    "standard-response-headers.patch.gz": "87cdb4b33f1252e96127b2ba500b10733bafe8b5748e76be0e489ecbc42efd8a",
    "original-warm_test.go.txt": "df0d47edd4846cfeec19fdad379e8c046a932af8aa75444c21d2748b78a5a49f",
    "supplemental-warm_test.go.txt": "9bd2aa5761c60952689c7c08892633cf919012be7b170edf473fbf8fa0f29a5f",
    "custom-warm_test.go.txt": "a94e3a8670c893f627aba20c5ec6fb04fb694e10c7b634c015921e8f0994ddf0",
}
CASES = {
    "json": ("original", "^BenchmarkDependencyPriorKnowledgeReuseWithContentType$", "BenchmarkDependencyPriorKnowledgeReuseWithContentType-2", 4096),
    "multiple": ("supplemental", "^BenchmarkDependencyPriorKnowledgeReuseResponseHeaders$/^multiple$", "BenchmarkDependencyPriorKnowledgeReuseResponseHeaders/multiple-2", 4096),
    "mixed": ("supplemental", "^BenchmarkDependencyPriorKnowledgeReuseResponseHeaders$/^mixed$", "BenchmarkDependencyPriorKnowledgeReuseResponseHeaders/mixed-2", 4096),
    "custom": ("custom", "^BenchmarkDependencyPriorKnowledgeReuseCustomHeaders$", "BenchmarkDependencyPriorKnowledgeReuseCustomHeaders-2", 4096),
    "lifecycle": ("lifecycle", "^BenchmarkPriorKnowledgeConnectionLifecycle$", "BenchmarkPriorKnowledgeConnectionLifecycle-2", 1024),
}
ALLOC_TEST = "TestResponseStandardHeaderEncodingAllocations"
TCP_TEST = "TestHandlerStandardResponseHeadersOnOneConnection"
SOURCE_DIR = Path(__file__).resolve().parent


def require(condition, message):
    if not condition:
        raise ValueError(message)


def run(*command, cwd, env=None, expected=0, log=None, input=None):
    proc = subprocess.run(command, cwd=cwd, env=env, input=input, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if log is not None:
        log.write_bytes(proc.stdout)
    if expected is not None and proc.returncode != expected:
        raise ValueError(f"exit {proc.returncode} from {command}:\n{proc.stdout.decode(errors='replace')}")
    return proc


def git(root, *args):
    return run("git", *args, cwd=root).stdout.decode().strip()


def write_json(out, name, data):
    (out / name).write_text(json.dumps(data, indent=2) + "\n")


def input_bytes(name):
    data = (SOURCE_DIR / name).read_bytes()
    return gzip.decompress(data) if name.endswith(".gz") else data


def verify_inputs(repo, hosted, lifecycle_only=False):
    for name, digest in INPUTS.items():
        require(sha256(input_bytes(name)).hexdigest() == digest, f"incorrect input {name}")
    for role, revision in (("A", BASE), ("H", HEAD)):
        require(git(repo, "rev-parse", f"{revision}^{{tree}}") == TREES[role], f"incorrect source tree {role}")
    git(repo, "merge-base", "--is-ancestor", BASE, HEAD)
    if hosted:
        active = git(repo, "rev-parse", "HEAD")
        ref = LIFECYCLE_REF if lifecycle_only else WORKFLOW_REF
        expected = ("light-speak/luxo", "push", ref, active)
        names = ("GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "GITHUB_SHA")
        require(tuple(os.environ.get(key) for key in names) == expected, "unexpected diagnostic event")
        parent = LIFECYCLE_PARENT if lifecycle_only else HEAD
        require(git(repo, "rev-parse", "HEAD^") == parent, "incorrect hosted diagnostic parent")


def setup_roles(repo, scratch, out, go_env, registered, lifecycle_only=False):
    arms, identities = {}, {}
    standard_patch = "standard-response-headers.patch.gz"
    roles = (
        ("A", BASE, ()),
        ("H", HEAD, ()),
        ("C", HEAD, (standard_patch,)),
        ("D", HEAD, (standard_patch, "mixed-header-candidate.patch.gz")),
        ("R", HEAD, (standard_patch, "mixed-header-regression.patch.gz")),
    )
    for role, revision, patches in (roles[:-1] if lifecycle_only else roles):
        worktree = scratch / role
        arms[role] = worktree
        git(repo, "worktree", "add", "--detach", str(worktree), revision)
        registered.append(worktree)
        for patch in patches:
            run("git", "apply", "--index", "-", cwd=worktree, input=input_bytes(patch))
        tree = git(worktree, "write-tree")
        require(tree == TREES[role], f"incorrect worktree {role}")
        blob = git(worktree, "rev-parse", f"{tree}:pkg/lux/h2transport/handler_bench_test.go")
        require(blob == LIFECYCLE_BLOB, f"changed lifecycle fixture in {role}")
        network = run("go", "list", "-m", "-f", "{{.Version}}", "golang.org/x/net", cwd=worktree, env=go_env).stdout.decode().strip()
        require(network == ("v0.58.0" if role == "A" else "v0.63.0"), f"incorrect x/net in {role}")
        identities[role] = dict(revision=revision, tree=tree, netVersion=network, lifecycleBlob=blob)
    write_json(out, "source.json", identities)
    return arms


def validate_tests(arms, out, go_env):
    red = run("go", "test", "-count=1", "-run", f"^{ALLOC_TEST}$/^mixed$", PACKAGE,
              cwd=arms["R"], env=go_env, expected=1, log=out / "allocation-regression-before.log").stdout.decode()
    pattern = rf"^    --- FAIL: {ALLOC_TEST}/mixed \("
    require(len(re.findall(pattern, red, re.M)) == 1 and
            red.count("response headers allocated 7.00 times, lowercase 1.00") == 1,
            "test-only mixed case must fail on the six duplicate allocations")
    run("go", "test", "-count=1", "-run", f"^{TCP_TEST}$", PACKAGE,
        cwd=arms["R"], env=go_env, log=out / "wire-before.log")
    for args, name in (
        (("-count=1",), "test"),
        (("-race", "-cover", "-count=1"), "race"),
    ):
        run("go", "test", *args, PACKAGE, cwd=arms["D"], env=go_env, log=out / f"{name}.log")
    run("go", "vet", PACKAGE, cwd=arms["D"], env=go_env, log=out / "vet.log")
    write_json(out, "checks.json", {"testOnlyRed": ["mixed"], "wireBeforePassed": True,
                                  "candidatePackagePassed": True, "candidateRaceAndCoverPassed": True, "vetPassed": True})


def build_probes(arms, scratch, out, go_env, cases):
    fixture = {}
    probe_names = {CASES[case][0] for case in cases}
    for name in sorted(probe_names - {"lifecycle"}):
        fixture[name] = scratch / f"{name}_test.go"
        fixture[name].write_bytes((SOURCE_DIR / f"{name}-warm_test.go.txt").read_bytes())
    binaries = {}
    for role in ("A", "H", "C", "D"):
        for name in sorted(probe_names):
            binary = scratch / f"{role}-{name}.test"
            target = PACKAGE if name == "lifecycle" else str(fixture[name])
            run("go", "test", "-p=2", "-trimpath", "-c", "-o", str(binary), target, cwd=arms[role],
                env=go_env, log=out / f"{role}-{name}-build.log")
            run("go", "version", "-m", str(binary), cwd=arms[role], env=go_env,
                log=out / f"{role}-{name}-buildinfo.txt")
            binaries[role, name] = str(binary)
    return binaries


def read_sample(raw, leaf, count):
    lines = raw.decode().removesuffix("\n").split("\n")
    rows = [line.split() for line in lines if line.startswith("Benchmark")]
    require(len(rows) == 1 and rows[0][:2] == [leaf, str(count)] and lines[-1] == "PASS", "incorrect benchmark sample")
    units = {rows[0][i + 1]: rows[0][i] for i in range(2, len(rows[0]), 2)}
    require(set(units) == {"ns/op", "B/op", "allocs/op"}, "invalid benchmark metrics")
    cpu = [line for line in lines if line.startswith("cpu:")]
    require(len(cpu) == 1 and cpu[0].startswith("cpu: "), "invalid benchmark CPU field")
    model = cpu[0][5:].rstrip(" \t")
    require(model, "empty benchmark CPU model")
    return model, {"time": float(units["ns/op"]), "bytes": int(units["B/op"]), "allocs": int(units["allocs/op"])}


def read_proc(relative):
    try:
        return (Path("/proc") / relative).read_text()
    except OSError:
        return None


def kernel_tcp_counters(raw):
    if raw is None:
        return None
    tables = [line.split()[1:] for line in raw.splitlines() if line.startswith("TcpExt:")]
    if len(tables) != 2 or len(tables[0]) != len(tables[1]):
        return None
    counters = ("ListenOverflows", "ListenDrops", "SyncookiesSent", "TCPReqQFullDrop",
                "TCPBacklogDrop", "TCPTimeouts", "TCPAbortOnTimeout")
    return {name: int(value) for name, value in zip(*tables) if name in counters and value.isdigit()}


def loopback_port_states(port):
    loopback = {"0100007F", "00000000000000000000000001000000", "0000000000000000FFFF00000100007F"}
    names = {"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1",
             "05": "FIN_WAIT2", "06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT",
             "09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING", "0C": "NEW_SYN_RECV"}
    endpoint = f"{port:04X}"
    capture = {}
    for family in ("tcp", "tcp6"):
        raw = read_proc(f"net/{family}")
        if raw is None:
            capture[family] = None
            continue
        local, peer = Counter(), Counter()
        for line in raw.splitlines()[1:]:
            cols = line.split()
            if len(cols) < 4:
                continue
            for field, states in ((cols[1], local), (cols[2], peer)):
                address, _, sample_port = field.partition(":")
                if sample_port == endpoint and address in loopback:
                    states[names.get(cols[3], cols[3])] += 1
        capture[family] = {"localStates": dict(local), "peerStates": dict(peer)}
    return capture


def socket_snapshot():
    raw = read_proc("net/sockstat")
    return {"monotonicNS": monotonic_ns(), "sockstat": raw.splitlines() if raw is not None else None,
            "tcpExt": kernel_tcp_counters(read_proc("net/netstat"))}


def record_socket_sample(directory, sample, role, before, proc):
    after = socket_snapshot()
    record = {"sample": sample, "role": role, "status": proc.returncode, "beforeProcess": before, "afterProcess": after}
    first, last = before["tcpExt"], after["tcpExt"]
    if first is not None and last is not None:
        record["tcpExtDelta"] = {name: last[name] - value for name, value in first.items() if name in last}
    if proc.returncode:
        match = re.search(rb"dial tcp (?:127\.0\.0\.1|\[::1\]):([0-9]+):", proc.stdout)
        if match and 0 < int(match[1]) <= 65535:
            record["loopbackDestinationPort"] = int(match[1])
            record["loopbackSocketStatesAfterExit"] = loopback_port_states(int(match[1]))
    with (directory / "socket-samples.jsonl").open("a") as stream:
        stream.write(json.dumps(record) + "\n")


def collect(arms, binaries, directory, go_env, case, expected_cpu, socket_trace=False):
    name, selector, leaf, count = CASES[case]
    directory.mkdir()
    results = []
    for group in range(1, 3):
        for number in range(1, 11):
            rotation = (number + group - 2) % len(PAIRS)
            for pair in PAIRS[rotation:] + PAIRS[:rotation]:
                order = (0, 1) if (number + group) % 2 == 0 else (1, 0)
                values = [None, None]
                for side in order:
                    role = pair[side]
                    log = directory / f"{group}-{number}-{pair}-{side}.raw"
                    before = socket_snapshot() if socket_trace else None
                    proc = run(binaries[role, name], "-test.run=^$", f"-test.bench={selector}", "-test.benchmem",
                               f"-test.benchtime={count}x", "-test.cpu=2", cwd=arms[role], env=go_env, log=log,
                               expected=None if socket_trace else 0)
                    if socket_trace:
                        record_socket_sample(directory, log.name, role, before, proc)
                        require(proc.returncode == 0, f"{log.name} ({role}) exited {proc.returncode}:\n"
                                + proc.stdout.decode(errors="replace"))
                    cpu, values[side] = read_sample(proc.stdout, leaf, count)
                    require(cpu == expected_cpu, f"sample CPU changed in {log.name}: {cpu!r}")
                results.append({"group": group, "pair": number, "arms": pair, "order": order, "values": values})
    write_json(directory, "samples.json", results)
    return results


def summarize(case, results):
    groups = {}
    for pair in PAIRS:
        blocks = []
        for group in range(1, 3):
            rows = [r for r in results if r["group"] == group and r["arms"] == pair]
            require(len(rows) == 10, f"incomplete group {case}/{pair}/{group}")
            block = {}
            for key in ("time", "bytes", "allocs"):
                items = [r["values"][1][key] - r["values"][0][key] for r in rows]
                block[key] = dict(minimum=min(items), median=median(items), maximum=max(items))
            blocks.append(block)
        groups[pair] = blocks
    control_allocs = all(block["allocs"]["minimum"] == block["allocs"]["maximum"] == 0
                         for pair in CONTROL_PAIRS for block in groups[pair])
    return dict(sameBinaryCountControlsStable=control_allocs, groups=groups)


def build_tools(source, scratch, out, go_env):
    tools = scratch / "tools"
    tools.mkdir()
    run("go", "build", "-p=2", "-trimpath", "-o", str(tools / "benchgate"), "./scripts/benchgate",
        cwd=source, env=go_env, log=out / "benchgate-build.log")
    run("go", "install", "-p=2", BENCHSTAT, cwd=source, env={**go_env, "GOBIN": str(tools)},
        log=out / "benchstat-build.log")
    for name in ("benchgate", "benchstat"):
        run("go", "version", "-m", str(tools / name), cwd=source, env=go_env, log=out / f"{name}-buildinfo.txt")
    return tools


def stat_input(case, directory, temporary, pair, block, side):
    # benchstat needs a package for the single-file probes. Leave the raw files intact.
    target = temporary / f"{pair}-{block}-{side}.txt"
    paths = [directory / f"{block}-{number}-{pair}-{side}.raw" for number in range(1, 11)]
    samples = [path.read_bytes() for path in paths]
    if case != "lifecycle":
        samples = [sample.replace(b"cpu: ", b"pkg: command-line-arguments\ncpu: ", 1) for sample in samples]
    target.write_bytes(b"".join(samples))
    return str(target)


def strict_gate(tools, directory, case, pair, direction, go_env):
    order = (0, 1) if direction == "forward" else (1, 0)
    csv_paths = []
    with TemporaryDirectory(dir=directory, prefix=".benchstat-") as temporary:
        temporary = Path(temporary)
        for group in (1, 2):
            base, head = (stat_input(case, directory, temporary, pair, group, side) for side in order)
            scan = subprocess.run([str(tools / "benchstat"), "-alpha", "0.01",
                                   "-filter", ".unit:(sec/op OR B/op OR allocs/op)", "-format", "csv",
                                   f"base={base}", f"head={head}"], cwd=directory, env=go_env, capture_output=True)
            name = f"{pair}-{direction}-{group}"
            path = directory / f"{name}.csv"
            path.write_bytes(scan.stdout)
            (directory / f"{name}.warnings").write_bytes(scan.stderr)
            require(scan.returncode == 0 and scan.stdout, f"benchstat failed for {case}/{name}")
            csv_paths.append(str(path))
    verdict = run(str(tools / "benchgate"), *csv_paths, cwd=directory, env=go_env, expected=None,
                  log=directory / f"{pair}-{direction}.gate")
    return {"pass": verdict.returncode == 0, "exit": verdict.returncode}


def strict_gates(tools, directory, case, go_env):
    gates = {}
    for pair in PAIRS:
        directions = ("forward", "reverse") if pair in CONTROL_PAIRS else ("forward",)
        for direction in directions:
            gates[f"{pair}-{direction}"] = strict_gate(tools, directory, case, pair, direction, go_env)
    return gates


def original_allocation_bounds(case, groups):
    # The original lifecycle qualification required every pair to stay below A.
    if case == "lifecycle" and not all(block[key]["maximum"] <= 0 for block in groups["AD"] for key in ("bytes", "allocs")):
        return False
    if case == "mixed":
        return (all(block["allocs"]["maximum"] < 0 for block in groups["CD"]) and
                all(block["allocs"]["maximum"] <= 0 for block in groups["AD"]))
    return all(block["allocs"]["maximum"] <= 0 for block in groups["CD"])


def host_profile(repo, out, hosted, go_env):
    data = json.loads(run("go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED",
                          cwd=repo, env=go_env, log=out / "go-env.json").stdout)
    expected = ("linux", "amd64") if hosted else ("darwin", "arm64")
    require((data["GOOS"], data["GOARCH"]) == expected and data["GOVERSION"] == GO_VERSION
            and data["CGO_ENABLED"] == "1", "incorrect Go platform or version")
    if hosted:
        require(data["GOAMD64"] == "v1", "incorrect Go Linux tuning level")
        host = run("lscpu", "-J", cwd=repo, env={**go_env, "LC_ALL": "C"}, log=out / "cpu.json").stdout
        cpu = next(row["data"] for row in json.loads(host)["lscpu"] if row["field"] == "Model name:")
    else:
        sysctl = run("sysctl", "-n", "machdep.cpu.brand_string", cwd=repo, env=go_env, expected=None)
        if sysctl.returncode == 0:
            cpu = sysctl.stdout.decode().strip()
            provider = "sysctl machdep.cpu.brand_string"
        else:
            raw = run("/usr/sbin/system_profiler", "-json", "SPHardwareDataType", cwd=repo, env=go_env).stdout
            chips = [item.get("chip_type") for item in json.loads(raw)["SPHardwareDataType"]]
            require(chips == ["Apple M4 Max"], "system_profiler CPU identity absent or differs")
            cpu = chips[0]
            provider = "system_profiler SPHardwareDataType.chip_type"
        require(cpu == "Apple M4 Max", f"original protocol requires Apple M4 Max, got {cpu!r}")
        write_json(out, "cpu.json", {"source": provider, "cpu": cpu})
    return cpu


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=SOURCE_DIR.parents[1])
    parser.add_argument("--out", type=Path, help="fresh output directory below the repository .tmp")
    parser.add_argument("--hosted", action="store_true", help="use the Linux diagnostic workflow")
    parser.add_argument("--linux-lifecycle-only", action="store_true", help="time the original Linux lifecycle fixture only")
    parser.add_argument("--checks-only", action="store_true", help="run red/green, race and vet before collecting allocation samples separately")
    parser.add_argument("--preflight", action="store_true", help="verify source and fixture identities without running Go")
    args = parser.parse_args()
    repo = args.repo.resolve()
    require(Path(git(repo, "rev-parse", "--show-toplevel")).resolve() == repo, "repo must be the Git project root")
    require(not args.linux_lifecycle_only or (args.hosted and not args.checks_only), "lifecycle-only requires the hosted Linux protocol")
    verify_inputs(repo, args.hosted and not args.preflight, args.linux_lifecycle_only)
    if args.preflight:
        print(json.dumps({"trees": TREES, "inputs": INPUTS, "cases": CASES}, indent=2))
        return
    require(args.hosted or args.out, "choose a fresh --out under the Git project .tmp")
    tmp = (repo / ".tmp").resolve()
    require(tmp.parent == repo, "project .tmp must stay inside the repository")
    directory_name = "pr205-linux-lifecycle-evidence" if args.linux_lifecycle_only else "pr205-http2-mixed-evidence"
    out = (args.out or (tmp / directory_name)).resolve()
    require(tmp in out.parents, "output must be inside the project .tmp")
    out.mkdir(parents=True)
    cases = ("lifecycle",) if args.linux_lifecycle_only else tuple(CASES)
    fixture = {"uncompressedInputSHA256": INPUTS, "cases": {case: CASES[case] for case in cases}}
    if args.linux_lifecycle_only:
        fixture["previousFailure"] = PREVIOUS_FAILURE
    write_json(out, "fixture.json", fixture)
    with TemporaryDirectory(dir=tmp, prefix="pr205-mixed-work-") as directory:
        scratch = Path(directory)
        go_env = {**os.environ, "GOTOOLCHAIN": "local", "GOWORK": "off", "GOFLAGS": "", "CGO_ENABLED": "1",
                  "GOCACHE": str(scratch / "cache"), "GOTMPDIR": str(scratch / "go-tmp")}
        (scratch / "go-tmp").mkdir()
        if args.hosted:
            go_env["GOAMD64"] = "v1"
        else:
            go_env["GOPROXY"] = "off"
        registered = []
        try:
            cpu = host_profile(repo, out, args.hosted, go_env)
            if args.linux_lifecycle_only:
                eligible = cpu in (HISTORICAL_LINUX_CPU, FAILED_LINUX_CPU)
                write_json(out, "route.json", {"cpu": cpu, "eligible": eligible,
                                               "historicalLinuxCPUMatches": cpu == HISTORICAL_LINUX_CPU})
                require(eligible, f"no lifecycle evidence on unrelated CPU {cpu!r}")
                limits = ("sys/net/ipv4/ip_local_port_range", "sys/net/ipv4/ip_local_reserved_ports",
                          "sys/net/ipv4/tcp_tw_reuse", "sys/net/ipv4/tcp_max_syn_backlog", "sys/net/core/somaxconn")
                write_json(out, "socket-environment.json", {name: read_proc(name) for name in limits})
            arms = setup_roles(repo, scratch, out, go_env, registered, args.linux_lifecycle_only)
            if not args.linux_lifecycle_only:
                validate_tests(arms, out, go_env)
            if args.checks_only:
                return
            binaries = build_probes(arms, scratch, out, go_env, cases)
            tools = build_tools(arms["H"], scratch, out, go_env)
            summaries = {}
            for case in cases:
                rows = collect(arms, binaries, out / case, go_env, case, cpu, args.linux_lifecycle_only)
                summaries[case] = summarize(case, rows)
                summaries[case]["gates"] = strict_gates(tools, out / case, case, go_env)
                summaries[case]["originalAllocationBoundsPassed"] = original_allocation_bounds(case, summaries[case]["groups"])
                write_json(out / case, "summary.json", summaries[case])
            write_json(out, "summary.json", {"nativeCPU": cpu, "historicalLinuxCPUMatches": cpu == HISTORICAL_LINUX_CPU,
                                            "platform": "linux/amd64" if args.hosted else "darwin/arm64", "cases": summaries})
            require(all(item["sameBinaryCountControlsStable"] and item["originalAllocationBoundsPassed"] and
                        all(gate["pass"] for gate in item["gates"].values())
                        for item in summaries.values()), "response header qualification is incomplete or detected a regression")
        finally:
            cleanup_failures = []
            for worktree in reversed(registered):
                cleaned = run("git", "worktree", "remove", "--force", str(worktree), cwd=repo, expected=None)
                if cleaned.returncode:
                    cleanup_failures.append(cleaned.stdout.decode(errors="replace"))
            require(not cleanup_failures, "could not unregister scratch worktrees: " + "\n".join(cleanup_failures))


if __name__ == "__main__":
    main()
