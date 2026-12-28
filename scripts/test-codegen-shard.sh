#!/usr/bin/env bash
exec python3 - "$@" <<'PY'
import json
import os
import re
import shlex
import subprocess
import sys

usage = "usage: test-codegen-shard.sh INDEX TOTAL [--complement] [--manifest PATH] [go test flags...]"
if len(sys.argv) < 3:
    sys.exit(usage)
try:
    index, total = map(int, sys.argv[1:3])
except ValueError:
    sys.exit(usage)
if not 0 <= index < total:
    sys.exit(usage)

flags = sys.argv[3:]
complement = False
manifest = None
while flags and flags[0] in {"--complement", "--manifest"}:
    option = flags.pop(0)
    if option == "--complement" and not complement:
        complement = True
    elif option == "--manifest" and manifest is None and flags and not flags[0].startswith("-"):
        manifest = flags.pop(0)
    else:
        sys.exit(usage)


def inventory_flags(flags):
    # An empty destination still enables coverage, without touching a profile.
    profile_flags = {"-coverprofile", "--coverprofile", "-test.coverprofile", "--test.coverprofile"}
    result = []
    remaining = iter(flags)
    for flag in remaining:
        name, equals, _ = flag.partition("=")
        if name not in profile_flags:
            result.append(flag)
        else:
            if not equals and next(remaining, None) is None:
                sys.exit("missing go test coverage profile path")
            result.append("-coverprofile=")
    if "-coverprofile=" in result:
        return result
    # Go also reads GOFLAGS from its per-user environment file.
    inherited = os.environ.get("GOFLAGS") or subprocess.check_output(["go", "env", "GOFLAGS"], text=True)
    if "coverprofile" in inherited and any(flag.partition("=")[0] in profile_flags for flag in shlex.split(inherited)):
        result.append("-coverprofile=")
    return result


package = "github.com/light-speak/luxo/pkg/codegen"
args = ["go", "test", "./pkg/codegen", "-timeout=95m"]
listing = subprocess.run(
    [*args, *inventory_flags(flags), "-count=1", "-list=^(Test|Fuzz|Example)"], stdout=subprocess.PIPE, text=True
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
inventory = sorted(names)
shard = inventory[index::total]
selected = [name for position, name in enumerate(inventory) if position % total != index] if complement else shard
if not shard or not selected:
    sys.exit("empty codegen test shard")

if manifest is not None:
    try:
        with open(manifest, "w", encoding="utf-8") as file:
            json.dump({"inventory": inventory, "selected": selected}, file, ensure_ascii=False)
            file.write("\n")
    except OSError as error:
        sys.exit(f"cannot write codegen test manifest: {error}")

pattern = "^(" + "|".join(shard) + ")$"
if complement:
    selection = ["-run=^(Test|Fuzz|Example)", "-skip=" + pattern]
else:
    selection = ["-run=" + pattern]
    if manifest is not None:
        selection.append("-skip=")
os.execvp(args[0], [*args, *flags, "-count=1", *selection])
PY
