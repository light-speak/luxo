"""Use the same four-way transport order as the published run."""

import json
from pathlib import Path


FRAMEWORKS = '[]string{"luxo-h2-prototype", "grpc", "rest", "connect"}'


def dedicated_runner(compare, output):
    output.mkdir()
    files = {
        "cmd/runner/main.go": ('\tkinds := ', "runner.go"),
        "internal/report/types.go": ("var Frameworks = ", "types.go"),
    }
    replacements = {}
    for relative, (prefix, filename) in files.items():
        original = compare / relative
        source = original.read_text()
        declaration = prefix + '[]string{"luxo", "grpc", "rest", "connect"}\n'
        if source.count(declaration) != 1:
            raise ValueError(f"the transport declaration changed in {relative}")
        projected = output / filename
        projected.write_text(source.replace(declaration, prefix + FRAMEWORKS + "\n"))
        replacements[str(original)] = str(projected)
    overlay = output / "overlay.json"
    overlay.write_text(json.dumps({"Replace": replacements}, indent=2) + "\n")
    return overlay
