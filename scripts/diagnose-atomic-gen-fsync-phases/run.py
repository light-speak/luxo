#!/usr/bin/env python3
"""Observe native File.Sync phases in the pinned, successful CLI workloads."""

from contextlib import ExitStack
from gzip import compress, decompress
from hashlib import sha256
from io import BytesIO
import json
import math
import os
from pathlib import Path
import runpy
import statistics
import subprocess
import sys
from tempfile import TemporaryDirectory
from time import monotonic_ns
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp" / "atomic-gen-fsync-phases"
BINDING = json.loads((HERE / "binding.json").read_text())
SUITES = {"gen": ("BenchmarkCLIGenerationPublicationAudit", "replace"),
          "compose": ("BenchmarkCLIComposePublicationAudit", "repeat")}
ITERATIONS = 3
EVENT_PREFIX = "LUXO_FSYNC "
UNITS = ("ns/op", "B/op", "allocs/op")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(raw):
    return sha256(raw).hexdigest()


def output(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True).strip()


def git(*args, cwd=ROOT):
    return output("git", "--no-replace-objects", *args, cwd=cwd)


def save(path, data):
    path.write_text(json.dumps(data, indent=2) + "\n")


def verify_inputs():
    for name, checksum in BINDING["inputsSHA256"].items():
        require(digest((ROOT / name).read_bytes()) == checksum, f"input drift: {name}")


def verify_event():
    identity = {
        "repository": os.environ["GITHUB_REPOSITORY"], "ref": os.environ["GITHUB_REF"],
        "event": os.environ["GITHUB_EVENT_NAME"], "head": os.environ["GITHUB_SHA"],
        "run": int(os.environ["GITHUB_RUN_ID"]), "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"]),
    }
    require({name: identity[name] for name in ("repository", "ref", "event")} == BINDING["event"], "wrong diagnostic event")
    require(identity["run"] > 0 and identity["attempt"] > 0 and
            git("rev-parse", "HEAD") == identity["head"], "wrong diagnostic checkout")
    parents = [line for line in git("cat-file", "-p", "HEAD").splitlines() if line.startswith("parent ")]
    require(parents == ["parent " + BINDING["parent"]], "wrong diagnostic parent")
    verify_inputs()
    return identity


def expected_cases(suite):
    name, repeat = SUITES[suite]
    return {f"{name}/{phase}/{count}" for phase in ("first", repeat) for count in (1, 8)}


def calibration_name(kind, callers, private):
    names = {frame.rpartition(".")[2] for frame in callers}
    if kind == "detach":
        require("detachGenerationTransaction" in names, "unexpected detach stack")
        return "detach"
    if kind == "new-file-or-owner":
        return "journal-owner-file" if "writeGenerationOwner" in names else "new-file-stage"
    if kind == "stage-file":
        if "installGenerationRecord" in names:
            for marker, phase in (("stageGenerationPlan", "journal-plan-file"),
                                  ("stageNewGenerationFiles", "journal-prepared-file"),
                                  ("commitGenerationPublication", "journal-commit-file")):
                if marker in names:
                    return phase
            require(False, f"unclassified journal file sync: {callers}")
        for marker, phase in (("publishGenerationGuard", "guard-file"),
                              ("planGenerationDirectories", "parent-witness-file")):
            if marker in names:
                return phase
        return "replacement-file-stage"
    require(kind == "directory", f"unexpected sync kind {kind}")
    if "pruneGenerationTransaction" in names:
        require(private, "cleanup confirmation did not use the private root")
        return "journal-cleanup-directory"
    if "finishCommittedGeneration" in names and private:
        return "journal-commit-directory"
    if "applyGenerationPublication" in names:
        return "parent-publish-directory"
    if "stageGenerationPlan" in names:
        return "journal-plan-directory" if private else "project-journal-entry-directory"
    if "prepareGenerationTransaction" in names:
        return "journal-owner-directory"
    if "stageNewGenerationBatch" in names:
        return "journal-stage-anchor-directory"
    if "stageNewGenerationFiles" in names:
        return "journal-prepared-directory" if private else "parent-prepare-directory"
    if "finishCommittedGenerationNames" in names:
        return "parent-cleanup-directory"
    require(False, f"unclassified directory sync: {callers}")


