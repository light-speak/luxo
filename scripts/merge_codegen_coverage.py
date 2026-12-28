"""Verify the complementary codegen shards and append each coverage block once."""

import json
from pathlib import Path
import re
import sys


def read_file(path):
    if not path.is_file() or path.is_symlink():
        sys.exit(f"invalid coverage input: {path}")
    return path.read_text(encoding="utf-8")


def verify_partition(left, right):
    a, b = (json.loads(read_file(folder / "codegen-manifest.json")) for folder in (left, right))
    inventory = a["inventory"]
    names = (inventory, a["selected"], b["selected"])
    for group in names:
        if not isinstance(group, list) or not group or not all(isinstance(name, str) and name for name in group):
            sys.exit("invalid codegen test list")
    if (inventory != b["inventory"] or len(set(inventory)) != len(inventory)
            or sorted(a["selected"] + b["selected"]) != inventory):
        sys.exit("codegen shards must cover the same inventory exactly once")


def blocks(folder):
    profile = read_file(folder / "codegen-coverage.out").splitlines()
    if len(profile) < 2 or profile[0] != "mode: set":
        sys.exit(f"expected nonempty set coverage in {folder}")
    result = {}
    for line in profile[1:]:
        match = re.fullmatch(r"(.+\.go:\d+\.\d+,\d+\.\d+ \d+) ([01])", line)
        if not match or match[1] in result:
            sys.exit(f"invalid or duplicate coverage block in {folder}: {line}")
        result[match[1]] = match[2]
    return result


def merge(left, right):
    verify_partition(left, right)
    a, b = blocks(left), blocks(right)
    if a.keys() != b.keys():
        sys.exit("codegen shards have different coverage blocks")
    with Path("coverage.out").open("a+", encoding="utf-8") as output:
        output.seek(0)
        if output.readline() != "mode: set\n":
            sys.exit("expected set coverage from core tests")
        for block, hit in a.items():
            output.write(f"{block} {max(hit, b[block])}\n")


if __name__ == "__main__":
    merge(Path(sys.argv[1]), Path(sys.argv[2]))
