"""Exercise the developer entry point against a real Git index and Go graph."""

import json
import os
from pathlib import Path
import shutil
import socket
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
        self.write("cmd/luxo/go.mod", "module example.org/check/cmd/luxo\n\ngo 1.23\n\n"
                   "require example.org/check v0.0.0\n")
        self.write("cmd/luxo/main.go", 'package main\n\nimport _ "example.org/check/pkg/b"\n\nfunc main() {}\n')
        self.write("scripts/example.go", "package scripts\n")
        for name in ("check", "pre-commit", "check-go.sh", "changed_go.py", "changed_sdk.py"):
            shutil.copy(SCRIPTS / name, self.root / "scripts")
        shutil.copytree(SCRIPTS / "testfocus", self.root / "scripts/testfocus")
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

    def test_split_module_needs_its_own_requirements_for_sources_and_tests(self):
        prefix = "github.com/light-speak/luxo"
        plugin = prefix + "/pkg/lux/nats"
        version = "1.0.0-test.1"
        self.write("VERSION", version + "\n")
        self.write("go.mod", f"module {prefix}\n\ngo 1.23\n")
        self.write("pkg/b/b.go", "package b\n")
        self.write("pkg/lux/nats/go.mod", f"module {plugin}\n\ngo 1.23\n")
        self.write("pkg/lux/nats/nats.go", "package nats\n")
        manifest = f"module {prefix}/cmd/luxo\n\ngo 1.23\n\nrequire {prefix} v{version}\n"
        self.write("cmd/luxo/go.mod", manifest)
        self.write("cmd/luxo/main.go", f'package main\n\nimport _ "{prefix}/pkg/a"\n\nfunc main() {{}}\n')
        self.git("add", ".")
        base = self.git("write-tree")
        self.git("update-ref", "HEAD", self.git("commit-tree", base, "-p", "HEAD", "-m", "split modules"))
        for filename in ("extra.go", "extra_test.go"):
            with self.subTest(filename=filename):
                file = "cmd/luxo/" + filename
                self.write(file, f'package main\n\nimport _ "{plugin}"\n')
                self.git("add", file)
                self.assertIn(plugin, self.check(fail=True))
                self.write("cmd/luxo/go.mod", manifest + f"require {plugin} v{version}\n")
                self.assertIn(plugin, self.check("--staged", "--static", fail=True))
                self.write("cmd/luxo/go.mod", manifest)
                self.write(file, f'package main\n\nimport _ "{prefix}/pkg/b"\n')
                self.git("add", file)
                self.assertIn("-mod=readonly", self.check("--staged", "--static"))
                self.assertFalse((self.root / "cmd/luxo/go.sum").exists())
                self.assertEqual((self.root / "cmd/luxo/go.mod").read_text(), manifest)
                (self.root / file).unlink()
                self.git("add", "cmd/luxo")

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

    def test_deleted_platform_file_is_checked_on_its_target(self):
        goos = "windows" if os.name != "nt" else "linux"
        impl = f"pkg/a/impl_{goos}.go"
        self.write(impl, "package a\n\nconst platformValue = 1\n")
        self.write(f"pkg/a/use_{goos}.go", "package a\n\nconst Value = platformValue\n")
        self.git("add", "pkg/a")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "platform"))
        self.git("rm", impl)
        self.assertIn(f"GOOS={goos}", self.check("--staged", "--plan"))
        self.assertIn("undefined: platformValue", self.check(hook=True, fail=True))

    def test_quick_runs_only_edited_go_tests_in_each_package(self):
        old = '''package a

import "testing"

func TestUnrelated(t *testing.T) { t.Fatal("unrelated test ran") }
func TestChanged(t *testing.T) {
	t.Fatal("old test ran")
}
'''
        self.write("pkg/a/a_test.go", old)
        self.git("add", "pkg/a/a_test.go")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "tests"))
        base = self.git("rev-parse", "HEAD")
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        self.write("pkg/a/a_test.go", old.replace('t.Fatal("old test ran")', 'if X != 2 {\n\t\tt.Fatal(X)\n\t}'))
        self.git("add", "pkg/a/a_test.go")
        self.write("pkg/c/c_test.go", 'package c_test\n\nimport "testing"\n\nfunc TestOther(t *testing.T) {}\n')
        plan = self.check("--quick", "--plan", "--base", base)
        self.assertIn("TestChanged", plan)
        self.assertIn("TestOther", plan)
        for unexpected in ["TestUnrelated", "./pkg/b", "go vet", "pnpm", "-cover"]:
            self.assertNotIn(unexpected, plan)
        output = self.check("--quick")
        self.assertIn("TestChanged", output)
        self.assertIn("TestOther", output)
        self.assertIn("iteration", output)
        self.assertIn("unrelated test ran", self.check(fail=True))

    def test_quick_ignores_literals_and_reports_empty_or_skipped_runs(self):
        source = '''package a
import "testing"
const example = %s
func TestLowercase(t *testing.T) {}
func TestSkipped(t *testing.T) { t.Skip("requires a real service") }
'''
        example = chr(96) + '\nfunc TestPhantom(t *testing.T) {}\n' + chr(96)
        self.write("pkg/a/a_test.go", source % example)
        self.assertNotIn("TestPhantom", self.check("--quick", "--plan"))
        skipped = self.check("--quick", fail=True)
        self.assertIn("TestSkipped", skipped)
        self.assertIn("no passing", skipped.lower())
        self.write("pkg/a/a_test.go", "package a\n\nfunc helper() {}\n")
        self.assertIn("No changed Go tests", self.check("--quick", fail=True))
        self.write("pkg/a/a_test.go", 'package a\nimport "testing"\nfunc TestNew(t *testing.T) { t.Fatal("red signal") }\n')
        self.assertIn("red signal", self.check("--quick", fail=True))

    def test_quick_uses_the_index_and_respects_package_build_tags(self):
        self.assertIn("No changed Go tests", self.check("--quick", fail=True))
        name = "cmd/luxo/cli_test.go"
        original = 'package main\n\nimport "testing"\n\nfunc TestCLI(t *testing.T) {}\n'
        self.write(name, original)
        self.git("add", name)
        self.write(name, original.replace("TestCLI", "TestDirty"))
        self.write("pkg/a/other_test.go", "//go:build ignore\n\npackage a\nfunc TestNever() {}\n")
        staged = self.check("--staged", "--quick")
        self.assertIn("TestCLI", staged)
        self.assertNotIn("TestDirty", staged)
        plan = self.check("--quick", "--plan")
        self.assertIn("TestDirty", plan)
        self.assertNotIn("TestNever", plan)

    def test_quick_ambiguous_external_name_cannot_hide_a_skip(self):
        code = 'package a\n\nimport "testing"\n\nfunc TestBoth(t *testing.T) {}\n'
        self.write("pkg/a/external_test.go", code.replace("package a", "package a_test"))
        self.git("add", "pkg/a/external_test.go")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "outside"))
        self.write("pkg/a/a_test.go", code.replace("{}", "{ t.Skip() }"))
        self.assertIn("Ambiguous", self.check("--quick", fail=True))

    def test_quick_rejects_failures_hidden_by_a_successful_process(self):
        self.write("pkg/a/a_test.go", 'package a\nimport ("os"; "testing")\n'
                   'func TestMain(m *testing.M) { m.Run(); os.Exit(0) }\n'
                   'func TestBoth(t *testing.T) { t.Fatal("hidden failure") }\n')
        self.write("pkg/a/external_test.go", 'package a_test\nimport "testing"\nfunc TestBoth(t *testing.T) {}\n')
        output = self.check("--quick", fail=True)
        self.assertIn("hidden failure", output)
        self.assertIn("TestBoth", output)

    def test_manual_run_allows_passing_internal_and_external_names(self):
        code = 'package a\n\nimport "testing"\n\nfunc TestBoth(t *testing.T) {}\n'
        self.write("pkg/a/a_test.go", code)
        self.write("pkg/a/external_test.go", code.replace("package a", "package a_test"))
        self.assertEqual(self.check("--run", "^TestBoth$").count("--- PASS: TestBoth"), 2)
        self.assertIn("Ambiguous", self.check("--quick", fail=True))

    def test_quick_refuses_to_omit_independent_test_files(self):
        code = 'package a\nimport "testing"\nfunc TestControl(t *testing.T) {}\n'
        self.write("pkg/a/a_test.go", code)
        for directory in ("tests/go-consumer", "benchmark/compare"):
            with self.subTest(directory=directory):
                self.write(directory + "/go.mod", "module example.org/independent\n\ngo 1.23\n")
                name = directory + "/probe_test.go"
                self.write(name, code.replace("{}", '{ t.Fatal("independent") }'))
                output = self.check("--quick", fail=True)
                self.assertIn(name, output)
                self.assertIn("./scripts/check", output)
                self.assertNotIn("=== RUN", output)
                (self.root / name).unlink()

    def test_quick_runs_an_ordinary_test_named_main(self):
        self.write("pkg/a/a_test.go", 'package a\nimport std "testing"\n'
                   'func TestControl(t *std.T) {}\n'
                   'func TestMain(t *std.T) { t.Fatal("main is a test") }\n')
        self.assertIn("main is a test", self.check("--quick", fail=True))

    def test_quick_includes_tests_when_a_build_constraint_changes(self):
        code = 'package a\n\nimport "testing"\n\nfunc TestEnabled(t *testing.T) {}\n'
        self.write("pkg/a/guard_test.go", "//go:build ignore\n\n" + code)
        self.git("add", "pkg/a/guard_test.go")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "tags"))
        self.write("pkg/a/guard_test.go", code)
        self.assertIn("TestEnabled", self.check("--quick"))

    def test_quick_ignores_inactive_packages_but_surfaces_other_errors(self):
        code = 'package a\n\nimport "testing"\n\nfunc TestActive(t *testing.T) {}\n'
        self.write("pkg/a/a_test.go", code)
        self.write("pkg/ignored/tagged_test.go", "//go:build ignore\n\n" + code.replace("Active", "Never"))
        plan = self.check("--quick", "--plan")
        self.assertIn("TestActive", plan)
        self.assertNotIn("TestNever", plan)
        self.write("pkg/ignored/bad_test.go", "package x\n")
        self.write("pkg/ignored/bad2_test.go", "package y\n")
        self.assertIn("found packages", self.check("--quick", "--plan", fail=True))

    def test_staged_git_rules_belong_to_the_snapshot(self):
        self.write("pkg/a/a_test.go", '''package a
import ("os/exec"; "testing")
func TestIgnore(t *testing.T) {
    if exec.Command("git", "check-ignore", "--no-index", "visible.go").Run() == nil {
        t.Fatal("visible file inherited an ignore rule")
    }
    if err := exec.Command("git", "check-ignore", "--no-index", "ignored.go").Run(); err != nil {
        t.Fatalf("staged rule missing: %v", err)
    }
}
''')
        self.write(".gitignore", ".tmp/\nignored.go\n")
        self.git("add", ".gitignore", "pkg/a/a_test.go")
        self.write(".gitignore", ".tmp/\nvisible.go\n")
        self.env.update(GIT_DIR=str(self.root / ".git"), GIT_WORK_TREE=str(self.root))
        original = self.git("write-tree")
        self.assertIn("PASS", self.check("--quick", "--staged"))
        self.assertEqual(self.git("write-tree"), original)

    def test_quick_handles_an_initial_index_and_syntax_errors(self):
        self.git("update-ref", "-d", "HEAD")
        name = "pkg/a/start_test.go"
        self.write(name, 'package a\nimport "testing"\nfunc TestStart(t *testing.T) {}\n')
        self.git("add", name)
        self.assertIn("TestStart", self.check("--quick", "--staged", "--plan"))
        self.assertIn("TestStart", self.check("--quick", "--plan"))
        self.write(name, "package a\nfunc TestStart() {")
        self.assertIn("start_test.go", self.check("--quick", "--plan", fail=True))

    def test_quick_cannot_replace_a_gate_or_manual_selection(self):
        for extra in [["--all"], ["--static"], ["--module-layout"], ["--run", "^TestName$"]]:
            with self.subTest(extra=extra):
                self.assertIn("--quick", self.check("--quick", *extra, fail=True))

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

    def test_skill_quick_start_checks_the_published_cli_without_full_go(self):
        self.write(".agents/skills/luxo/references/quick-start.md", "update\n")
        plan = self.check("--base", self.base, "--plan")
        self.assertIn("TestSkillQuickStartSelectsInstalledCLI", plan)
        self.assertNotIn("outside the local dependency graph", plan)
        self.assertNotIn("lint.sh", plan)

    def test_doc_and_react_do_not_start_unrelated_suites(self):
        self.write("README.md", "update\n")
        plan = self.check("--base", self.base, "--plan")
        self.assertIn("TestQuickStart", plan)
        self.assertIn("TestREADMEStreamExamples", plan)
        self.assertIn("TestReadmeStreamsWithMultipleAuthSubjects", plan)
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

    def test_comparison_executes_untracked_root_tests_and_new_packages(self):
        directory = "benchmark/compare"
        self.write(f"{directory}/go.mod", "module example.org/bench\n\ngo 1.23\n")
        self.write(f"{directory}/cmd/generate/main.go", "package main\n\nfunc main() {}\n")
        script = Path(directory) / "stage_release.py"
        shutil.copy(SCRIPTS.parent / script, self.root / script)
        self.git("add", directory)
        base = self.git("write-tree")
        self.write(f"{directory}/regression_test.go", 'package bench\n\nimport "testing"\n\n'
                   'func TestRegression(t *testing.T) { t.Fatal("root failure") }\n')
        self.assertIn("root failure", self.check("--base", base, fail=True))
        self.write(f"{directory}/tool/tool.go", "package tool\n\nvar Broken = undefinedSymbol\n")
        self.assertIn("undefinedSymbol", self.check("--base", base, "--static", fail=True))
        self.write(f"{directory}/internal/generated/extra.go", "package generated\n")
        self.assertIn("missing staged source: benchmark/compare/internal/generated/extra.go",
                      self.check("--base", base, fail=True))

    def test_echo_fixture_runs_real_generator_without_core_suite(self):
        self.write("benchmark/compare/go.mod", "module test.org/benchmark\n")
        self.git("add", "benchmark/compare")
        self.write("benchmark/compare/fixture/echo.luxo", "api echo() {}\n")
        plan = self.check("--base", self.git("write-tree"), "--plan")
        self.assertIn("go run -mod=readonly ./cmd/generate", plan)
        self.assertIn("benchmark/compare] GOWORK=off go test -mod=readonly", plan)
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

    def test_external_kotlin_consumer_runs_offline_compilation_from_its_schema(self):
        for name in ("VERSION", "LICENSE", "NOTICE"):
            self.write(name, "fixture\n")
        self.write("packages/kotlin/settings.gradle.kts", "")
        self.write("packages/kotlin/gradle-plugin/build/stale.jar", "old")
        self.write("tests/kotlin-consumer/.tmp/generated/Stale.kt", "old")
        self.git("add", "VERSION", "LICENSE", "NOTICE", "packages/kotlin/settings.gradle.kts")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "sdk"))
        self.write(".git/info/exclude", "packages/kotlin/gradle-plugin/build/\n")
        self.write("tests/kotlin-consumer/src/main/luxo/luxo.schema.json", '{"fixture":true}\n')
        probe = self.root / ".tmp/kotlin-consumer.json"
        self.env["KOTLIN_CONSUMER_PROBE"] = str(probe)
        self.write(".tmp/bin/gradle", """#!/usr/bin/env python3
from contextlib import closing
import http.client
import json
import os
from pathlib import Path
import sys
from urllib.parse import urlsplit

args = sys.argv[1:]
assert Path("../../packages/kotlin/settings.gradle.kts").exists()
assert not Path("../../packages/kotlin/gradle-plugin/build/stale.jar").exists()
assert not Path(".tmp/generated/Stale.kt").exists()
Path(".tmp").mkdir(exist_ok=True)
Path(".tmp/probe").write_text("local")
endpoint = urlsplit(next(item.split("=", 1)[1] for item in args if item.startswith("-Pluxo.endpoint=")))
with closing(http.client.HTTPConnection(endpoint.hostname, endpoint.port, timeout=5)) as conn:
    conn.request("GET", endpoint.path + "?$schema")
    response = conn.getresponse()
    schema = response.read().decode()
    status = response.status
    conn.request("GET", "/other.json")
    missing = conn.getresponse()
    missing.read()
    Path(os.environ["KOTLIN_CONSUMER_PROBE"]).write_text(json.dumps({
        "args": args, "cwd": os.getcwd(), "host": endpoint.hostname, "port": endpoint.port,
        "schema": schema, "status": status, "other": missing.status,
    }))
sys.exit(int(os.environ.get("KOTLIN_CONSUMER_EXIT", "0")))
""")
        (self.tools / "gradle").chmod(0o700)

        plan = self.check("--plan")
        self.assertIn("[tests/kotlin-consumer]", plan)
        self.assertIn("luxoGenerate compileKotlin", plan)
        for unexpected in ("go test", "go vet", "pnpm", "dart", ":gradle-plugin:test", "sdk-interop"):
            self.assertNotIn(unexpected, plan)
        self.assertFalse(probe.exists())
        self.assertNotIn("gradle", self.check("--static", "--plan"))
        self.check("--static")
        self.assertFalse(probe.exists())

        self.check()
        run = json.loads(probe.read_text())
        staged = Path(run["cwd"])
        self.assertIn(self.root / ".tmp", staged.parents)
        self.assertFalse(staged.exists())
        self.assertFalse((self.root / "tests/kotlin-consumer/.tmp/probe").exists())
        self.assertEqual((self.root / "tests/kotlin-consumer/.tmp/generated/Stale.kt").read_text(), "old")
        self.assertEqual((run["host"], run["schema"], run["status"], run["other"]),
                         ("127.0.0.1", '{"fixture":true}\n', 200, 404))
        self.assertIn("--offline", run["args"])
        self.assertIn("-Pluxo.schemaFile=.tmp/luxo.schema.json", run["args"])
        self.assertIn("luxoGenerate", run["args"])
        self.assertIn("compileKotlin", run["args"])
        self.assertNotIn("build", run["args"])
        with self.assertRaises(ConnectionRefusedError):
            socket.create_connection((run["host"], run["port"]), timeout=1)
        self.git("add", "tests/kotlin-consumer/src")
        self.write("tests/kotlin-consumer/src/main/luxo/luxo.schema.json", '{"unstaged":true}\n')
        self.check("--staged")
        self.assertEqual(json.loads(probe.read_text())["schema"], run["schema"])
        self.env["KOTLIN_CONSUMER_EXIT"] = "9"
        self.assertIn("exit status 9", self.check(fail=True))
        failed = json.loads(probe.read_text())
        self.assertFalse(Path(failed["cwd"]).exists())
        with self.assertRaises(ConnectionRefusedError):
            socket.create_connection((failed["host"], failed["port"]), timeout=1)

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
