"""Reject missing physical project-identity coverage before timing."""

from hashlib import sha256
import json
from pathlib import Path
import re
import sys

HERE = Path(__file__).resolve().parent
PACKAGE = "github.com/light-speak/luxo/cmd/luxo"


def run(manifest, evidence):
    binding = manifest["nativeProjectIdentityCoverage"]
    assert sha256(Path(__file__).read_bytes()).hexdigest() == binding["runnerSHA256"]
    assert binding["candidateTree"] == manifest["nativeFunctionalMode"]["candidateTree"]
    assert all(manifest["nativeInventoryCoverage"]["sourceBlobs"][file] == oid
               for file, oid in binding["sourceBlobs"].items())
    native = json.loads((evidence / "source.json").read_bytes())
    assert native["product"]["defaultCandidateTree"] == binding["candidateTree"]
    assert native["nativeProjectIdentityCoverage"] == binding
    logs = (evidence / "native-inventory.jsonl").read_text().splitlines()
    events = [json.loads(row) for row in logs if row.startswith("{")]
    assert events and all(row["Package"] == PACKAGE and row["Action"] not in {"fail", "skip"} for row in events)
    passed = {row["Test"] for row in events if row["Action"] == "pass" and "Test" in row}
    assert set(binding["requiredTestEvents"]) <= passed
    wanted = set(binding["sourceBlobs"])
    physical = {name: [] for name in wanted}
    lines = (evidence / "native-inventory.cover").read_text().splitlines()
    assert lines and lines[0] == "mode: set"
    pattern = re.compile(r"(.+\.go):(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)")
    for full in lines[1:]:
        match = pattern.fullmatch(full)
        assert match, full
        path, first, last, statements, hits = match.groups()
        name = path.removeprefix(PACKAGE + "/")
        if name in wanted and int(statements):
            physical[name].append((int(first), int(last), int(statements), int(hits), full))
    qualified = True
    report = {"candidateTree": binding["candidateTree"], "testEventsPassed": binding["requiredTestEvents"],
              "sourceBlobs": binding["sourceBlobs"], "scopes": {}, "physicalBlockDenominatorRetained": True,
              "separateInstrumentedBinary": True, "formalPerformanceAcceptance": False}
    for name, scope in binding["sections"].items():
        first, last = scope["lineRange"]
        rows = [row for row in physical[scope["file"]] if first <= row[0] and row[1] <= last]
        assert rows and len(rows) == len({row[4] for row in rows}), name
        for anchor in scope["expectedCoverageLines"]:
            assert any(row[0] <= anchor <= row[1] for row in rows), (name, anchor)
        zero = [row[4] for row in rows if not row[3]]
        report["scopes"][name] = {"blocks": [row[4] for row in rows], "uncoveredBlocks": zero,
                                  "statements": sum(row[2] for row in rows),
                                  "coveredStatements": sum(row[2] for row in rows if row[3])}
        qualified &= not zero
    report["projectIdentityCoverageComplete"] = qualified
    (evidence / "native-project-identity-coverage.json").write_text(json.dumps(report, indent=2) + "\n")
    for scope, detail in report["scopes"].items():
        print(f'{scope}: {detail["coveredStatements"]}/{detail["statements"]} statements')
        for row in detail["uncoveredBlocks"]:
            print(f"Uncovered {row}")
    return 0 if qualified else 1


if __name__ == "__main__":
    manifest = json.loads((HERE / "binding.json").read_bytes())
    raise SystemExit(run(manifest, Path(sys.argv[1])))
