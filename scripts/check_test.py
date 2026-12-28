"""Exercise the developer entry point against a real Git index and Go graph."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parent


class CheckTest(unittest.TestCase):
    def setUp(self):
        scratch = SCRIPTS.parent / ".tmp"
        scratch.mkdir(exist_ok=True)
        tmp = tempfile.TemporaryDirectory(dir=scratch)
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(GOWORK="off", GOPROXY="off", GIT_CONFIG_GLOBAL=os.devnull)
        # CI installs gocyclo in the lint job only. The real shared gate is
        # exercised separately by the quality fixtures, including tool failure.
        self.tools = self.root / ".tmp/bin"
        self.tools.mkdir(parents=True)
        self.env["PATH"] = str(self.tools) + os.pathsep + self.env["PATH"]
        self.write(".tmp/bin/gocyclo", "#!/bin/sh\n[ \"$1\" = -over ] && [ \"$2\" = 25 ]\n")
        (self.tools / "gocyclo").chmod(0o700)
        self.git("init", "-q")
        self.write(".gitignore", ".tmp/\n")
        self.write("README.md", "initial\n")
        self.write("go.mod", "module example.org/check\n\ngo 1.23\n")
        self.write("pkg/a/a.go", "package a\n\nconst X = 1\n")
        self.write("pkg/b/b.go", 'package b\n\nimport "example.org/check/pkg/a"\n\nconst Y = a.X\n')
        self.write("pkg/c/c.go", "package c\n")
        self.write("cmd/luxo/go.mod", "module example.org/check/cmd/luxo\n\ngo 1.23\n")
        self.write("cmd/luxo/main.go", 'package main\n\nimport _ "example.org/check/pkg/b"\n\nfunc main() {}\n')
        self.write("scripts/example.go", "package scripts\n")
        for name in ("check", "pre-commit", "check-go.sh", "changed_go.py", "changed_sdk.py"):
            shutil.copy(SCRIPTS / name, self.root / "scripts")
        self.git("add", ".")
        self.base = self.git("write-tree")
        self.env.update(GIT_AUTHOR_NAME="fixture", GIT_COMMITTER_NAME="fixture",
                        GIT_AUTHOR_EMAIL="test@example.invalid", GIT_COMMITTER_EMAIL="test@example.invalid")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.base, "-m", "initial"))

    def write(self, path, content):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(content)

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.root, env=self.env, text=True).strip()

    def check(self, *args, hook=False, fail=False):
        entry = "pre-commit" if hook else "check"
        result = subprocess.run(["./scripts/" + entry, *args], cwd=self.root, env=self.env,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.assertEqual(result.returncode != 0, fail, result.stdout)
        return result.stdout

    def test_worktree_includes_untracked_and_cross_module_dependents(self):
        self.write("pkg/a/new.go", "package a\n")
        plan = self.check("--base", self.base, "--plan")
        for path in ("./pkg/a", "./pkg/b", "./cmd/luxo"):
            self.assertIn(path, plan)
        self.assertIn("imports pkg/a", plan)
        self.assertNotIn("./pkg/c", plan)
        self.assertNotIn("pnpm", plan)
        self.assertNotIn("lint.sh", plan)
        self.assertFalse((self.root / "go.work").exists())

    def test_single_test_change_and_failure_propagation(self):
        self.write("pkg/a/a_test.go", 'package a\n\nimport "testing"\n\nfunc TestA(t *testing.T) { t.Fatal("check failed") }\n')
        plan = self.check("--base", self.base, "--plan")
        self.assertIn("go test", plan)
        self.assertNotIn("./pkg/b", plan)
        self.assertIn("check failed", self.check("--base", self.base, fail=True))

    def test_unpublished_split_modules_are_bound_to_this_checkout(self):
        candidate = "1.0.0-test.1"
        prefix = "github.com/light-speak/luxo"
        self.write("VERSION", candidate + "\n")
        self.write("go.mod", f"module {prefix}\n\ngo 1.23\n")
        self.write("cmd/luxo/go.mod", f"module {prefix}/cmd/luxo\n\ngo 1.23\n\nrequire {prefix} v{candidate}\n")
        self.write("cmd/luxo/main.go", f'package main\n\nimport _ "{prefix}/pkg/b"\n')
        self.write("pkg/b/b.go", f'package b\n\nimport "{prefix}/pkg/a"\n\nconst Y = a.X\n')
        self.write("scripts/check-node.sh", "exit 0\n")
        self.write("packages/client/package.json", "{}")
        self.write("packages/react/package.json", "{}")
        self.write(".tmp/bin/pnpm", "#!/bin/sh\ngo list -m all\n")
        (self.tools / "pnpm").chmod(0o700)
        self.git("add", ".")
        self.write("pkg/a/a.go", "package a\n\nconst X = 9\n")
        self.write("packages/vite-plugin/src/fixture.ts", "")
        self.assertIn(prefix + "/cmd/luxo", self.check("--base", self.git("write-tree")))
        self.assertFalse((self.root / "go.work").exists())
        self.assertFalse((self.root / "go.work.sum").exists())

    def test_hook_validates_index_not_unstaged_edits(self):
        self.write("pkg/a/a.go", "package a\nconst X=2\n")
        self.git("add", "pkg/a")
        self.write("pkg/a/a.go", "package a\n\nconst X = 3\n")
        self.assertIn("gofmt", self.check(hook=True, fail=True))
        self.assertIn("X=2", self.git("show", ":pkg/a/a.go"))
        self.assertIn("X = 3", (self.root / "pkg/a/a.go").read_text())
        self.git("add", "pkg/a")
        self.write("pkg/a/a.go", "invalid\n")
        staged = self.check(hook=True)
        self.assertIn("go vet", staged)
        self.assertNotIn("go test", staged)
        self.assertIn("go mod tidy -diff", staged)

    def test_default_includes_staged_and_unstaged_and_deduplicates_checks(self):
        self.write("scripts/check_test.py", "# docs\n")
        self.git("add", "scripts/check_test.py")
        self.write("scripts/example.go", "package scripts\n\nconst Version = 2\n")
        self.write("pkg/a/a.go", "package a\n\nconst X = 4\n")
        plan = self.check("--plan")
        self.assertIn("3 changed paths", plan)
        self.assertIn("./cmd/luxo", plan)
        tests = [line for line in plan.splitlines() if "go test " in line]
        self.assertEqual(sum("./scripts" in line for line in tests), 1, plan)
        self.assertEqual(sum("./pkg/a" in line for line in tests), 1, plan)

    def test_hook_loads_the_staged_selector(self):
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        self.git("add", "pkg/a")
        self.write("scripts/changed_go.py", "uncommitted syntax error\n")
        self.write("scripts/changed_sdk.py", "uncommitted syntax error\n")
        self.assertIn("./pkg/b", self.check(hook=True))

    def test_exact_index_excludes_ignored_sources(self):
        self.write(".git/info/exclude", "pkg/a/local.go\n")
        self.write("pkg/a/local.go", "package a\n\nconst local = 4\n")
        self.write("pkg/a/a.go", "package a\n\nconst X = local\n")
        self.git("add", "pkg/a/a.go")
        self.check("--static")
        self.assertIn("undefined: local", self.check(hook=True, fail=True))
        self.assertTrue((self.root / "pkg/a/local.go").exists())

    def test_new_package_is_checked_outside_the_usual_directories(self):
        self.write("tools/example/main.go", "package main\n\nfunc main() { undefined() }\n")
        self.assertIn("./tools/example", self.check("--plan"))
        self.assertIn("undefined", self.check("--static", fail=True))
        self.assertIn("./tools/example", self.check("--plan", "--all"))

    def test_platform_sources_still_get_static_checks(self):
        self.write("tests/sdk-interop/probe.go", "package interop\n")
        self.write("tests/sdk-interop/scoped.go", "//go:build ignore\n\npackage interop\n\nconst Z=43\n")
        self.git("add", "tests")
        self.assertIn("tests/sdk-interop/scoped.go", self.check(hook=True, fail=True))

    def test_focused_checks_never_claim_success_for_an_empty_selection(self):
        self.write("pkg/a/a_test.go", 'package a\n\nimport "testing"\n\nfunc TestGood(t *testing.T) {}\n')
        self.write("packages/react/src/use-query.ts", "")
        self.assertNotIn("pnpm", self.check("--run", "^TestGood$", "--plan"))
        self.assertIn("TestGood", self.check("--run", "^TestGood$"))
        self.assertIn("No matching", self.check("--run", "^TestMissing$", fail=True))
        self.write("pkg/a/comment_test.go", "package a\n\n// TestMention appears only in a comment.\n")
        mention = self.check("--run", "^TestMention$", fail=True)
        self.assertIn("go vet ./pkg/a", mention)
        self.assertIn("No matching", mention)
        self.write("pkg/a/a_test.go", 'package a\n\nimport "testing"\n\nfunc TestParent(t *testing.T) {\n\tt.Run("child", func(t *testing.T) {})\n\tt.SkipNow()\n}\n')
        self.assertIn("No matching", self.check("--run", "^TestParent$", fail=True))
        self.check("--run", "Test", "--static", fail=True)
        self.check("--run", "TestGood/Absent", fail=True)
        self.write("affects.all", "")
        self.check("--run", "Test", fail=True)

    def test_exact_test_name_checks_only_matching_internal_and_external_packages(self):
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        self.write("pkg/a/focus_test.go", 'package a\n\nimport "testing"\n\n'
                   'func /* 声明 */ TestFocus(t *testing.T) { t.Log("internal test") }\n')
        self.write("cmd/luxo/focus_test.go", 'package main_test\n\nimport "testing"\n\n'
                   'func TestFocus(t *testing.T) { t.Log("external test") }\n')
        self.write("pkg/b/other_test.go", 'package b\n\n'
                   'const example = `func TestFocused(t *testing.T) {}`\n\nvar _ = undefined\n')
        plan = self.check("--run", "^TestFocus$", "--plan")
        go_commands = [line for line in plan.splitlines() if "go vet " in line or "go test " in line]
        self.assertIn("  [.] go vet ./cmd/luxo ./pkg/a", go_commands)
        self.assertIn("-vet=off", plan)
        self.assertNotIn("./pkg/b", "\n".join(go_commands))
        output = self.check("--run", "^TestFocus$")
        self.assertEqual(output.count("--- PASS: TestFocus"), 2, output)
        self.assertIn("undefined", self.check("--run", "^Test(Focus)$", fail=True))
        self.assertIn("undefined", self.check(fail=True))

    def test_focused_run_checks_the_requested_name_after_testmain(self):
        test = ('package a\n\nimport "testing"\n\n'
                'func TestRequested(t *testing.T) { t.Fatal("requested assertion failed") }\n')
        self.write("pkg/a/requested_test.go", test)
        self.assertIn("requested assertion failed", self.check("--run", "^TestRequested$", fail=True))
        self.write("pkg/a/main_test.go", 'package a\n\nimport (\n\t"flag"\n\t"os"\n\t"testing"\n)\n\n'
                   'func TestMain(m *testing.M) {\n'
                   '\tflag.Parse()\n'
                   '\tif err := flag.Set("test.run", "^TestOther$"); err != nil {\n\t\tpanic(err)\n\t}\n'
                   '\tos.Exit(m.Run())\n}\n\n'
                   'func TestOther(t *testing.T) {}\n')
        output = self.check("--run", "^TestRequested$", fail=True)
        self.assertIn("--- PASS: TestOther", output)
        self.assertIn("No matching Go tests completed", output)

    def test_selected_go_tests_reuse_the_explicit_vet_check(self):
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        plan = self.check("--plan")
        self.assertIn("go vet ./cmd/luxo ./pkg/a ./pkg/b", plan)
        self.assertIn("go test -vet=off -cover", plan)

    def test_branch_base_and_symlinks(self):
        self.write("pkg/a/a_test.go", "package a\n")
        self.git("add", ".")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "next"))
        self.assertIn("No changes", self.check("--plan"))
        self.assertIn("./pkg/a", self.check("--base", "HEAD~1", "--plan"))
        (self.root / "alias.go").symlink_to("pkg/a/a.go")
        self.check("--plan", fail=True)

    def test_focused_run_needs_a_passing_leaf(self):
        source = ('package a\n\nimport "testing"\n\nfunc TestGroup(t *testing.T) {\n'
                  '\tt.Run("remote", func(t *testing.T) {\n'
                  '\t\tt.Run("service", func(t *testing.T) { t.Skip() })\n'
                  '\t})\n}\n')
        self.write("pkg/a/group_test.go", source)
        self.assertIn("No matching", self.check("--run", "^TestGroup$", fail=True))
        self.write("pkg/a/group_test.go", source.replace("t.Skip()", "t.Log(42)"))
        self.assertIn("TestGroup/remote/service", self.check("--run", "^TestGroup$"))
        skipped = source.replace("t.Skip()", "t.Log(42)").replace("\n\t})", "\n\t\tt.Skip()\n\t})")
        self.write("pkg/a/group_test.go", skipped)
        self.assertIn("No matching", self.check("--run", "^TestGroup$", fail=True))

    def test_go_flags_cannot_hide_a_failing_case(self):
        self.write("pkg/a/local_test.go", '//go:build local && fixture\n\npackage a\n\nimport "testing"\n\n'
                   'func TestLocal(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip()\n\t}\n\tt.Fatal("must run")\n}\n')
        for flag in ("-run=NoMatch", "'--test.skip=TestLocal'", "-list=.", "-c", "-count=0", "-short"):
            with self.subTest(flag=flag):
                self.env["GOFLAGS"] = "-p=1 '-tags=local fixture' " + flag
                self.assertIn("must run", self.check(fail=True))
                self.assertFalse((self.root / "a.test").exists())

    def test_persisted_go_filters_and_alternate_sources_are_ignored(self):
        self.write("pkg/a/local_test.go", 'package a\n\nimport "testing"\n\nfunc TestA(t *testing.T) { t.Fatal("source on disk") }\n')
        self.write(".tmp/replacement.go", "package a\n")
        mapping = {str(self.root / "pkg/a/local_test.go"): str(self.root / ".tmp/replacement.go")}
        self.write(".tmp/overlay.json", json.dumps({"Replace": mapping}))
        self.env.pop("GOFLAGS", None)
        self.env["GOENV"] = str(self.root / ".tmp/go.env")
        for flag in ("-run=NoMatch", "-overlay=" + str(self.root / ".tmp/overlay.json")):
            with self.subTest(flag=flag):
                self.write(".tmp/go.env", "GOFLAGS=" + flag + "\n")
                self.assertIn("source on disk", self.check(fail=True))

    def test_unavailable_checker_and_skipped_test_fail(self):
        self.write("pkg/a/a_test.go", 'package a\n\nimport "testing"\n\nfunc TestSkip(t *testing.T) { t.Skip() }\n')
        self.assertIn("No matching", self.check("--run", "^TestSkip$", fail=True))
        self.write(".tmp/bin/gocyclo", "#!/bin/sh\nexit 1\n")
        self.assertIn("gocyclo", self.check("--static", fail=True))

    def test_doc_and_react_do_not_start_unrelated_suites(self):
        self.write("README.md", "update\n")
        plan = self.check("--base", self.base, "--plan")
        self.assertIn("TestQuickStart", plan)
        self.assertIn("TestREADMEStreamExamples", plan)
        self.assertNotIn("TestReferenceAPIs", plan)
        self.assertNotIn("lint.sh", plan)
        self.write("packages/react/src/use-query.ts", "")
        mixed = self.check("--base", self.base, "--plan")
        self.assertIn("TestQuickStart", mixed)
        self.assertIn("packages/react", mixed)
        self.assertIn("pnpm test", mixed)
        for unwanted in ("dart analyze", "gradle", "go vet", "./pkg/codegen", "lint.sh"):
            self.assertNotIn(unwanted, mixed)

    def test_reference_and_editor_inputs_select_executable_examples(self):
        self.write("docs/reference.zh.md", "sample")
        plan = self.check("--plan")
        self.assertIn("TestReferenceAPIsCheckGenerateAndBuild", plan)
        self.assertNotIn("TestREADMEStreamExamples", plan)
        self.write("editors/vscode/examples/demo.luxo", "sample")
        self.write("editors/vscode/examples/luxo.cache.json", "{}")
        plan = self.check("--plan")
        for name in ("TestEditorDemo", "TestEditorDemoCacheCatalog", "TestCloneFilesRealParserCorpora",
                     "TestCompilerCorporaParseIndependently", "npm test"):
            self.assertIn(name, plan)
        self.assertEqual(sum("./cmd/luxo" in line for line in plan.splitlines() if "go test " in line), 1)
        self.assertNotIn("lint.sh", plan)

    def test_delete_and_invalid_base(self):
        (self.root / "pkg/c/c.go").unlink()
        self.assertIn("lint.sh", self.check("--base", self.base, "--plan"))
        self.check("--base", "not-a-revision", fail=True)
        self.check("--base", self.base, "--staged", fail=True)

    def test_unknown_input_expands_and_clean_tree_is_empty(self):
        self.assertIn("No changes", self.check("--base", self.base))
        self.check("--run", "Test", fail=True)
        self.write("other path/untested\nname", "")
        self.assertIn("lint.sh", self.check("--base", self.base, "--plan"))
        self.assertIn("lint.sh", self.check("--all", "--plan"))

    def test_consumer_readmes_and_untested_inputs(self):
        self.write("packages/react/README.md", "consumer sample")
        self.assertIn("[packages/react] pnpm test", self.check("--plan"))
        self.write("scripts/new.sh", "unclassified")
        self.assertIn("lint.sh", self.check("--plan"))

    def test_ci_tooling_is_checked_by_the_workflow_tests(self):
        self.write(".github/workflows/test.yml", "name: Tests")
        self.write("scripts/verified_merge.py", "pass")
        plan = self.check("--plan")
        self.assertIn("go test ./scripts -count=1", plan)
        self.assertNotIn("lint.sh", plan)
        self.assertNotIn("pnpm", plan)

    def test_mixed_go_and_sdk_inputs_retain_both_checks(self):
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        self.write("packages/client/package.json", "{}")
        plan = self.check("--plan")
        self.assertIn("./pkg/b", plan)
        self.assertIn("packages/react", plan)
        self.assertIn("TestSDKCandidateVersions", plan)
        self.assertIn("scripts/check-node.sh", plan)

    def test_editor_checks_use_the_checkout_language_server(self):
        self.write("editors/vscode/extension.js", "")
        plan = self.check("--plan")
        self.assertIn("./cmd/luxo-lsp", plan)
        self.assertIn("LUXO_TEST_LSP_BINARY", plan)
        self.assertIn("npm test", plan)

    def test_vite_inherits_only_this_checkout_workspace(self):
        self.write("packages/vite-plugin/src/service.ts", "")
        self.write(".tmp/bin/pnpm", (
            "#!/bin/sh\n"
            "test -f \"$GOWORK\" && grep 'cmd/luxo' \"$GOWORK\" || exit 8\n"
        ))
        (self.tools / "pnpm").chmod(0o700)
        self.write("scripts/check-node.sh", "exit 0\n")
        self.write("packages/client/package.json", "{}")
        self.write("packages/react/package.json", "{}")
        self.git("add", "scripts/check-node.sh", "packages/client", "packages/react")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "deps"))
        self.assertIn("cmd/luxo", self.check())

    def test_independent_modules_are_checked_in_their_own_context(self):
        self.write("tests/go-consumer/go.mod", "module test.org/consumer\n")
        self.write("tests/go-consumer/origin/user.luxo", "")
        self.write("benchmark/compare/go.mod", "module test.org/benchmark\n")
        self.write("benchmark/compare/tool/tool.go", "package tool\n")
        self.write("benchmark/compare/postgres/contract/go.mod", "module test.org/contract\n")
        self.write("benchmark/compare/microservices/kitex/go.mod", "module test.org/kitex\n")
        plan = self.check("--plan")
        self.assertIn("./cmd/luxo", plan)
        self.assertIn("luxo gen", plan)
        self.assertIn("benchmark/compare/stage_release.py --worktree", plan)
        self.assertIn("GOWORK=off go run -mod=readonly ./cmd/generate", plan)
        for directory in ("benchmark/compare", "benchmark/contract", "benchmark/compare/microservices/kitex"):
            self.assertIn(f"/{directory}] GOWORK=off go vet -mod=readonly ./...", plan)
            self.assertIn(f"/{directory}] GOWORK=off go test -mod=readonly -vet=off ./...", plan)
        self.assertNotIn("lint.sh", plan)

    def test_microservice_only_change_does_not_build_unrelated_fixtures(self):
        self.write("benchmark/compare/microservices/kitex/go.mod", "module test.org/kitex\n")
        plan = self.check("--plan")
        self.assertIn("/compare/microservices/kitex] GOWORK=off go vet -mod=readonly ./...", plan)
        self.assertIn("/compare/microservices/kitex] GOWORK=off go test -mod=readonly", plan)
        self.assertNotIn("go run", plan)

    def test_unknown_nested_modules_fail_before_selecting_checks(self):
        module = "pkg/a/nested/go.mod"
        diagnostic = "Declare local and CI checks for Go modules: 'pkg/a/nested'"
        self.write(".tmp/cache/go.mod", "module ignored.example/cache\n")
        self.assertIn("No changes", self.check("--plan"))
        self.write(module, "module test.org/nested\n")
        self.assertIn(diagnostic, self.check("--plan", fail=True))
        self.check("--module-layout")
        self.git("add", module)
        self.assertIn(diagnostic, self.check("--module-layout", fail=True))
        (self.root / module).unlink()
        self.assertNotIn(diagnostic, self.check("--plan"))
        self.assertIn(diagnostic, self.check("--staged", "--static", "--plan", fail=True))

    def test_module_layout_rejects_options_to_run_checks(self):
        self.check("--module-layout")
        for options in (("--run", "^TestMissing$"), ("--all",), ("--static",)):
            with self.subTest(options=options):
                self.assertIn("cannot be combined", self.check("--module-layout", *options, fail=True))

    def test_hook_rejects_invalid_go_in_an_independent_consumer(self):
        self.write("tests/go-consumer/service/user/resolver/resolver.go", "package resolver\nfunc broken(")
        self.git("add", "tests/go-consumer")
        self.assertIn("gofmt", self.check(hook=True, fail=True))

    def test_embedded_go_testdata_belongs_to_its_test_package(self):
        self.write("pkg/a/handler_test.go", 'package a\n\nimport _ "embed"\n\n'
                   '//go:embed testdata/case/contract_test.go\nvar source string\n')
        self.git("add", "pkg/a")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "embed"))
        self.write("pkg/a/testdata/case/contract_test.go", "package service\n")
        plan = self.check("--plan")
        self.assertIn("./pkg/a", plan)
        self.assertNotIn("./pkg/b", plan)
        self.assertNotIn("lint.sh", plan)
        self.write("pkg/a/testdata/case/other_test.go", "package service\n")
        self.assertIn("lint.sh", self.check("--plan"))

    def test_licenses_and_benchmark_guide_run_the_release_checks(self):
        for path in ("packages/client/NOTICE", "pkg/lux/pg/NOTICE", "LICENSE", "benchmark/compare/README.md"):
            self.write(path, "fixture")
            plan = self.check("--plan")
            self.assertIn("TestReleaseLicenses", plan)
            self.assertNotIn("pnpm", plan)
            self.assertNotIn("lint.sh", plan)

    def test_kotlin_fixture_only_runs_the_kotlin_consumer(self):
        self.write("tests/sdk-interop/kotlin/build.gradle.kts", "fixture")
        plan = self.check("--plan")
        self.assertIn("tests/sdk-interop/kotlin", plan)
        self.assertIn("gradle", plan)
        self.assertIn("go run ./tests/sdk-interop", plan)
        for command in ("pnpm", "dart", "lint.sh"):
            self.assertNotIn(command, plan)

    def test_mobile_examples_check_the_generated_endpoints_without_go_suites(self):
        for file in ("packages/dart/lib/src/codegen.dart", "packages/kotlin/src/main/kotlin/com/luxo/client/Codegen.kt"):
            self.write(file, "// Test the default endpoint\n")
            plan = self.check("--plan")
            self.assertIn("TestSDKLocalEndpointsMatchScaffold", plan)
            self.assertIn("TestDartREADMEGeneratedClientQuickStart", plan)
            self.assertNotIn("scripts/lint.sh", plan)
            (self.root / file).unlink()

    def test_node_and_editor_workflow_checks_do_not_require_all_go_packages(self):
        self.write("scripts/check-node.sh", "exit 0\n")
        self.write(".github/workflows/vscode.yml", "name: Editor\n")
        plan = self.check("--plan")
        self.assertIn("go test ./scripts -count=1", plan)
        self.assertIn("sh scripts/check-node.sh", plan)
        self.assertNotIn("lint.sh", plan)

    def test_dart_node_tests_check_the_runtime(self):
        self.write("packages/dart/lib/src/int64.dart", "")
        plan = self.check("--plan")
        self.assertIn("sh scripts/check-node.sh", plan)
        self.assertIn("-p node -c dart2js", plan)
        self.assertNotIn("pnpm", plan)

    def test_runtime_executes_the_generated_consumers_without_stale_go_cache(self):
        for directory in ("pkg/lux", "pkg/codegen", "tests/sdk-interop"):
            self.write(directory + "/fixture.go", "package fixture\n")
        plan = self.check("--plan")
        self.assertIn("./pkg/codegen", plan)
        self.assertIn("-count=1", plan)

    def test_transitive_sdk_checks_are_explicit_and_not_repeated(self):
        for directory in ("pkg/lsp", "tests/sdk-interop"):
            self.write(directory + "/fixture.go", 'package fixture\n\nimport _ "example.org/check/pkg/a"\n')
        self.git("add", ".")
        baseline = self.git("write-tree")
        self.write("pkg/a/a.go", "package a\n\nconst X = 7\n")
        plan = self.check("--plan", "--base", baseline)
        self.assertIn("SDK interoperability", plan)
        self.assertIn("VS Code", plan)
        self.assertNotIn("gradle", plan)
        self.assertNotIn("npm test", plan)
        expanded = self.check("--plan", "--base", baseline, "--all")
        for actual in ("src/go-consumer.test.ts", "test/go_interop_test.dart", "[editors/vscode]"):
            self.assertEqual(expanded.count(actual), 1, expanded)
        self.assertEqual(expanded.count("go run ./tests/sdk-interop -run"), 4)
        self.write("pkg/a/a.go", "package a\n\nconst X = 1\n")
        self.write("cmd/luxo/main.go", "package main\n\nfunc main() {}\n")
        other = self.check("--plan", "--base", baseline, "--all")
        for unrelated in ("gradle", "go_interop_test.dart", "npm test"):
            self.assertNotIn(unrelated, other)

    def test_benchmark_runner_reads_pinned_test_files_outside_the_import_graph(self):
        self.write("scripts/benchrun/linked.go", 'package benchrun\n\nconst fixture = "a_test.go"\n')
        self.git("add", "scripts/benchrun")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "runner"))
        self.write("pkg/a/a_test.go", "package a\n")
        self.assertIn("./scripts/benchrun", self.check("--plan"))
        self.assertNotIn("./pkg/b", self.check("--plan"))

    def test_test_filename_suffix_does_not_select_the_benchmark_runner(self):
        self.write("scripts/benchrun/linked.go", 'package benchrun\n\nconst fixture = "event_contract_test.go"\n')
        self.git("add", "scripts/benchrun")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "runner"))
        self.write("pkg/a/contract_test.go", "package a\n")
        self.assertNotIn("./scripts/benchrun", self.check("--plan"))


if __name__ == "__main__":
    unittest.main()
