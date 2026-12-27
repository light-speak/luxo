"""Local SDK checks for a list of changed repository paths."""

import json
import os
from pathlib import Path
import sys
from urllib.parse import urljoin, urlparse
from urllib.request import url2pathname

CLIENT = "packages/client"
REACT = "packages/react"
VITE = "packages/vite-plugin"
DART = "packages/dart"
KOTLIN = "packages/kotlin"
VSCODE = "editors/vscode"
SDK_DIRS = tuple(directory + "/" for directory in (CLIENT, DART, KOTLIN, REACT, VITE, VSCODE))
DART_GENERATOR_FIXTURES = {f"{VITE}/src/fixtures/{name}.json" for name in (
    "sealed-generation-shapes", "sealed-model", "closed-generics",
)}

NODE_CONFIG = {".node-version", ".npmrc", "package.json", "package-lock.json",
               "pnpm-lock.yaml", "pnpm-workspace.yaml"}
PROTOCOL_CORPUS = {"pkg/lux/codec/testdata/protocol-v1.json", "pkg/lux/codec/testdata/sealed-v1.json"}
DART_TEST = ("python3", "-B", "../../scripts/changed_sdk.py")
KOTLIN_CI_INPUTS = (".gradle", ".gradle.kts", "/gradle.properties",
                    "/gradlew", "/gradlew.bat", "/BuildEnvironmentTest.kt")


def sdk_checks(changed: list[str]) -> list[tuple[str, list[str]]]:
    paths = set(changed)

    def under(directory: str) -> bool:
        return any(path.startswith(directory + "/") for path in paths)

    node_config = bool(paths & NODE_CONFIG)
    protocol = bool(paths & PROTOCOL_CORPUS)
    interop = under("tests/sdk-interop")
    client_source = node_config or under(CLIENT)
    vite_source = under(VITE)
    client = client_source or protocol
    vite = client or vite_source
    react = client_source or vite_source or under(REACT)

    checks = []
    if client:
        checks.extend((CLIENT, ["pnpm", name]) for name in ("test", "build", "typecheck"))
    elif vite or react or interop:
        checks.append((CLIENT, ["pnpm", "build"]))
    for directory, selected in ((VITE, vite), (REACT, react)):
        if selected:
            checks.extend((directory, ["pnpm", name]) for name in ("test", "build", "typecheck"))
    if interop and not vite:
        checks.append((VITE, ["pnpm", "test", "src/go-consumer.test.ts"]))

    if protocol or under(DART):
        checks.extend([
            (DART, ["dart", "analyze", "--fatal-infos", "--packages=.dart_tool/package_config.json"]),
            (DART, [*DART_TEST, "-p", "vm", "-j", "1", "test"]),
        ])
        if any(path.startswith(DART + "/") and path.endswith((
            "_web.dart", "_web_test.dart", "/socket.dart",
        )) for path in paths):
            checks.append((DART, [
                *DART_TEST, "-p", "node", "-c", "dart2js", "-j", "1",
                "test/socket_web_test.dart", "test/int64_test.dart", "test/int64_codec_test.dart",
                "test/int64_json_test.dart", "test/unicode_test.dart",
            ]))
    else:
        tests = []
        if paths & DART_GENERATOR_FIXTURES:
            tests.append("test/codegen_test.dart")
        if interop:
            tests.append("test/go_interop_test.dart")
        if tests:
            checks.append((DART, [*DART_TEST, "-p", "vm", "-j", "1", *tests]))
    if protocol or "VERSION" in paths or under(KOTLIN):
        checks.append((KOTLIN, [
            "gradle", "--offline", "--no-daemon", "--warning-mode", "fail",
            ":test", ":gradle-plugin:test",
            "--tests", "*LuxoGradlePluginTest", "--tests", "*SelectionCompilationTest",
        ]))
    if node_config or any(under(path) for path in (VSCODE, "pkg/lsp", "cmd/luxo-lsp")):
        checks.append((VSCODE, ["npm", "test"]))
    return checks


def sdk_notes(changed: list[str]) -> list[str]:
    for path in changed:
        if path == "VERSION" or path in PROTOCOL_CORPUS or (
            path.startswith(KOTLIN + "/") and (
                path.startswith(KOTLIN + "/gradle/") or path.endswith(KOTLIN_CI_INPUTS)
            )
        ):
            return ["Kotlin BuildEnvironmentTest 需要完整 CI 验收，本地选测未覆盖。"]
    return []


def dart_test_command(config: Path, tests: list[str]) -> list[str]:
    # Use the existing package resolution without letting dartdev run pub get.
    config = config.resolve()
    packages = json.loads(config.read_text())["packages"]
    for package in packages:
        if package["name"] == "test":
            root = urlparse(urljoin(config.as_uri(), package["rootUri"]))
            if root.scheme != "file" or root.netloc:
                raise ValueError("package:test must be available locally")
            executable = Path(url2pathname(root.path)) / "bin" / "test.dart"
            if not executable.is_file():
                raise FileNotFoundError(executable)
            return ["dart", "--disable-dart-dev", f"--packages={config}", str(executable), *tests]
    raise ValueError("package:test is missing from the Dart package configuration")


if __name__ == "__main__":
    try:
        argv = dart_test_command(Path(".dart_tool/package_config.json"), sys.argv[1:])
        os.execvp(argv[0], argv)
    except (KeyError, OSError, ValueError) as error:
        sys.exit(f"Cannot start local Dart tests: {error}")
