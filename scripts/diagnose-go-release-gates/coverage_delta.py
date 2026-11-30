#!/usr/bin/env python3
"""Match Go statement coverage across unchanged source lines."""
import argparse
from collections import defaultdict
import json
from pathlib import Path
import re
import subprocess

PREFIX = "github.com/light-speak/luxo/"
BLOCK = re.compile(r"(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)")
HUNK = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")


def load_profile(path, packages):
    files = defaultdict(dict)
    seen = set()
    with path.open() as source:
        if source.readline().strip() != "mode: set":
            raise ValueError(f"{path} must be a Go statement set profile")
        for row in source:
            match = BLOCK.fullmatch(row.strip())
            if match is None:
                raise ValueError(f"invalid coverage row in {path}: {row!r}")
            name = match[1]
            package = name.rpartition("/")[0]
            if package not in packages:
                continue
            seen.add(package)
            span = tuple(int(item) for item in match.groups()[1:6])
            if span in files[name]:
                raise ValueError(f"duplicate coverage block in {path}: {row!r}")
            files[name][span] = int(match[7])
    if seen != packages:
        raise ValueError(f"{path} is missing profiles for {sorted(packages - seen)}")
    return files


def source_changes(base, name):
    path = name.removeprefix(PREFIX)
    diff = subprocess.check_output([
        "git", "diff", "--cached", "--no-ext-diff", "--no-textconv",
        "--no-renames", "--unified=0", base, "--", path,
    ], text=True)
    for line in diff.splitlines():
        match = HUNK.match(line)
        if match is not None:
            old_count, new_start, new_count = (int(match[index] or 1) for index in (2, 3, 4))
            yield old_count, new_start, new_count


def original_span(span, changes):
    start, start_col, end, end_col, statements = span
    offset = 0
    for old_count, new_start, new_count in changes:
        if new_count == 0:
            new_start += 1
        if end < new_start:
            break
        if start < new_start + new_count:
            return None
        offset += old_count - new_count
    return start + offset, start_col, end + offset, end_col, statements


def show_block(name, span):
    start, start_col, end, end_col, statements = span
    return {"path": name, "start": [start, start_col], "end": [end, end_col],
            "statements": statements}


def compare(base, before, after):
    report = {
        "beforeZeroBlocks": [show_block(name, span) for name in sorted(before)
                             for span, count in sorted(before[name].items()) if count == 0],
        "afterZeroBlocks": [],
    }
    for name in sorted(after):
        changes = list(source_changes(base, name))
        for span, count in sorted(after[name].items()):
            if count != 0:
                continue
            mapped = original_span(span, changes)
            prior = before.get(name, {}).get(mapped)
            entry = show_block(name, span)
            if span[-1] == 0:
                entry["classification"] = "zero-statements"
            elif prior == 0:
                entry.update(classification="unchanged-zero", baseline=show_block(name, mapped))
            elif prior is None:
                entry["classification"] = "new-or-changed-zero"
            else:
                entry.update(classification="previously-covered", baseline=show_block(name, mapped))
            report["afterZeroBlocks"].append(entry)
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True)
    parser.add_argument("--before", type=Path, required=True)
    parser.add_argument("--after", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("packages", nargs="+")
    args = parser.parse_args()
    packages = {PREFIX + package.removeprefix("./") for package in args.packages}
    before = load_profile(args.before, packages)
    after = load_profile(args.after, packages)
    report = compare(args.base, before, after)
    report.update(base=args.base, packages=sorted(packages))
    args.output.write_text(json.dumps(report, indent=2) + "\n")
    failures = [entry for entry in report["afterZeroBlocks"]
                if entry["classification"] in {"new-or-changed-zero", "previously-covered"}]
    print(f"{len(report['beforeZeroBlocks'])} baseline zero blocks, "
          f"{len(report['afterZeroBlocks'])} candidate zero blocks")
    if failures:
        print(json.dumps(failures, indent=2))
        raise SystemExit("coverage contains an uncovered new, changed, or previously covered block")


if __name__ == "__main__":
    main()
