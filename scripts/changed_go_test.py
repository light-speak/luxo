"""Exercise impact selection without invoking the Go toolchain."""

import unittest

from changed_go import select_packages


class TestChangedGo(unittest.TestCase):
    def test_follows_production_imports_then_tests_without_propagating_tests(self):
        graph = {
            "pkg/token": ([], []),
            "pkg/lexer": (["pkg/token"], []),
            "pkg/parser": (["pkg/lexer"], []),
            "pkg/lsp": ([], ["pkg/parser"]),
            "cmd/luxo-lsp": (["pkg/lsp"], []),
            "pkg/formatter": ([], ["pkg/token"]),
        }
        selected = select_packages(["pkg/token/token.go"], graph)
        self.assertEqual(
            set(selected), {"pkg/token", "pkg/lexer", "pkg/parser", "pkg/lsp", "pkg/formatter"}
        )
        self.assertIn("pkg/parser", selected["pkg/lsp"])
        self.assertIn("pkg/lexer", selected["pkg/parser"])

    def test_test_changes_only_select_their_own_package(self):
        graph = {
            "pkg/lux/pg": ([], []),
            "pkg/codegen": ([], ["pkg/lux/pg"]),
            "cmd/luxo": (["pkg/lux/pg"], []),
            "tests/sdk-interop": ([], []),
        }
        selected = select_packages(["pkg/lux/pg/db_test.go"], graph)
        self.assertEqual(set(selected), {"pkg/lux/pg"})
        self.assertIn("test", selected["pkg/lux/pg"])

    def test_runtime_test_change_does_not_propagate_with_unrelated_source_changes(self):
        graph = {
            "pkg/lsp": ([], []),
            "pkg/lux/pg": ([], []),
            "pkg/codegen": ([], []),
            "cmd/luxo": ([], []),
            "tests/sdk-interop": ([], []),
        }
        selected = select_packages(["pkg/lsp/server.go", "pkg/lux/pg/db_test.go"], graph)
        self.assertEqual(set(selected), {"pkg/lsp", "pkg/lux/pg"})

    def test_production_changes_keep_precedence_over_tests_in_same_package(self):
        graph = {"pkg/lsp": ([], []), "cmd/luxo-lsp": (["pkg/lsp"], [])}
        selected = select_packages(["pkg/lsp/a_test.go", "pkg/lsp/z.go", "pkg/lsp/z.go"], graph)
        self.assertEqual(set(selected), {"pkg/lsp", "cmd/luxo-lsp"})
        self.assertIn("source", selected["pkg/lsp"])

    def test_runtime_changes_select_tests_that_compile_generated_programs(self):
        graph = {
            "internal/wire": ([], []),
            "pkg/lux/codec": (["internal/wire"], []),
            "pkg/codegen": ([], []),
            "cmd/luxo": ([], []),
            "tests/sdk-interop": ([], []),
            "pkg/unrelated": (["pkg/codegen"], []),
        }
        selected = select_packages(["internal/wire/header.go"], graph)
        self.assertEqual(
            set(selected),
            {"internal/wire", "pkg/lux/codec", "pkg/codegen", "cmd/luxo", "tests/sdk-interop"},
        )
        self.assertIn("pkg/lux/codec", selected["pkg/codegen"])
        self.assertIn("generated", selected["pkg/codegen"])

    def test_root_runtime_package_selects_generated_tests(self):
        graph = {
            "pkg/lux": ([], []),
            "pkg/codegen": ([], []),
            "cmd/luxo": ([], []),
            "tests/sdk-interop": ([], []),
        }
        selected = select_packages(["pkg/lux/context.go"], graph)
        self.assertEqual(set(selected), set(graph))

    def test_native_rpc_benchmark_compiles_the_affected_runtime(self):
        graph = {
            "pkg/lux/rpc": ([], []),
            "pkg/codegen": ([], []),
            "cmd/luxo": ([], []),
            "tests/sdk-interop": ([], []),
            "scripts/benchrun": ([], []),
        }
        selected = select_packages(["pkg/lux/rpc/server.go"], graph)
        self.assertEqual(set(selected), set(graph))
        self.assertIn("benchmark", selected["scripts/benchrun"])

    def test_release_guard_reads_cli_root_without_importing_it(self):
        graph = {"cmd/luxo": ([], []), "scripts": ([], [])}
        self.assertEqual(
            set(select_packages(["cmd/luxo/root.go"], graph)), {"cmd/luxo", "scripts"}
        )
        self.assertEqual(set(select_packages(["cmd/luxo/deploy.go"], graph)), {"cmd/luxo"})

    def test_lsp_change_stays_out_of_codegen(self):
        graph = {
            "pkg/lsp": ([], []),
            "cmd/luxo-lsp": (["pkg/lsp"], []),
            "pkg/codegen": ([], []),
            "cmd/luxo": (["pkg/codegen"], []),
            "tests/sdk-interop": (["pkg/codegen"], []),
        }
        selected = select_packages(["pkg/lsp/server.go"], graph)
        self.assertEqual(set(selected), {"pkg/lsp", "cmd/luxo-lsp"})

    def test_missing_import_or_generated_consumer_requires_full_checks(self):
        for graph, path in (
            ({"pkg/lsp": (["pkg/deleted"], [])}, "pkg/lsp/server.go"),
            ({"pkg/lsp": ([], ["pkg/deleted"])}, "pkg/lsp/server.go"),
            ({"pkg/lux": ([], [])}, "pkg/lux/context.go"),
        ):
            with self.subTest(graph=graph):
                self.assertIsNone(select_packages([path], graph))

    def test_has_no_silent_fallback_for_unclassified_files(self):
        graph = {"pkg/lsp": ([], []), "pkg/codegen": ([], [])}
        for path in (
            "README.md",
            "go.mod",
            ".github/workflows/test.yml",
            "packages/react/src/index.ts",
            "pkg/lux/cache/redis/rate_limit.lua",
            "pkg/codegen/testdata/encryption/contract_test.go",
            "pkg/deleted/old.go",
            "",
            "/pkg/lsp/server.go",
            "./pkg/lsp/server.go",
            "pkg/../pkg/lsp/server.go",
            "pkg//lsp/server.go",
            "pkg\\lsp\\server.go",
            "pkg/lsp/server\n.go",
            "pkg/lsp/.ignored.go",
            "pkg/lsp/_ignored.go",
        ):
            with self.subTest(path=path):
                self.assertIsNone(select_packages(["pkg/lsp/server.go", path], graph))

    def test_sdk_template_requires_an_active_owner(self):
        owner = "tests/sdk-interop"
        template = owner + "/server.go.txt"
        graph = {owner: ([], []), "pkg/c": ([owner], [])}
        self.assertIsNone(select_packages([template], graph))
        self.assertIsNone(select_packages([template], {}, {template: {owner}}))
        self.assertIsNone(select_packages([template], {}, production_inputs={template}))
        for other in ("pkg/c/server.go.txt", owner + "/nested/server.go.txt", owner + "/../server.go.txt"):
            self.assertIsNone(select_packages([other], graph, {other: {owner}}, {other}))
        self.assertEqual(set(select_packages([template], graph, {template: {owner}})), {owner})
        both = select_packages([template], graph, {template: {owner}}, {template})
        self.assertEqual(set(both), {owner, "pkg/c"})

    def test_empty_change_list_has_no_go_impact(self):
        self.assertEqual(select_packages([], {}), {})


if __name__ == "__main__":
    unittest.main()