def observation_sample(row, mode):
    require(row["observedWallNs"] > 0 and row["timed"] == (mode == "timed"), "wrong observation window")
    calibrations = row["clockPairNs"]
    # Consecutive reads can fall in the same monotonic clock tick.
    require(len(calibrations) == 16 and all(type(x) is int and x >= 0 for x in calibrations), "clock bracket drift")
    phases, sequence = {}, []
    for call in row["observations"]:
        require(call["failed"] is False and call["callers"], "missing stack or unsuccessful sync in a success leaf")
        name = calibration_name(call["kind"], call["callers"], call["privateDirectory"])
        fsync, observer = call["fileSyncNs"], call["observerNs"]
        require(type(fsync) is int and type(observer) is int and
                ((fsync > 0 and observer >= 0) if mode == "timed" else fsync == observer == 0), "wrong timer calibration mode")
        counter = phases.setdefault(name, {"calls": 0, "fileSyncNs": 0, "observerNs": 0})
        counter["calls"] += 1
        counter["fileSyncNs"] += fsync
        counter["observerNs"] += observer
        sequence.append(name)
    inclusive = sum(item["fileSyncNs"] + item["observerNs"] for item in phases.values())
    require(inclusive <= row["observedWallNs"], "non-disjoint observed intervals")
    return {"cliCallWallNs": row["observedWallNs"], "clockPairMedianNs": statistics.median(calibrations),
            "phases": phases, "phaseOrder": sequence}


def parse_output(raw, suite, cpu_model, mode):
    lines = raw.splitlines()
    cases = expected_cases(suite)
    require(all(x in lines for x in ("goos: linux", "goarch: amd64", "pkg: github.com/light-speak/luxo/cmd/luxo",
                                     f"cpu: {cpu_model}", "PASS")), "incorrect process header")
    metrics, observations = {}, {name: [] for name in cases}
    for line in lines:
        if line.startswith(EVENT_PREFIX):
            require(mode != "stock", "stock binary emitted instrumentation")
            row = json.loads(line[len(EVENT_PREFIX):])
            name = row["leaf"]
            require(name in cases, "observed a leaf outside the original success set")
            observations[name].append(observation_sample(row, mode))
        elif line.startswith("Benchmark"):
            fields = line.split()
            name = fields[0].removesuffix("-1")
            require(name in cases and name not in metrics and len(fields) == 8 and fields[1] == str(ITERATIONS) and
                    tuple(fields[3::2]) == UNITS, "wrong benchmark inventory or iteration protocol")
            values = dict(zip(UNITS, map(float, fields[2::2])))
            require(all(math.isfinite(x) and x >= 0 for x in values.values()) and values["ns/op"] > 0, "invalid metric")
            metrics[name] = values
    require(set(metrics) == cases and all(len(rows) == (0 if mode == "stock" else ITERATIONS)
            for rows in observations.values()), "incomplete benchmark or operation observations")
    return {"metrics": metrics, "operations": observations}


def replace_once(data, old, new):
    require(data.count(old) == 1, f"instrumentation anchor changed: {old!r}")
    return data.replace(old, new)


def overlay_contents(read, role, probe):
    overlays = {"internal/filepublish/zz_diagnostic_fsync.go": probe}
    publisher = "internal/filepublish/filepublish.go"
    overlays[publisher] = replace_once(read(publisher), b"err = file.Sync()", b'err = GenerationFsyncProbe(file, "stage-file")')
    if role == "C":
        publish = "cmd/luxo/gen_publish.go"
        code = replace_once(read(publish), b"return file.Sync()", b'return filepublish.GenerationFsyncProbe(file, "new-file-or-owner")')
        overlays[publish] = replace_once(code, b"directory.Sync(), directory.Close()",
                                         b'filepublish.GenerationFsyncProbe(directory, "directory"), directory.Close()')
        transaction = "cmd/luxo/gen_transaction.go"
        overlays[transaction] = replace_once(read(transaction), b"detachGenerationTransaction(root, transaction, (*os.File).Sync)",
            b'detachGenerationTransaction(root, transaction, func(file *os.File) error {\n\t\treturn filepublish.GenerationFsyncProbe(file, "detach")\n\t})')
    for suite, operation in (("gen", b"runGen(nil, nil)"), ("compose", b"run()")):
        target = f"cmd/luxo/incremental_{suite}_bench_test.go"
        fixture = replace_once(read(target), b'\t"testing"\n', b'\t"testing"\n\n\t"github.com/light-speak/luxo/internal/filepublish"\n')
        overlays[target] = replace_once(fixture, b"\tfor b.Loop() {\n\t\terr := " + operation + b"\n\t\tb.StopTimer()\n",
            b"\tfor b.Loop() {\n\t\tstarted := filepublish.GenerationFsyncBegin()\n\t\terr := " + operation +
            b"\n\t\twall := filepublish.GenerationFsyncEnd(started)\n\t\tb.StopTimer()\n"
            b"\t\tif reportErr := filepublish.GenerationFsyncReport(b.Name(), wall); reportErr != nil {\n\t\t\tb.Fatal(reportErr)\n\t\t}\n")
    return overlays


