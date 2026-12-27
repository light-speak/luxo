#!/usr/bin/env bash
exec python3 - "$@" <<'PY'
import os
import re
import subprocess
import sys

usage = "usage: test-codegen-shard.sh INDEX TOTAL [go test flags...]"
if len(sys.argv) < 3:
    sys.exit(usage)
try:
    index, total = map(int, sys.argv[1:3])
except ValueError:
    sys.exit(usage)
if not 0 <= index < total:
    sys.exit(usage)

package = "github.com/light-speak/luxo/pkg/codegen"
args = ["go", "test", "./pkg/codegen", "-timeout=95m", *sys.argv[3:], "-count=1"]
listing = subprocess.run(
    [*args, "-list=^(Test|Fuzz|Example)"], stdout=subprocess.PIPE, text=True
)
if listing.returncode:
    sys.stderr.write(listing.stdout)
    sys.exit(listing.returncode if listing.returncode > 0 else 128 - listing.returncode)

lines = listing.stdout.splitlines()
if not lines or lines[-1].split()[:2] != ["ok", package]:
    sys.exit("missing codegen package result in test inventory")
names = lines[:-1]
if len(set(names)) != len(names) or any(
    not re.fullmatch(r"(?:Test|Fuzz|Example)\w*", name) for name in names
):
    sys.exit("invalid codegen test inventory")
selected = sorted(names)[index::total]
if not selected:
    sys.exit("empty codegen test shard")

pattern = "^(" + "|".join(selected) + ")$"
os.execvp(args[0], [*args, "-run=" + pattern])
PY
