"""Require the actual Linux coverage blocks exercised by the publication tests."""

from collections import Counter
import json
from pathlib import Path
import sys


PACKAGE = "github.com/light-speak/luxo/internal/filepublish"
TESTS = {
    "TestInspectOpenedTargetRejectsClosedHandle",
    "TestLinuxMetadataRejectsPathOnlyDescriptor",
    "TestLinuxRestoreRejectsInconsistentAccessSnapshot",
    "TestStagePreservesExplicitMode",
    "TestStageUsesSelectedCreateOperation",
    "TestResolveTargetReportsLinkRemovedAfterLstat",
    "TestResolveTargetRejectsLimitEvenIfOriginalBecomesResolvable",
    "TestLinuxACLReadFaults",
    "TestLinuxACLReadFaults/retry-budget",
    "TestLinuxACLReadFaults/fetch-error",
    "TestLinuxACLReadFaults/verification-read",
}
BLOCKS = {
    "access_linux.go": ("44.3,45.1", "61.4,61.12", "64.4,65.1", "68.2,68.25",
                        "94.3,95.1", "97.3,98.1", "110.3,111.1"),
    "filepublish.go": ("51.2,51.68", "51.70,51.95", "107.3,108.1",
                       "162.3,163.1", "192.4,193.1", "200.2,200.98"),
}


def test_events(report):
    events = [json.loads(row) for row in (report / "publication.jsonl").read_bytes().splitlines()]
    if any(event.get("Action") == "fail" for event in events):
        raise RuntimeError("Linux publication tests failed")
    passed = Counter(event["Test"] for event in events
                     if event.get("Package") == PACKAGE and event.get("Action") == "pass"
                     and "Test" in event)
    missing = {name: passed[name] for name in TESTS if passed[name] != 1}
    if missing:
        raise RuntimeError(f"required cases without exactly one pass event: {missing}")
    return sorted(TESTS)


def coverage_blocks(report):
    header, *rows = (report / "publication.cover").read_text().splitlines()
    if header != "mode: atomic":
        raise RuntimeError(f"wrong native coverage mode: {header}")
    blocks = {}
    for row in rows:
        position, _count, hits = row.split()
        if position in blocks:
            raise RuntimeError(f"duplicate coverage block: {position}")
        blocks[position] = int(hits)
    required = {f"{PACKAGE}/{name}:{span}" for name, positions in BLOCKS.items() for span in positions}
    missing = sorted(block for block in required if blocks.get(block, 0) <= 0)
    if missing:
        raise RuntimeError(f"native Linux error path still uncovered: {missing}")
    if blocks[f"{PACKAGE}/access_linux.go:61.4,61.12"] < 3:
        raise RuntimeError("ACL read did not exercise the full retry budget")
    return {block: blocks[block] for block in sorted(required)}


def verify(report):
    return {"tests": test_events(report), "hits": coverage_blocks(report)}


if __name__ == "__main__":
    folder = Path(sys.argv[1])
    output = verify(folder)
    (folder / "error-paths.json").write_text(json.dumps(output, indent=2) + "\n")