def cpu_info(cpu):
    blocks = Path("/proc/cpuinfo").read_text().strip().split("\n\n")
    for block in blocks:
        fields = {line.split(":", 1)[0].strip(): line.split(":", 1)[1].strip() for line in block.splitlines() if ":" in line}
        if fields.get("processor") == str(cpu):
            return fields["model name"]
    raise ValueError("selected affinity CPU missing from /proc/cpuinfo")


def boot_id():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def route(event):
    cpu = min(os.sched_getaffinity(0))
    model = cpu_info(cpu)
    mount, = json.loads(output("findmnt", "-J", "-T", OUT, "-o", "TARGET,SOURCE,FSTYPE,MAJ:MIN"))["filesystems"]
    mount["device"] = OUT.stat().st_dev
    required = BINDING["hardware"]
    matched = model == required["cpu"] and all(mount[k] == v for k, v in required["mount"].items())
    return {**event, "slot": int(os.environ["ATOMIC_FSYNC_SLOT"]), "cpu": cpu, "cpuModel": model, "mount": mount,
            "boot": boot_id(), "matched": matched, "uname": output("uname", "-a")}


def prepare(resources, work, old, engine):
    main = BINDING["sources"]["A"]
    git("fetch", "--depth=1", "--no-tags", "origin", main["commit"])
    require(git("rev-parse", "FETCH_HEAD") == main["commit"] and git("rev-parse", "FETCH_HEAD^{tree}") == main["tree"],
            "wrong exact main snapshot")
    sources, binaries, build_meta = {}, {}, {}
    tools = work / "build"
    tools.mkdir()
    patch = HERE / "fd-safe.patch.gz"
    raw = decompress(patch.read_bytes())
    require(digest(raw) == BINDING["candidatePatchSHA256"], "candidate patch digest changed")
    patch = work / "candidate.patch"
    patch.write_bytes(raw)
    product_fixture_dir = ROOT / "scripts" / "diagnose-atomic-gen-incremental-linux-cost"
    fixtures = {name: BINDING["inputsSHA256"][str((product_fixture_dir / name).relative_to(ROOT))]
                for name in ("gen-bench.go.txt", "compose-bench.go.txt")}
    probe = (HERE / "probe.go.txt").read_bytes()
    for role, spec in BINDING["sources"].items():
        src = resources.enter_context(engine["checkout"](work / role, main["commit"]))
        sources[role] = src
        if role == "C":
            git("apply", "--index", "--whitespace=error-all", patch, cwd=src)
        require(git("write-tree", cwd=src) == spec["tree"] and
                git("diff", "--cached", "--no-renames", "--name-only", cwd=src).splitlines() == spec["paths"],
                f"wrong product tree: {role}")
        start = monotonic_ns()
        binaries[(role, "stock")] = old["compile_cli"](src, f"{role}-stock", tools, {"inputsSHA256": fixtures}, "gen")
        stock_build_ns = monotonic_ns() - start
        overlays = overlay_contents(lambda name: (src / name).read_bytes(), role, probe)
        verified = {name: digest((src / name).read_bytes()) if (src / name).exists() else None for name in overlays}
        require(verified == spec["overlayInputs"], f"wrong pre-overlay identity {role}")
        overlay_digests = {name: digest(data) for name, data in overlays.items()}
        require(overlay_digests == spec["overlayOutputs"], f"wrong instrumented source identity {role}")
        replacements = {}
        for i, (name, data) in enumerate(overlays.items()):
            modified = tools / f"{role}-{i}.go"
            modified.write_bytes(data)
            replacements[str(src / name)] = str(modified)
        overlay_path = tools / f"{role}-overlay.json"
        save(overlay_path, {"Replace": replacements})
        binary = tools / f"{role}-observed"
        env = {**os.environ, "GOWORK": str(tools / f"{role}-stock.work")}
        start = monotonic_ns()
        output("go", "test", "-mod=readonly", "-c", "-p=1", "-trimpath", "-overlay", str(overlay_path), "-o", str(binary), ".",
               cwd=src / "cmd/luxo", env=env)
        binaries[(role, "observed")] = binary
        build_meta[role] = {"stockBuildAndModuleCheckNs": stock_build_ns, "instrumentedBuildNs": monotonic_ns() - start,
                            "overlayOriginalSHA256": verified, "overlaySHA256": overlay_digests}
        require(git("write-tree", cwd=src) == spec["tree"], "compile altered the product index")
    return sources, binaries, build_meta


