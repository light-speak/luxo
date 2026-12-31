"""Select Go packages affected by changes in the current checkout."""

import re
from collections import defaultdict, deque
from typing import Optional

GO_SOURCE_PATH = re.compile(
    r"(?:[A-Za-z0-9][A-Za-z0-9_-]*/)*[A-Za-z0-9][A-Za-z0-9_.-]*\.go"
)
INTEROP_TEMPLATE = re.compile(r"tests/sdk-interop/[A-Za-z0-9][A-Za-z0-9_-]*\.go\.txt")
GENERATED_RUNNERS = ("pkg/codegen", "cmd/luxo", "tests/sdk-interop")


def select_packages(
    changed: list[str],
    graph: dict[str, tuple[list[str], list[str]]],
    test_fixtures: Optional[dict[str, set[str]]] = None,
    production_inputs: Optional[set[str]] = None,
) -> Optional[dict[str, str]]:
    """Return selected packages and reasons, or None for a full Go check."""
    if not changed:
        return {}

    production = {}
    test_changes = {}
    for path in changed:
        if not isinstance(path, str):
            return None
        package = path.rpartition("/")[0] or "."
        template = INTEROP_TEMPLATE.fullmatch(path)
        if not template and not GO_SOURCE_PATH.fullmatch(path):
            return None
        if template and production_inputs and path in production_inputs:
            if package not in graph:
                return None
            production[package] = "embeds " + path
            continue
        if template or package not in graph:
            if test_fixtures and path in test_fixtures:
                for owner in test_fixtures[path]:
                    if owner not in graph:
                        return None
                    test_changes[owner] = "tests embed " + path
                continue
            return None
        if path.endswith("_test.go"):
            test_changes[package] = "changed Go test"
        else:
            production[package] = "changed Go source"

    if not production:
        return dict(sorted(test_changes.items()))

    imported_by = defaultdict(list)
    tested_by = defaultdict(list)
    for package, (imports, test_imports) in graph.items():
        for dependency in imports:
            if dependency not in graph:
                return None
            imported_by[dependency].append(package)
        for dependency in test_imports:
            if dependency not in graph:
                return None
            tested_by[dependency].append(package)

    queue = deque(sorted(production))
    while queue:
        dependency = queue.popleft()
        for package in sorted(imported_by[dependency]):
            if package in production:
                continue
            production[package] = f"imports {dependency}"
            queue.append(package)

    selected = {**test_changes, **production}
    for dependency in production:
        for package in tested_by[dependency]:
            selected.setdefault(package, f"tests import {dependency}")

    # These suites read or compile source outside their static Go imports.
    external_tests = {}
    if "cmd/luxo/root.go" in changed:
        external_tests["scripts"] = "tests read cmd/luxo/root.go"
    if "pkg/lux/rpc" in production:
        external_tests["scripts/benchrun"] = "compiles the native RPC benchmark"
    runtime = next(
        (
            package
            for package in production
            if package == "pkg/lux" or package.startswith("pkg/lux/")
        ),
        None,
    )
    if runtime:
        for package in GENERATED_RUNNERS:
            external_tests[package] = f"runs generated Go using {runtime}"
    for package, reason in external_tests.items():
        if package not in graph:
            return None
        selected.setdefault(package, reason)
    return dict(sorted(selected.items()))
