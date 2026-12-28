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
INTEROP = "tests/sdk-interop"
KOTLIN_INTEROP = INTEROP + "/kotlin"
SDK_DIRS = tuple(directory + "/" for directory in (CLIENT, DART, KOTLIN, REACT, VITE, VSCODE))
SDK_RELEASE_FILES = {f"{directory}/{name}" for directory in (CLIENT, REACT, VITE, DART, VSCODE)
                     for name in ("LICENSE", "NOTICE")}
DART_GENERATOR_FIXTURES = {f"{VITE}/src/fixtures/{name}.json" for name in (
    "sealed-generation-shapes", "sealed-model", "closed-generics",
)}

NODE_CONFIG = {".node-version", ".npmrc", "package.json", "package-lock.json",
               "pnpm-lock.yaml", "pnpm-workspace.yaml"}
PROTOCOL_CORPUS = {"pkg/lux/codec/testdata/protocol-v1.json", "pkg/lux/codec/testdata/sealed-v1.json"}
DART_TEST = ("python3", "-B", "../../scripts/changed_sdk.py")
DART_WEB_TESTS = ("test/int64_test.dart", "test/int64_codec_test.dart", "test/int64_json_test.dart",
                  "test/socket_web_test.dart", "test/uint64_test.dart", "test/error_response_test.dart",
                  "test/json_parameters_test.dart", "test/http_protocol_test.dart", "test/codec_metadata_test.dart",
                  "test/codec_test.dart", "test/codec_text_test.dart", "test/unicode_test.dart")
DART_WEB_INPUTS = {f"{DART}/lib/luxo_client.dart"} | {f"{DART}/{path}" for path in DART_WEB_TESTS} | {
    f"{DART}/lib/src/{name}.dart" for name in (
        "codec", "error", "error_codec", "int64", "int64_validation", "json", "json_parameter_writer",
        "json_parameters", "json_reader", "json_writer", "socket", "transport", "uint64", "unicode",
        "wire_reader", "wire_writer",
    )
}
KOTLIN_CI_INPUTS = (".gradle", ".gradle.kts", "/gradle.properties",
                    "/gradlew", "/gradlew.bat", "/BuildEnvironmentTest.kt")


def dart_web_changed(paths):
    return bool(paths & DART_WEB_INPUTS) or any(
        path.startswith(DART + "/") and path.endswith(("_web.dart", "_web_test.dart"))
        for path in paths
    )


def sdk_checks(changed: list[str], *, go_interop=False, go_editor=False) -> list[tuple[str, list[str]]]:
    paths = set(changed) - SDK_RELEASE_FILES

    def under(directory: str) -> bool:
        return any(path.startswith(directory + "/") for path in paths)

    node_config = bool(paths & NODE_CONFIG)
    protocol = bool(paths & PROTOCOL_CORPUS)
    interop = go_interop or any(path.startswith(INTEROP + "/") and not path.startswith(KOTLIN_INTEROP + "/")
                                for path in paths)
    kotlin_interop = go_interop or under(KOTLIN_INTEROP) or any(path.rpartition("/")[0] == INTEROP for path in paths)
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
        # Suites compile fixtures and also test deadlines on real sockets.
        # Leave CPU capacity for those subprocesses and keep Windows serial.
        jobs = "2" if sys.platform in {"linux", "darwin"} and (os.cpu_count() or 1) >= 4 else "1"
        checks.extend([
            (DART, ["dart", "analyze", "--fatal-infos", "--packages=.dart_tool/package_config.json"]),
            (DART, [*DART_TEST, "-p", "vm", "-j", jobs, "test"]),
        ])
        if dart_web_changed(paths):
            checks.append((DART, [
                *DART_TEST, "-p", "node", "-c", "dart2js", "-j", "1", *DART_WEB_TESTS,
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
    if kotlin_interop:
        gradle = ["gradle", "--offline", "-p", KOTLIN_INTEROP, "build", "--no-daemon", "--warning-mode", "fail"]
        for flags in ([], ["-gateway"], ["-enum-upgrade"], ["-enum-upgrade", "-gateway"]):
            checks.append((".", ["go", "run", "./" + INTEROP, "-run", *flags, "--", *gradle]))
    if node_config or go_editor or any(under(path) for path in (VSCODE, "pkg/lsp", "cmd/luxo-lsp")):
        checks.append((VSCODE, ["npm", "test"]))
    return checks


def sdk_notes(changed: list[str]) -> list[str]:
    notes = []
    if dart_web_changed(set(changed)):
        notes.append("Dart 本地使用 Node 运行 dart2js 测试。Wasm 由 CI 验收，浏览器实测单独执行。")
    for path in changed:
        if path == "VERSION" or path in PROTOCOL_CORPUS or (
            path.startswith(KOTLIN + "/") and (
                path.startswith(KOTLIN + "/gradle/") or path.endswith(KOTLIN_CI_INPUTS)
            )
        ):
            notes.append("Kotlin BuildEnvironmentTest 需要完整 CI 验收，本地选测未覆盖。")
            break
    return notes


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
