"""Run the independent, instrumented CLI phase witness on its hosted Go toolchain."""

from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys

PREPARE = runpy.run_path(str(Path(__file__).with_name("prepare-publication-phases.py")))["prepare"]
MODULE = "github.com/light-speak/luxo"
HEADERS = {
    "BenchmarkCLIGenerationPublicationAudit": ("first", "replace"),
    "BenchmarkCLIComposePublicationAudit": ("first", "repeat"),
}


def run(root, canonical, result):
    if ".tmp" not in result.parts or result.exists():
        raise ValueError("phase evidence must use its own new scratch directory")
    toolchain = {"GOVERSION": "go1.27.4", "GOHOSTOS": "linux", "GOHOSTARCH": "amd64",
                 "GOOS": "linux", "GOARCH": "amd64", "GOAMD64": "v1", "CGO_ENABLED": "0"}
    env = {**os.environ, "GOTOOLCHAIN": "local", "GOAMD64": "v1", "CGO_ENABLED": "0",
           "GOFLAGS": "", "GOMAXPROCS": "1", "GOWORK": "off"}
    received = json.loads(subprocess.check_output(["go", "env", "-json", *toolchain], cwd=root, env=env))
    if received != toolchain:
        raise ValueError("expected hosted Linux amd64 Go 1.27.4")
    description = PREPARE(root, canonical)
    result.mkdir(parents=True)
    workspace = result / "phase.work"
    cli, pg = root / "cmd/luxo", root / "pkg/lux/pg"
    project, cli_path, pg_path = map(lambda path: json.dumps(str(path)), (root, cli, pg))
    workspace.write_text(f"""go 1.27.4
use (
  {project}
  {cli_path}
  {pg_path}
)
replace (
  {MODULE} v1.0.0-beta.1 => {project}
  {MODULE}/pkg/lux/pg v1.0.0-beta.1 => {pg_path}
)
""")
    env["GOWORK"] = str(workspace)
    for module, source in ((MODULE, root), (MODULE + "/pkg/lux/pg", pg)):
        actual = subprocess.check_output(["go", "list", "-m", "-f", "{{.Dir}}", module], cwd=cli, env=env, text=True)
        if Path(actual.strip()).resolve() != source:
            raise ValueError("the CLI did not link the exact local module " + module)
    binary = result / "cli-phase.test"
    subprocess.run(["go", "test", "-mod=readonly", "-c", "-p=1", "-trimpath", "-o", binary, "."],
                   cwd=cli, env=env, check=True)
    binary_hash = sha256(binary.read_bytes()).hexdigest()
    evidence = {}
    try:
        for bench, phases in HEADERS.items():
            selector = "^" + bench + "$/^(" + "|".join(phases) + ")$/^(1|8)$"
            args = ["-test.run=^$", "-test.bench=" + selector, "-test.benchtime=1x",
                    "-test.count=1", "-test.cpu=1", "-test.v"]
            completed = subprocess.run([binary, *args], cwd=cli, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
            (result / (bench + ".log")).write_bytes(completed.stdout)
            completed.check_returncode()
            rows = re.findall(r"LUXO_PUBLICATION_PHASE (\S+) (\{[^\n]+\})", completed.stdout.decode())
            expected = {f"{bench}/{phase}/{n}" for phase in phases for n in (1, 8)}
            observed = {}
            for case, encoded in rows:
                if case in observed:
                    raise ValueError("duplicate phase output: " + case)
                observed[case] = json.loads(encoded)
            if observed.keys() != expected:
                raise ValueError("phase output does not match the exact runtime leaves")
            evidence.update(observed)
    finally:
        binary.unlink()
    description.update(toolchain=toolchain, reusedGoDependencies=True, binarySHA256=binary_hash,
                       fullResults=evidence, inclusiveLabelsOverlap=True, originalTimingGateUsed=False)
    (result / "phases.json").write_text(json.dumps(description, indent=2) + "\n")


if __name__ == "__main__":
    run(*(Path(arg).resolve() for arg in sys.argv[1:]))
