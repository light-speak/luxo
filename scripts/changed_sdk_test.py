import json
import re
from pathlib import Path
import unittest
from unittest.mock import patch

from changed_sdk import DART_WEB_TESTS, check_dart_web_metadata, dart_test_command, sdk_checks, sdk_notes


ROOT = Path(__file__).resolve().parents[1]
CLIENT = "packages/client"
REACT = "packages/react"
VITE = "packages/vite-plugin"
DART = "packages/dart"
DART_TEST = ("python3", "-B", "../../scripts/changed_sdk.py")
KOTLIN = "packages/kotlin"
KOTLIN_PLUGIN_TEST = KOTLIN + "/gradle-plugin/src/test/kotlin/com/luxo/gradle/"
KOTLIN_GRADLE = ["gradle", "--offline", "--no-daemon", "--warning-mode", "fail"]
KOTLIN_INTEROP = "tests/sdk-interop/kotlin"
VSCODE = "editors/vscode"


def pnpm_checks(directory):
    return [(directory, ["pnpm", action]) for action in ("test", "build", "typecheck")]


class ChangedSDKTest(unittest.TestCase):
    def test_unrelated_paths_do_not_run_sdks(self):
        self.assertEqual(sdk_checks([]), [])
        self.assertEqual(sdk_checks([
            "docs/reference.md", "pkg/lux/router.go", "go.mod",
            "packages/react-extra/src/index.ts", "benchmark/compare/sdk/dart/pubspec.yaml",
        ]), [])

    def test_react_uses_compiled_client_and_only_checks_react(self):
        self.assertEqual(
            sdk_checks([f"{REACT}/src/use-query.ts", f"{REACT}/pnpm-lock.yaml"]),
            [(CLIENT, ["pnpm", "build"])] + pnpm_checks(REACT),
        )

    def test_vite_is_a_dependency_of_the_react_consumer_test(self):
        self.assertEqual(
            sdk_checks([f"{VITE}/pnpm-workspace.yaml"]),
            [(CLIENT, ["pnpm", "build"])] + pnpm_checks(VITE) + pnpm_checks(REACT),
        )

    def test_client_changes_check_both_consumers(self):
        expected = pnpm_checks(CLIENT) + pnpm_checks(VITE) + pnpm_checks(REACT)
        for path in ("src/index.ts", "package.json", "pnpm-lock.yaml"):
            with self.subTest(path=path):
                self.assertEqual(sdk_checks([f"{CLIENT}/{path}"]), expected)

    def test_packaged_license_only_changes_leave_sdk_checks_to_the_release_guard(self):
        files = [f"{directory}/{name}" for directory in (CLIENT, REACT, VITE, DART, VSCODE)
                 for name in ("LICENSE", "NOTICE")]
        self.assertEqual(sdk_checks(files + ["NOTICE", "other/NOTICE"]), [])
        self.assertEqual(sdk_checks(files + [f"{REACT}/src/provider.ts"]),
                         [(CLIENT, ["pnpm", "build"])] + pnpm_checks(REACT))
        self.assertEqual(sdk_checks([f"{CLIENT}/src/NOTICE"]), pnpm_checks(CLIENT) +
                         pnpm_checks(VITE) + pnpm_checks(REACT))

    def test_shared_node_configuration_includes_all_node_consumers(self):
        expected = pnpm_checks(CLIENT) + pnpm_checks(VITE) + pnpm_checks(REACT)
        web = [(DART, [*DART_TEST, "-p", "node", "-c", "dart2js", "-j", "1", "test/web_suite.dart"])]
        for path in (".node-version", "pnpm-workspace.yaml", ".npmrc"):
            with self.subTest(path=path):
                dart = web if path == ".node-version" else []
                self.assertEqual(sdk_checks([path]), expected + dart + [(VSCODE, ["npm", "test"])])

    def test_go_consumer_templates_only_select_their_real_consumers(self):
        ts = f"{VITE}/src/fixtures/go-consumer.ts.txt"
        dart = f"{DART}/test/fixtures/go_consumer.dart.txt"
        ts_tests = [(CLIENT, ["pnpm", "build"]), (VITE, ["pnpm", "test", "src/go-consumer.test.ts"])]
        dart_tests = [(DART, [*DART_TEST, "-p", "vm", "-j", "1", "test/go_interop_test.dart"])]
        self.assertEqual(sdk_checks([ts]), ts_tests)
        self.assertEqual(sdk_checks([dart]), dart_tests)
        self.assertEqual(sdk_checks([dart, ts]), ts_tests + dart_tests)
        for template, source in ((ts, f"{VITE}/src/plugin.ts"), (dart, f"{DART}/lib/src/transport.dart")):
            with self.subTest(template=template):
                self.assertEqual(sdk_checks([source, template]), sdk_checks([source]))
                self.assertEqual(sdk_checks([template], go_interop=True),
                                 sdk_checks([template + ".other"], go_interop=True))
                self.assertEqual(sdk_checks([template, "README.md"]), sdk_checks([template + ".other"]))

    def test_dart_runs_the_full_local_vm_suite(self):
        for platform, cpus, jobs in (("darwin", 8, "2"), ("linux", 4, "2"), ("linux", 2, "1"),
                                     ("win32", 8, "1"), ("darwin", None, "1")):
            expected = [
                (DART, ["dart", "analyze", "--fatal-infos", "--packages=.dart_tool/package_config.json"]),
                (DART, [*DART_TEST, "-p", "vm", "-j", jobs, "test"]),
            ]
            with patch("changed_sdk.sys.platform", platform), patch("changed_sdk.os.cpu_count", return_value=cpus):
                for path in ("lib/http2.dart", "lib/src/http2_socket.dart", "lib/src/builder/dart_program.dart",
                             "test/http2_integration_test.dart"):
                    with self.subTest(platform=platform, cpus=cpus, path=path):
                        self.assertEqual(sdk_checks([f"{DART}/{path}"]), expected)

    def test_cross_language_inputs_select_their_consumers(self):
        for fixture in ("sealed-generation-shapes", "sealed-model", "closed-generics"):
            checks = sdk_checks([f"{VITE}/src/fixtures/{fixture}.json"])
            self.assertIn((DART, [*DART_TEST, "-p", "vm", "-j", "1", "test/codegen_test.dart"]), checks)
        inputs = ["tests/sdk-interop/main.go"]
        checks = sdk_checks(inputs)
        self.assertIn((VITE, ["pnpm", "test", "src/go-consumer.test.ts"]), checks)
        self.assertEqual([args for directory, args in checks if directory == DART],
                         [[*DART_TEST, "-p", "vm", "-j", "1", "test/go_interop_test.dart"]])
        self.assertEqual(sum(directory == "." and command[:3] == ["go", "run", "./tests/sdk-interop"]
                             for directory, command in checks), 4)
        self.assertFalse(any(directory == REACT for directory, _ in checks))
        both = sdk_checks(inputs + [f"{VITE}/src/codegen.ts", f"{DART}/lib/client.dart"])
        self.assertEqual(sum(directory == DART and "vm" in cmd for directory, cmd in both), 1)
        self.assertEqual(sum(directory == DART and "node" in cmd for directory, cmd in both), 1)
        self.assertEqual(sum(directory == VITE and "test" in cmd for directory, cmd in both), 1)

    def test_dart_web_registers_each_original_suite_once(self):
        source = (ROOT / DART / "test/web_suite.dart").read_text()
        imports = re.findall(r"^import '(\w+_test\.dart)' as (\w+);$", source, re.M)
        groups = re.findall(r"^  group\('(\w+)', (\w+)\.main\);$", source, re.M)
        self.assertCountEqual([f"test/{name}" for name, _ in imports], DART_WEB_TESTS)
        self.assertCountEqual(groups, [(name.removesuffix("_test.dart"), alias)
                                       for name, alias in imports])
        for test in DART_WEB_TESTS:
            self.assertTrue((ROOT / DART / test).is_file(), test)
            self.assertEqual(sdk_checks([f"{DART}/{test}"])[-1][1][-1], "test/web_suite.dart")

    def test_dart_web_metadata_preserves_child_suite_contract(self):
        package = ROOT / DART
        check_dart_web_metadata(package)
        original = Path.read_text
        for entry, header in (
            ("codec_test.dart", "@TestOn('vm')\nlibrary;"),
            ("codec_test.dart", "// A comment\n@pkg.Skip('slow')\nimport 'package:test/test.dart' as pkg;"),
            ("codec_test.dart", "/* A comment */\n@Tags(['slow'])\nlibrary;\n/* Imports */\n"
                               "import 'package:test/test.dart';"),
            ("socket_web_test.dart", "@TestOn('browser || node')\n@Retry(2)\nlibrary;"),
            ("socket_web_test.dart", "import 'package:test/test.dart';"),
        ):
            with self.subTest(entry=entry, header=header):
                def read(path, **kwargs):
                    return header if path.name == entry else original(path, **kwargs)

                with patch.object(Path, "read_text", autospec=True, side_effect=read):
                    with self.assertRaisesRegex(ValueError, re.escape(entry)):
                        check_dart_web_metadata(package)

    def test_dart_web_shared_inputs_select_one_run_per_platform(self):
        web = "test/web_suite.dart"
        for name in ("pubspec.yaml", "pubspec.lock", "dart_test.yaml", "lib/src/identifier.dart",
                     "lib/src/stream_resume.dart", "test/support/http_refresh_cases.dart"):
            with self.subTest(name=name):
                inputs = [f"{DART}/{name}", f"{DART}/test/codec_test.dart"]
                for paths in (inputs[:1], inputs):
                    jobs = [args for directory, args in sdk_checks(paths) if directory == DART]
                    self.assertEqual(jobs[0][:2], ["dart", "analyze"])
                    self.assertEqual([args[7:] for args in jobs if "vm" in args], [["test"]])
                    self.assertEqual([args[9:] for args in jobs if "node" in args], [[web]])

    def test_dart_web_tests_only_replay_their_vm_entry_points(self):
        web = "test/web_suite.dart"
        docs = "test/readme_test.dart"
        socket = "test/socket_web_test.dart"
        codec = "test/codec_test.dart"
        number = "test/int64_test.dart"
        pairs = [
            ([web], []),
            ([socket], []),
            ([number, socket], [number]),
            ([codec, number, web, codec], [codec, number]),
            (["README.md"], [docs]),
            (["README.md", codec], [codec, docs]),
            (["README.md", web], [docs]),
        ]
        for names, expected in pairs:
            with self.subTest(names=names):
                jobs = [args for directory, args in sdk_checks([f"{DART}/{name}" for name in names])
                        if directory == DART]
                self.assertEqual(jobs[0][:2], ["dart", "analyze"])
                self.assertEqual([a[7:] for a in jobs if "vm" in a], [expected] if expected else [])
                self.assertEqual([a[9:] for a in jobs if "node" in a],
                                 [[web]] if names != ["README.md"] else [])

    def test_dart_web_mixed_changes_keep_the_vm_suite(self):
        web = f"{DART}/test/web_suite.dart"
        for extra in ([f"{DART}/lib/src/codec.dart"], [f"{DART}/test/helper.dart"],
                      [f"{DART}/test/readme_test.dart"], ["tests/sdk-interop/main.go"],
                      [".node-version"], ["pnpm-lock.yaml"],
                      [f"{VITE}/src/fixtures/closed-generics.json"],
                      ["pkg/lux/codec/testdata/protocol-v1.json"], []):
            with self.subTest(extra=extra):
                for args in ([web] + extra, extra + [web]):
                    steps = [a for d, a in sdk_checks(args, go_interop=not extra) if d == DART]
                    self.assertEqual([a[7:] for a in steps if "vm" in a], [["test"]])
                    self.assertEqual(steps[-1][9:], ["test/web_suite.dart"])

    def test_dart_web_selects_headless_node_and_no_browser(self):
        for path in (
            "lib/src/socket.dart", "lib/src/int64_web.dart",
            "lib/luxo_client.dart", "lib/src/transport.dart", "lib/src/int64.dart",
            "lib/src/int64_validation.dart", "lib/src/unicode.dart", "lib/src/uint64.dart",
            "lib/src/json_parameters.dart", "test/int64_json_test.dart",
            "lib/src/buffered_http_response.dart",
            "lib/src/deadline.dart",
            "lib/src/schema.dart",
            "lib/src/schema_ids.dart",
            "lib/src/selection.dart",
        ):
            with self.subTest(path=path):
                checks = sdk_checks([f"{DART}/{path}"])
                self.assertEqual([directory for directory, _ in checks], [DART, DART, DART])
                argv = checks[2][1]
                self.assertEqual(argv[3:9], ["-p", "node", "-c", "dart2js", "-j", "1"])
                self.assertEqual(argv[9:], ["test/web_suite.dart"])
                self.assertTrue((ROOT / DART / argv[9]).is_file())
                notes = " ".join(sdk_notes([f"{DART}/{path}"]))
                self.assertIn("Wasm", notes)
                self.assertIn("CI", notes)

    def test_dart_runs_the_local_test_executable_without_pub(self):
        config = ROOT / DART / ".dart_tool/package_config.json"
        for root_uri, executable in (
            ("../cached%20dart%20test", config.parent.parent / "cached dart test/bin/test.dart"),
            (ROOT.as_uri(), ROOT / "bin/test.dart"),
        ):
            with self.subTest(root_uri=root_uri):
                packages = {"packages": [{"name": "test", "rootUri": root_uri}]}
                with patch.object(Path, "read_text", return_value=json.dumps(packages)), \
                        patch.object(Path, "is_file", return_value=True) as is_file:
                    argv = dart_test_command(config, ["test/generated_request_test.dart"])
                is_file.assert_called_once_with()
                self.assertEqual(argv, [
                    "dart", "--disable-dart-dev", f"--packages={config}",
                    str(executable), "test/generated_request_test.dart",
                ])

    def test_missing_or_non_file_dart_dependencies_fail_before_running(self):
        config = ROOT / DART / ".dart_tool/package_config.json"
        with patch.object(Path, "read_text", side_effect=FileNotFoundError(config)):
            with self.assertRaises(FileNotFoundError):
                dart_test_command(config, [])
        for packages in ([], [{"name": "test", "rootUri": "https://pub.dev/test"}]):
            with self.subTest(packages=packages):
                with patch.object(Path, "read_text", return_value=json.dumps({"packages": packages})):
                    with self.assertRaises(ValueError):
                        dart_test_command(config, [])

    def test_interop_tools_do_not_mask_real_sources_or_explicit_full_checks(self):
        tools = ["tests/sdk-interop/README.md", "tests/sdk-interop/acceptance.sh"]
        self.assertEqual(sdk_checks(tools), [])
        for path in ("tests/sdk-interop/main.go", "tests/sdk-interop/schema.luxo",
                     "tests/sdk-interop/kotlin/build.gradle.kts", f"{DART}/test/fixtures/go_consumer.dart.txt"):
            self.assertEqual(sdk_checks([path, *tools]), sdk_checks([path]))
        self.assertEqual(sdk_checks(tools, go_interop=True), sdk_checks([], go_interop=True))

    def test_kotlin_uses_installed_gradle_and_offline_checks(self):
        checks = sdk_checks([f"{KOTLIN}/gradle/libs.versions.toml"])
        self.assertEqual(checks, sdk_checks(["VERSION"]))
        self.assertEqual([directory for directory, _ in checks], [KOTLIN])
        argv = checks[0][1]
        self.assertEqual(argv[0], "gradle")
        self.assertIn("--offline", argv)
        self.assertIn(":test", argv)
        self.assertIn(":gradle-plugin:test", argv)
        self.assertEqual(argv[argv.index(":test"):], [":test", ":gradle-plugin:test"])
        self.assertNotIn("build", argv)

    def test_kotlin_known_plugin_test_runs_all_classes_in_the_plugin_task(self):
        for name in ("BuildEnvironmentTest", "LuxoGradlePluginTest", "SelectionCompilationTest"):
            with self.subTest(name=name):
                self.assertEqual(sdk_checks([KOTLIN_PLUGIN_TEST + name + ".kt"]), [
                    (KOTLIN, [*KOTLIN_GRADLE, ":gradle-plugin:test"]),
                ])

    def test_kotlin_plugin_test_mixed_unknown_and_removed_files_run_both_tasks(self):
        environment = KOTLIN_PLUGIN_TEST + "BuildEnvironmentTest.kt"
        selection = KOTLIN_PLUGIN_TEST + "SelectionCompilationTest.kt"
        unknown = KOTLIN_PLUGIN_TEST + "OtherTest.kt"
        expected = [(KOTLIN, [*KOTLIN_GRADLE, ":test", ":gradle-plugin:test"])]
        for paths in ([selection, environment], [environment, f"{KOTLIN}/build.gradle.kts"],
                      [selection, "pkg/lux/codec.go"], [environment, unknown], [unknown]):
            with self.subTest(paths=paths):
                self.assertEqual(sdk_checks(paths), expected)
        with patch.object(Path, "is_file", return_value=False):
            self.assertEqual(sdk_checks([environment]), expected)
        checks = sdk_checks([selection], go_interop=True)
        self.assertEqual([check for check in checks if check[0] == KOTLIN], expected)

    def test_external_kotlin_consumer_selects_only_generation_and_compile(self):
        root = "tests/kotlin-consumer"
        for path in ("settings.gradle.kts", "src/main/kotlin/app/Main.kt", "src/main/luxo/luxo.schema.json"):
            with self.subTest(path=path):
                self.assertEqual(sdk_checks([root + "/" + path]), [
                    (root, ["python3", "-B", "../../scripts/changed_sdk.py", "--kotlin-consumer",
                            "gradle", "--offline", "--no-daemon", "--warning-mode", "fail",
                            "luxoGenerate", "compileKotlin"]),
                ])
        self.assertEqual(sdk_checks([root + "-other/build.gradle.kts"]), [])

    def test_kotlin_fixture_runs_all_live_topologies_without_other_sdks(self):
        for path in ("build.gradle.kts", "settings.gradle.kts", "src/main/kotlin/app/GoProtocolConsumer.kt"):
            with self.subTest(path=path):
                commands = sdk_checks([f"{KOTLIN_INTEROP}/{path}"])
                self.assertEqual(commands, [
                    (".", ["go", "run", "./tests/sdk-interop", "-run", *flags, "--",
                           "gradle", "--offline", "-p", KOTLIN_INTEROP, "build",
                           "--no-daemon", "--warning-mode", "fail"])
                    for flags in ([], ["-gateway"], ["-enum-upgrade"], ["-enum-upgrade", "-gateway"])
                ])
                mixed = sdk_checks([f"{KOTLIN_INTEROP}/{path}", "tests/sdk-interop/main.go"])
                self.assertEqual([(directory, argv) for directory, argv in mixed if directory == "."], commands)

    def test_kotlin_shared_environment_inputs_run_all_plugin_tests_and_report_offline_requirement(self):
        files = (
            "VERSION", "pkg/lux/codec/testdata/protocol-v1.json", "pkg/lux/codec/testdata/sealed-v1.json",
            f"{KOTLIN}/build.gradle.kts", f"{KOTLIN}/settings.gradle.kts", f"{KOTLIN}/gradle.properties",
            f"{KOTLIN}/gradle-plugin/build.gradle.kts", f"{KOTLIN}/gradle-plugin/gradle.properties",
            f"{KOTLIN}/gradle-plugin/gradle/libs.versions.toml", f"{KOTLIN}/gradle/libs.versions.toml",
            f"{KOTLIN}/gradlew", f"{KOTLIN}/gradlew.bat",
            f"{KOTLIN}/gradle/wrapper/gradle-wrapper.properties", f"{KOTLIN}/gradle/wrapper/gradle-wrapper.jar",
        )
        expected = [(KOTLIN, [*KOTLIN_GRADLE, ":test", ":gradle-plugin:test"])]
        for paths in [[path] for path in files] + [[files[1], files[-1]]]:
            with self.subTest(paths=paths):
                self.assertEqual([entry for entry in sdk_checks(paths) if entry[0] == KOTLIN], expected)
                self.assertEqual(len(sdk_notes(paths)), 1)
                self.assertIn("BuildEnvironmentTest", sdk_notes(paths)[0])
                self.assertIn("离线", sdk_notes(paths)[0])
                self.assertNotIn("未覆盖", sdk_notes(paths)[0])
        self.assertIn("离线", sdk_notes([KOTLIN_PLUGIN_TEST + "BuildEnvironmentTest.kt"])[0])

    def test_kotlin_runtime_keeps_the_filter_unless_its_selected_check_is_full(self):
        runtime = f"{KOTLIN}/src/main/kotlin/com/luxo/client/Codec.kt"
        tasks = [*KOTLIN_GRADLE, ":test", ":gradle-plugin:test"]
        filtered = [*tasks, "--tests", "*LuxoGradlePluginTest", "--tests", "*SelectionCompilationTest"]
        self.assertEqual(sdk_checks([runtime]), [(KOTLIN, filtered)])
        self.assertEqual(sdk_notes([runtime]), [])
        self.assertEqual([entry for entry in sdk_checks([runtime], go_interop=True) if entry[0] == KOTLIN],
                         [(KOTLIN, tasks)])
        self.assertIn("BuildEnvironmentTest", sdk_notes([runtime], full_kotlin=True)[0])
        self.assertFalse(any(directory == KOTLIN for directory, _ in sdk_checks([], go_interop=True)))
        self.assertEqual(sdk_notes([], full_kotlin=True), [])

    def test_vscode_uses_node_tests_without_building_a_binary(self):
        check = [(VSCODE, ["npm", "test"])]
        for path in (f"{VSCODE}/extension.js", "pkg/lsp/server.go", "cmd/luxo-lsp/main.go"):
            with self.subTest(path=path):
                self.assertEqual(sdk_checks([path]), check)

    def test_protocol_corpus_reaches_its_sdk_consumers(self):
        for corpus in ("protocol-v1.json", "sealed-v1.json"):
            checks = sdk_checks(["pkg/lux/codec/testdata/" + corpus])
            self.assertEqual({directory for directory, _ in checks}, {CLIENT, VITE, DART, KOTLIN})

    def test_mixed_paths_are_stable_and_existing_commands_are_unique(self):
        paths = [
            f"{CLIENT}/package.json", f"{VITE}/pnpm-lock.yaml", f"{REACT}/src/provider.ts",
            f"{DART}/lib/luxo_client.dart", f"{KOTLIN}/build.gradle.kts", f"{VSCODE}/extension.js",
        ]
        checks = sdk_checks(paths)
        self.assertEqual(checks, sdk_checks(list(reversed(paths)) + paths))
        self.assertEqual(len(checks), len({(cwd, tuple(argv)) for cwd, argv in checks}))
        for directory, argv in checks:
            self.assertTrue((ROOT / directory).is_dir())
            if argv[0] in ("npm", "pnpm"):
                scripts = json.loads((ROOT / directory / "package.json").read_text())["scripts"]
                self.assertIn(argv[1], scripts)


if __name__ == "__main__":
    unittest.main()
