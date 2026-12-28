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
# These files drive acceptance but are not inputs to generated services.
INTEROP_TOOLS = {INTEROP + "/README.md", INTEROP + "/acceptance.sh"}
KOTLIN_INTEROP = INTEROP + "/kotlin"
KOTLIN_CONSUMER = "tests/kotlin-consumer"
SDK_DIRS = tuple(directory + "/" for directory in (CLIENT, DART, KOTLIN, REACT, VITE, VSCODE))
SDK_RELEASE_FILES = {f"{directory}/{name}" for directory in (CLIENT, REACT, VITE, DART, VSCODE)
                     for name in ("LICENSE", "NOTICE")}
VITE_CONSUMER = VITE + "/src/fixtures/go-consumer.ts.txt"
DART_CONSUMER = DART + "/test/fixtures/go_consumer.dart.txt"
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
        "buffered_http_response", "codec", "deadline", "error", "error_codec", "int64",
        "int64_validation", "json", "json_parameter_writer", "json_parameters", "json_reader",
        "json_writer", "schema", "schema_ids", "selection", "socket", "transport", "uint64",
        "unicode", "wire_reader", "wire_writer",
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
    paths = set(changed) - SDK_RELEASE_FILES - INTEROP_TOOLS

    def under(directory: str) -> bool:
        return any(path.startswith(directory + "/") for path in paths)

    # Only the real interop suites read these templates. Keep the normal
    # dependency graph for mixed edits and explicit full checks.
    templates = not go_interop and not go_editor and paths <= {VITE_CONSUMER, DART_CONSUMER}
    node_config = bool(paths & NODE_CONFIG)
    protocol = bool(paths & PROTOCOL_CORPUS)
    interop = go_interop or any(path.startswith(INTEROP + "/") and not path.startswith(KOTLIN_INTEROP + "/")
                                for path in paths)
    kotlin_interop = go_interop or under(KOTLIN_INTEROP) or any(path.rpartition("/")[0] == INTEROP for path in paths)
    client_source = node_config or under(CLIENT)
    vite_source = under(VITE) and not templates
    vite_interop = interop or (templates and VITE_CONSUMER in paths)
    client = client_source or protocol
    vite = client or vite_source
    react = client_source or vite_source or under(REACT)

    checks = []
    if client:
        checks.extend((CLIENT, ["pnpm", name]) for name in ("test", "build", "typecheck"))
    elif vite or react or vite_interop:
        checks.append((CLIENT, ["pnpm", "build"]))
    for directory, selected in ((VITE, vite), (REACT, react)):
        if selected:
            checks.extend((directory, ["pnpm", name]) for name in ("test", "build", "typecheck"))
    if vite_interop and not vite:
        checks.append((VITE, ["pnpm", "test", "src/go-consumer.test.ts"]))

    if protocol or (under(DART) and not templates):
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
        if interop or (templates and DART_CONSUMER in paths):
            tests.append("test/go_interop_test.dart")
        if tests:
            checks.append((DART, [*DART_TEST, "-p", "vm", "-j", "1", *tests]))
    if protocol or "VERSION" in paths or under(KOTLIN):
        checks.append((KOTLIN, [
            "gradle", "--offline", "--no-daemon", "--warning-mode", "fail",
            ":test", ":gradle-plugin:test",
            "--tests", "*LuxoGradlePluginTest", "--tests", "*SelectionCompilationTest",
        ]))
    if under(KOTLIN_CONSUMER):
        checks.append((KOTLIN_CONSUMER, [
            "python3", "-B", "../../scripts/changed_sdk.py", "--kotlin-consumer",
            "gradle", "--offline", "--no-daemon", "--warning-mode", "fail",
            "luxoGenerate", "compileKotlin",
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


def kotlin_consumer(command: list[str]) -> int:
    import shutil
    from tempfile import TemporaryDirectory

    root = Path(__file__).resolve().parents[1]
    scratch_root = root / ".tmp"
    if scratch_root.is_symlink():
        raise OSError("expected .tmp to be a directory in this checkout")
    scratch_root.mkdir(exist_ok=True)
    projects = {root / name for name in (KOTLIN, KOTLIN_CONSUMER, KOTLIN + "/gradle-plugin")}

    def skip_outputs(directory, names):
        skipped = {".gradle", ".kotlin", ".tmp", ".git"}
        if Path(directory) in projects:
            skipped.add("build")
        return skipped

    # Keep the consumer and its included Gradle build in the same layout, but
    # keep old generated classes out of the compile and leave local builds intact.
    with TemporaryDirectory(dir=scratch_root, prefix="kotlin-consumer-") as scratch:
        snapshot = Path(scratch)
        for name in ("VERSION", "LICENSE", "NOTICE"):
            shutil.copyfile(root / name, snapshot / name)
        for project in (KOTLIN, KOTLIN_CONSUMER):
            shutil.copytree(root / project, snapshot / project, ignore=skip_outputs)
        return compile_kotlin_consumer(command, snapshot / KOTLIN_CONSUMER)


def compile_kotlin_consumer(command: list[str], directory: Path) -> int:
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    import subprocess
    from threading import Thread

    schema = (directory / "src/main/luxo/luxo.schema.json").read_bytes()
    endpoint = "/luxo.schema.json"

    class SchemaHandler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path.partition("?")[0] != endpoint:
                self.send_error(404)
                return
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(schema)))
            self.end_headers()
            self.wfile.write(schema)

    # Keep generation on the checked-in fixture without overwriting it or
    # running the consumer's live protocol verification task.
    with ThreadingHTTPServer(("127.0.0.1", 0), SchemaHandler) as server:
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05})
        thread.start()
        try:
            return subprocess.run([
                *command, f"-Pluxo.endpoint=http://127.0.0.1:{server.server_port}{endpoint}",
                "-Pluxo.schemaFile=.tmp/luxo.schema.json",
            ], cwd=directory, check=False, env={**os.environ, "LUXO_INTROSPECTION_KEY": ""}).returncode
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    if sys.argv[1:2] == ["--kotlin-consumer"]:
        try:
            sys.exit(kotlin_consumer(sys.argv[2:]))
        except OSError as error:
            sys.exit(f"Cannot check the local Kotlin consumer: {error}")
    try:
        argv = dart_test_command(Path(".dart_tool/package_config.json"), sys.argv[1:])
        os.execvp(argv[0], argv)
    except (KeyError, OSError, ValueError) as error:
        sys.exit(f"Cannot start local Dart tests: {error}")