def launch(suite, role, mode, sources, binaries, disk, host, raw_path):
    name, repeat = SUITES[suite]
    selector = f"^{name}$/^(first|{repeat})$/^(1|8)$"
    env = {**os.environ, "TMPDIR": str(disk), "ATOMIC_FSYNC_PROBE_MODE": mode}
    phase_binary = "stock" if mode == "stock" else "observed"
    start = monotonic_ns()
    result = subprocess.run(["taskset", "-c", str(host["cpu"]), binaries[(role, phase_binary)], "-test.run=^$",
        f"-test.bench={selector}", f"-test.benchtime={ITERATIONS}x", "-test.count=1", "-test.cpu=1", "-test.benchmem"],
        cwd=sources[role] / "cmd/luxo", env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    process_ns = monotonic_ns() - start
    raw = result.stdout + b"\n" + result.stderr
    raw_path.write_bytes(compress(raw, mtime=0))
    require(result.returncode == 0, f"fixture failed: {raw_path.name}")
    parsed = parse_output(raw.decode(), suite, host["cpuModel"], mode)
    return {"role": role, "mode": mode, "rawFile": raw_path.name, "rawSHA256": digest(raw),
            "wholeProcessNs": process_ns, **parsed}


def scheduled_groups():
    paired = {"AA": (("A", "timed"), ("A", "timed")), "CC": (("C", "timed"), ("C", "timed")),
              "AC": (("A", "timed"), ("C", "timed"))}
    calibration = {"A-stock-count": (("A", "stock"), ("A", "count")),
                   "C-stock-count": (("C", "stock"), ("C", "count")),
                   "A-count-timed": (("A", "count"), ("A", "timed")),
                   "C-count-timed": (("C", "count"), ("C", "timed"))}
    for name, comparisons, pairs in (("primary", paired, 10), ("confirmation", paired, 10), ("calibration", calibration, 4)):
        kinds = list(comparisons)
        for i in range(pairs):
            shift = (i + (name == "confirmation")) % len(kinds)
            for kind in kinds[shift:] + kinds[:shift]:
                order = (0, 1) if (i + (name == "confirmation")) % 2 == 0 else (1, 0)
                yield name, kind, i + 1, order, comparisons[kind]


def summarize_groups(records):
    grouped = {}
    for row in records:
        key = (row["suite"], row["group"], row["comparison"])
        grouped.setdefault(key, []).append(row)
    within_host = []
    for (suite, group, comparison), rows in grouped.items():
        leaves = {}
        for leaf in sorted(expected_cases(suite)):
            metrics = {}
            for unit in UNITS:
                left, right = ([row["arms"][i]["metrics"][leaf][unit] for row in rows] for i in (0, 1))
                signed = [b-a for a, b in zip(left, right)]
                metrics[unit] = {"leftMedian": statistics.median(left), "rightMedian": statistics.median(right),
                                 "pairedDeltaMedian": statistics.median(signed),
                                 "pairedDeltaRange": [min(signed), max(signed)]}
            leaves[leaf] = metrics
        within_host.append({"suite": suite, "group": group, "comparison": comparison, "pairs": len(rows), "leaves": leaves})
    return within_host


def check_candidate_order(op, leaf):
    ordered = ("journal-owner-file", "journal-owner-directory", "journal-plan-file", "journal-plan-directory",
               "project-journal-entry-directory", "journal-prepared-file", "journal-prepared-directory",
               "parent-publish-directory", "journal-commit-file", "journal-commit-directory", "journal-cleanup-directory", "detach")
    sequence = op["phaseOrder"]
    require(all(name in sequence for name in ordered), f"candidate barrier was not observed: {leaf} {sequence}")
    positions = [sequence.index(name) for name in ordered]
    require(positions == sorted(positions) and sequence[-3:] == ["journal-cleanup-directory", "journal-cleanup-directory", "detach"],
            f"unexpected successful publication order: {leaf} {sequence}")


def qualified_record(host, binaries, build_meta, records):
    for role in BINDING["sources"]:
        for suite in SUITES:
            for leaf in expected_cases(suite):
                ops = [op for row in records if row["suite"] == suite for arm in row["arms"] if arm["role"] == role
                       for op in arm["operations"][leaf]]
                counts = {tuple(sorted((phase, data["calls"]) for phase, data in op["phases"].items())) for op in ops}
                require(len(counts) == 1, f"file sync counts varied within {role}/{leaf}: {counts}")
                observed = dict(next(iter(counts)))
                if role == "A":
                    require(observed == ({"replacement-file-stage": 1} if suite == "gen" else {}),
                            f"baseline sync call census drifted: {leaf} {observed}")
                else:
                    mandatory = {"journal-plan-file": 1, "journal-prepared-file": 1, "journal-commit-file": 1,
                                "journal-owner-file": 1, "journal-cleanup-directory": 2, "detach": 1}
                    require(all(observed.get(key) == expected for key, expected in mandatory.items()),
                            f"candidate success boundaries not fully observed: {leaf} {observed}")
                    for op in ops:
                        check_candidate_order(op, leaf)
    return {"route": host, "sourceTrees": {role: spec["tree"] for role, spec in BINDING["sources"].items()},
            "binarySHA256": binaries, "builds": build_meta, "pairCount": len(records),
            "diagnosticOnly": True, "changesFormalGate": False, "newBudgetAccepted": False,
            "perOperationFsync": "Go File.Sync inclusive wall; observer clock and stack cost recorded separately"}


def measure():
    event = verify_event()
    shared = runpy.run_path(str(ROOT / "scripts" / "diagnose-atomic-save-linux-cost" / "run.py"))
    host = route(event)
    save(OUT / "status" / "route.json", host)
    if not host["matched"]:
        return
    old = runpy.run_path(str(ROOT / "scripts" / "diagnose-atomic-gen-incremental-linux-cost" / "run.py"))
    require(json.loads(output("go", "env", "-json", *BINDING["go"])) == BINDING["go"] and
            os.environ["GOMAXPROCS"] == "1" and os.environ["GOWORK"] == "off" and not os.getenv("GOFLAGS"), "wrong Go runtime")
    with TemporaryDirectory(prefix="atomic-gen-fsync-", dir=ROOT / ".tmp") as path, ExitStack() as resources:
        work = Path(path)
        sources, binaries, builds = prepare(resources, work, old, shared)
        disk = work / "disk"
        disk.mkdir()
        for src in sources.values():
            (src / ".tmp").mkdir(exist_ok=True)
        require(all(shared["mount_identity"](p) == host["mount"] for p in (disk, work, *sources.values(),
                    *(src / ".tmp" for src in sources.values()))), "fixture mount differs")
        digests = {f"{role}-{mode}": digest(binary.read_bytes()) for (role, mode), binary in binaries.items()}
        require(len(set(digests.values())) == len(digests), "stock and instrumented arm digest collision")
        observations = []
        for suite in SUITES:
            for group, kind, pair, order, arms in scheduled_groups():
                rows = [None, None]
                for arm in order:
                    role, mode = arms[arm]
                    require(boot_id() == host["boot"] and cpu_info(host["cpu"]) == host["cpuModel"] and
                            shared["mount_identity"](sources[role] / ".tmp") == host["mount"], "host changed during capture")
                    raw_path = OUT / "raw" / f"{suite}-{group}-{kind}-{pair:02d}-{arm}.log.gz"
                    rows[arm] = launch(suite, role, mode, sources, binaries, disk, host, raw_path)
                observations.append({"suite": suite, "group": group, "comparison": kind, "pair": pair, "order": order, "arms": rows})
        require(digests == {f"{role}-{mode}": digest(binary.read_bytes()) for (role, mode), binary in binaries.items()},
                "measured binary changed during capture")
        summary = qualified_record(host, digests, builds, observations)
        require(summary["pairCount"] == 152, "incomplete frozen schedule")
        save(OUT / "raw" / "observations.json", observations)
        save(OUT / "raw" / "paired-group-metrics.json", summarize_groups(observations))
        summary["rawManifestSHA256"] = {name: digest((OUT / "raw" / name).read_bytes())
                                        for name in ("observations.json", "paired-group-metrics.json")}
        save(OUT / "status" / "result.json", summary)


def qualify():
    event = verify_event()
    api = "repos/" + event["repository"] + "/actions"
    inventory = json.loads(output("gh", "api", f"{api}/runs/{event['run']}/artifacts?per_page=100"))["artifacts"]
    witnesses = []
    for slot in BINDING["slots"]:
        suffix = f"{event['run']}-{event['attempt']}-slot-{slot}"
        item, = [a for a in inventory if a["name"] == "gen-fsync-phases-status-" + suffix and not a["expired"]]
        identity = item["workflow_run"]
        require((identity["id"], identity["head_sha"], identity["repository_id"]) ==
                (event["run"], event["head"], BINDING["repositoryID"]), "wrong artifact workflow")
        raw = subprocess.check_output(["gh", "api", f"{api}/artifacts/{item['id']}/zip"], cwd=ROOT)
        require(item["digest"] == "sha256:" + digest(raw) and item["size_in_bytes"] == len(raw), "wrong status artifact digest")
        with ZipFile(BytesIO(raw)) as archive:
            require(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), "invalid status ZIP")
            host = json.loads(archive.read("route.json"))
            require(all(host[k] == v for k, v in event.items()) and host["slot"] == slot, "wrong route identity")
            matched = host["cpuModel"] == BINDING["hardware"]["cpu"] and all(host["mount"][key] == value
                      for key, value in BINDING["hardware"]["mount"].items())
            require(host["matched"] is matched, "route misclassified")
            record = {"route": host, "routeArtifact": item["id"], "routeArtifactDigest": item["digest"]}
            if matched:
                res = json.loads(archive.read("result.json"))
                a, = [m for m in inventory if m["name"] == "gen-fsync-phases-raw-" + suffix and not m["expired"]]
                require(a["workflow_run"] == identity and res["pairCount"] == 152 and res["route"] == host and
                        res["diagnosticOnly"] is True and res["changesFormalGate"] is False and res["newBudgetAccepted"] is False,
                        "incomplete or wrong native result")
                require(res["sourceTrees"] == {role: arm["tree"] for role, arm in BINDING["sources"].items()}, "wrong measured trees")
                record |= {"result": res, "rawArtifact": a["id"], "rawDigest": a["digest"]}
            else:
                require(archive.namelist() == ["route.json"], "an unmatched route claims samples")
            witnesses.append(record)
    require(len({w["route"]["boot"] for w in witnesses}) == len(witnesses), "repeated runner boot")
    qualified = any(w["route"]["matched"] for w in witnesses)
    save(OUT / "summary.json", {"event": event, "witnesses": witnesses, "observed": qualified, "acceptance": False})
    require(qualified, "no matched Intel 6975P-C with the fixed disk mount; no measurements made")


if __name__ == "__main__":
    (OUT / "status").mkdir(parents=True)
    (OUT / "raw").mkdir()
    try:
        if sys.argv[1:] == ["--qualify"]:
            qualify()
        else:
            require(sys.argv[1:] == [], "unknown diagnostic arguments")
            measure()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise
