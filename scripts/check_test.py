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
        # Include a tool name to catch plans that confuse paths with commands.
        tmp = tempfile.TemporaryDirectory(dir=scratch, prefix="gradle-checkout-")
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
        if "--plan" in args:
            return result.stdout.replace(str(self.root) + os.sep, "./")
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

    def test_local_zip_sums_keep_split_and_source_checks(self):
        prefix, version = "github.com/light-speak/luxo", "v1.0.0-test.1"
        old_sum = "h1:0f8ijjOXN65sVXBaHsgyq+SMtZ0gWRtvbc/oqu/7W4g="
        new_sum = "h1:t6IemOalUAkA+THWydGd9Z6+//j1FTZ7bXsgY+b1/k4="
        cli_sum = "cmd/luxo/go.sum"
        pg_sum = "pkg/lux/pg/go.sum"
        self.env.pop("CI", None)
        self.env.pop("GITHUB_ACTIONS", None)
        # Auto-selected Go toolchains need the installed checksum database,
        # including when module downloads are disabled for a local plan.
        self.env.update(GOENV="off", GOFLAGS="", GOSUMDB="sum.golang.org", REAL_GO=shutil.which("go"))
        self.write(".tmp/bin/go", '#!/bin/sh\n'
                   'if [ "$1" = work ]; then\n'
                   '  [ "$GOSUMDB" = sum.golang.org ] && [ "$GOPROXY" = off ] || exit 7\n'
                   'fi\nexec "$REAL_GO" "$@"\n')
        (self.tools / "go").chmod(0o700)
        self.write("VERSION", version[1:] + "\n")
        self.write("go.mod", f"module {prefix}\n\ngo 1.27.4\n")
        for module in ("cmd/luxo", "pkg/lux/pg"):
            self.write(f"{module}/go.mod", f"module {prefix}/{module}\n\ngo 1.27.4\n"
                       f"require {prefix} {version}\n")
            self.write(f"{module}/go.sum", f"{prefix} {version} {old_sum}\n")
        self.write("pkg/b/b.go", f'package b\nimport "{prefix}/pkg/a"\nconst Y = a.X\n')
        self.write("cmd/luxo/main.go", f'package main\nimport _ "{prefix}/pkg/b"\nfunc main() {{}}\n')
        self.write("pkg/lux/pg/pg.go", "package pg\n")
        shutil.copy(SCRIPTS / "setup-modules.sh", self.root / "scripts")
        for directory in ("scripts/benchscope", "internal/benchlayout"):
            shutil.copytree(SCRIPTS.parent / directory, self.root / directory,
                            ignore=shutil.ignore_patterns("*_test.go"))
        self.git("add", ".")
        tree = self.git("write-tree")
        self.git("update-ref", "HEAD", self.git("commit-tree", tree, "-p", "HEAD", "-m", "release bindings"))
        for name in (cli_sum, pg_sum):
            self.write(name, f"{prefix} {version} {new_sum}\n")
        pure = self.check("--plan")
        self.assertNotIn("lint.sh", pure)
        self.assertIn("TestGoAdapterCandidateBindings", pure)
        self.assertEqual(pure.count("GOWORK=off go list -test -deps -mod=readonly"), 2)
        self.write("pkg/a/a.go", "package a\nconst X = 2\n")
        self.git("add", cli_sum, pg_sum, "pkg/a/a.go")
        self.write(cli_sum, f"{prefix} {version}/go.mod {new_sum}\n")
        staged = self.check("--staged", "--plan")
        for directory in ("./pkg/a", "./pkg/b", "./cmd/luxo"):
            self.assertIn(directory, staged)
        self.assertNotIn("./pkg/c", staged)
        self.assertNotIn("lint.sh", staged)
        self.env["GOFLAGS"] = "-p=2"
        parallel = self.check("--staged", "--plan")
        self.assertIn("Local module graph unchanged after ZIP checksum updates", parallel)
        self.assertNotIn("lint.sh", parallel)
        self.env["GOFLAGS"] = "-p=2 -tags=another"
        self.assertIn("lint.sh", self.check("--staged", "--plan"))
        self.env["GOFLAGS"] = ""
        self.assertIn("lint.sh", self.check("--plan"))
        self.assertIn("lint.sh", self.check("--staged", "--all", "--plan"))
        hook = self.check("--staged", "--static", "--plan")
        self.assertIn("sh scripts/pre-commit --all", hook)
        self.assertEqual(hook.count("GOWORK=off go list -test -deps -mod=readonly"), 2)
        self.assertNotIn("Local module graph unchanged", hook)
        self.env["CI"] = "true"
        self.assertIn("lint.sh", self.check("--staged", "--plan"))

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

    def test_staged_tests_read_the_snapshot_ignore_rules(self):
        self.write("scripts/editor_test.go", """package scripts

import (
	"os/exec"
	"testing"
)

func TestPublishedExample(t *testing.T) {
	cmd := exec.Command("git", "check-ignore", "--no-index", "editors/demo.luxo")
	cmd.Dir = ".."
	if out, err := cmd.CombinedOutput(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("example check: %s %v", out, err)
	}
}
""")
        self.git("add", "scripts")
        index = self.git("write-tree")
        # A hook may pass these paths to the checker. They must apply to the
        # initial checkout only, never to Git commands run by the tests.
        self.env.update(GIT_DIR=str(self.root / ".git"), GIT_WORK_TREE=str(self.root),
                        GIT_INDEX_FILE=str(self.root / ".git/index"))
        self.write(".gitignore", ".tmp/\neditors/\n")
        self.assertIn("go test ", self.check("--staged"))
        self.assertEqual(self.git("write-tree"), index)
        test = "scripts/editor_test.go"
        self.write(test, (self.root / test).read_text().replace("editors/demo.luxo", ".tmp/demo.luxo"))
        self.git("add", test)
        self.write(".gitignore", "editors/\n")
        self.assertIn("example check: .tmp/demo.luxo", self.check("--staged", fail=True))
        self.assertEqual(list((self.root / ".tmp").glob("check-*")), [])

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

    def test_quick_typescript_runs_only_changed_files_and_rejects_skips(self):
        client = "packages/client/src/codec.test.ts"
        react = "packages/react/src/query.test.tsx"
        unrelated = "packages/client/src/codec.test.tsx"
        self.write(unrelated, "// unchanged\n")
        self.git("add", unrelated)
        base = self.git("write-tree")
        self.write(client, "// staged\n")
        self.git("add", client)
        self.write(client, "// worktree\n")
        self.write(react, "// untracked\n")
        self.write("scripts/check-node.sh", "exit 0\n")
        self.write(".tmp/bin/pnpm", '''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

args = sys.argv[1:]
assert args[0] == "test", args
assert os.environ["pnpm_config_verify_deps_before_run"] == "false"
config = Path(args[args.index("--config") + 1]).read_text()
files = json.loads(config.removeprefix("export default "))["test"]["include"]
expected = {"client": "src/codec.test.ts", "react": "src/query.test.tsx"}
assert files == [expected[Path.cwd().name]], files
file = Path(files[0]).resolve()
assert file.read_text() in ("// worktree\\n", "// untracked\\n")
status = "skipped" if file.name == os.getenv("SKIP_FILE") else "passed"
Path(args[args.index("--outputFile.json") + 1]).write_text(json.dumps({
    "testResults": [{"name": str(file), "assertionResults": [{"status": status}]}],
}))
print(f"ran {file.name}")
''')
        (self.tools / "pnpm").chmod(0o700)
        plan = self.check("--quick", "--base", base, "--plan")
        self.assertIn(client, plan)
        self.assertIn(react, plan)
        self.assertNotIn(unrelated, plan)
        self.assertNotIn("pnpm build", plan)
        output = self.check("--quick", "--base", base)
        self.assertIn("ran codec.test.ts", output)
        self.assertIn("ran query.test.tsx", output)
        self.env["SKIP_FILE"] = "query.test.tsx"
        self.assertIn(f"no passing tests: {react}", self.check("--quick", "--base", base, fail=True))

        self.write("pkg/a/mixed_test.go", 'package a\nimport "testing"\nfunc TestMixed(t *testing.T) {}\n')
        plan = self.check("--quick", "--base", base, "--plan")
        self.assertIn("TestMixed", plan)
        self.assertIn(client, plan)
        self.assertIn(react, plan)

    def test_quick_typescript_reports_deletions_and_keeps_index_isolated(self):
        deleted = "packages/client/src/old.test.ts"
        new = "packages/vite-plugin/src/new.test.ts"
        react_pack = "packages/react/src/package-consumer.test.ts"
        self.write(deleted, "// old\n")
        self.git("add", deleted)
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "SDK tests"))
        (self.root / deleted).unlink()
        self.assertIn(f"Deleted TypeScript test: {deleted}", self.check("--quick", fail=True))
        self.write(new, "// new\n")
        self.write(react_pack, "// package fixture\n")
        self.git("add", deleted, new)
        self.assertIn("--staged --quick does not run TypeScript tests", self.check("--quick", "--staged", fail=True))
        plan = self.check("--quick", "--plan")
        self.assertIn(new, plan)
        self.assertIn(react_pack, plan)
        self.assertIn("[packages/client] pnpm_config_verify_deps_before_run=false pnpm build", plan)
        self.assertEqual(plan.count("pnpm build"), 1)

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

    def test_quick_and_independent_checks_cannot_be_combined(self):
        output = self.check("--independent", "--quick", "--plan", fail=True)
        self.assertIn("--independent takes only --base and --plan", output)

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

    def test_grouped_exact_test_names_check_only_matching_packages(self):
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        self.write("pkg/a/focus_test.go", 'package a\n\nimport "testing"\n\nfunc TestFoo(t *testing.T) {}\n')
        self.write("cmd/luxo/focus_test.go", 'package main_test\n\nimport "testing"\n\n'
                   'func TestFoo(t *testing.T) {}\n\nfunc TestBar(t *testing.T) {}\n')
        self.write("pkg/b/focus_test.go", '//go:build focus_fixture\n\npackage b\n\nimport "testing"\n\n'
                   'func TestBar(t *testing.T) {}\n')
        self.write("pkg/b/broken_test.go", "package b\n\nvar _ = undefined\n")
        self.git("add", "pkg/b")
        base = self.git("write-tree")
        run = ("--base", base, "--run")
        for pattern in ("^Test(Foo|Bar)$", "^(TestFoo|TestBar)$", "^TestFoo$|^TestBar$"):
            with self.subTest(pattern=pattern):
                plan = self.check(*run, pattern, "--plan")
                self.assertIn("go vet ./cmd/luxo ./pkg/a\n", plan)
                self.assertNotIn("./pkg/b", plan)
                output = self.check(*run, pattern)
                self.assertEqual(output.count("--- PASS: TestFoo"), 2, output)
                self.assertEqual(output.count("--- PASS: TestBar"), 1, output)
        for pattern in ("^TestFoo$|TestBar$", "^Test(Foo|B.r)$", "^Test(Foo|)$"):
            with self.subTest(pattern=pattern):
                self.assertIn("./pkg/b", self.check(*run, pattern, "--plan"))
        self.env["GOFLAGS"] = "-p=1 -tags=focus_fixture"
        self.assertIn("undefined", self.check(*run, "^Test(Foo|Bar)$", fail=True))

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

    def test_skill_application_guide_keeps_document_and_go_checks_scoped(self):
        self.write(".agents/skills/luxo/references/application.md", "update\n")
        plan = self.check("--base", self.base, "--plan")
        self.assertIn("go test ./scripts -count=1 -run", plan)
        self.assertIn("TestSkillQuickStartSelectsInstalledCLI", plan)
        for unrelated in ("outside the local dependency graph", "lint.sh", "./pkg/", "check-node.sh"):
            self.assertNotIn(unrelated, plan)

        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        mixed = self.check("--base", self.base, "--plan")
        for affected in ("TestSkillQuickStartSelectsInstalledCLI", "./pkg/a", "./pkg/b", "./cmd/luxo"):
            self.assertIn(affected, mixed)
        for unrelated in ("outside the local dependency graph", "lint.sh", "./pkg/c"):
            self.assertNotIn(unrelated, mixed)

    def test_executable_skill_reference_needs_full_checks(self):
        name = ".agents/skills/luxo/references/application.md"
        self.write(name, "update\n")
        (self.root / name).chmod(0o755)
        plan = self.check("--base", self.base, "--plan")
        self.assertIn(f"{name!r} — outside the local dependency graph", plan)
        self.assertIn("lint.sh", plan)

    def test_skill_application_guide_does_not_hide_unknown_files_or_assets(self):
        self.write(".agents/skills/luxo/references/application.md", "update\n")
        for name in (".agents/skills/luxo/references/new.md",
                     ".agents/skills/luxo/assets/AGENTS.md",
                     ".agents/skills/luxo/assets/supportdesk/support.luxo",
                     ".agents/skills/luxo/assets/supportdesk/verify.mjs"):
            with self.subTest(name=name):
                self.write(name, "update\n")
                plan = self.check("--base", self.base, "--plan")
                self.assertIn(f"{name!r} — outside the local dependency graph", plan)
                self.assertIn("lint.sh", plan)
                (self.root / name).unlink()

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

    def test_ci_tooling_does_not_retest_the_unmodified_local_checker(self):
        skip = "-skip '^TestLocalChangeChecks$'"
        self.write("scripts/classify-ci-scope.sh", "# CI only\n")
        self.write("scripts/ci_scope_test.go",
                   'package scripts\n\nimport "testing"\n\nfunc TestLocalChangeChecks(t *testing.T) {}\n')
        self.write("docs/reference.md", "CI scope\n")
        self.git("add", ".")
        plan = self.check("--plan", "--base", self.base)
        self.assertIn("go vet ./scripts", plan)
        self.assertIn(skip + " ./scripts", plan)
        self.assertIn("TestReferenceAPIsCheckGenerateAndBuild", plan)
        self.assertNotIn(skip, self.check("--plan", "--all"))
        self.assertNotIn(skip, self.check("--plan", "--run", "^TestLocalChangeChecks$"))

        self.write("scripts/check_test.py", "# affects Python fixtures\n")
        self.assertIn(skip, self.check("--plan", "--staged"))
        self.assertNotIn(skip, self.check("--plan"))
        self.git("add", ".")
        self.assertNotIn(skip, self.check("--plan", "--staged"))

    def test_ci_workflow_rechecks_checker_for_shared_or_missing_inputs(self):
        skip = "-skip '^TestLocalChangeChecks$'"
        self.write(".github/workflows/test.yml", "name: Tests\n")
        self.write("scripts/performance_test.go", "package scripts\n")
        self.write("scripts/benchplan/tool.go", "package benchplan\n")
        plan = self.check("--plan")
        self.assertIn(skip + " ./scripts", plan)
        self.assertIn("./scripts/benchplan", plan)
        for path in ("scripts/quality_test.go", "scripts/benchscope/tool.go", "internal/benchlayout/tool.go"):
            with self.subTest(shared=path):
                self.write(path, "package scripts\n")
                self.assertNotIn(skip, self.check("--plan"))
                (self.root / path).unlink()
        self.git("add", ".")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "CI"))
        (self.root / "scripts/performance_test.go").unlink()
        self.assertNotIn(skip, self.check("--plan"))

    def test_ci_tooling_is_checked_by_the_workflow_tests(self):
        self.write(".github/workflows/test.yml", "name: Tests")
        self.write("scripts/verified_merge.py", "pass")
        plan = self.check("--plan")
        self.assertIn("-skip '^TestLocalChangeChecks$'", plan)
        self.assertIn("go test ./scripts -count=1", plan)
        self.assertNotIn("lint.sh", plan)
        self.assertNotIn("pnpm", plan)

    def test_interop_instructions_and_driver_do_not_change_generated_services(self):
        for name in ("README.md", "acceptance.sh"):
            self.write("tests/sdk-interop/" + name, "tooling\n")
        plan = self.check("--plan")
        self.assertIn("go test ./scripts -count=1", plan)
        for unrelated in ("lint.sh", "pnpm", "dart", "gradle", "go run"):
            self.assertNotIn(unrelated, plan)
        self.write("tests/sdk-interop/schema.luxo", "model Example {}\n")
        plan = self.check("--plan")
        self.assertIn("lint.sh", plan)
        self.assertIn("pnpm test src/go-consumer", plan)
        self.assertIn("test/go_interop_test.dart", plan)
        self.assertEqual(plan.count("go run ./tests/sdk-interop -run"), 4)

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

    def test_comparison_staging_changes_check_every_comparison_module(self):
        _, comparisons = self.independent_fixture()
        script = "benchmark/compare/stage_release.py"
        self.write(script, "pass\n")
        self.git("add", script)
        base = self.git("write-tree")
        self.write(script, "if %%% bad Python\n")
        for mode in ((), ("--independent",)):
            with self.subTest(mode=mode):
                plan = self.check(*mode, "--base", base, "--plan")
                self.assertIn("stage_release.py --worktree", plan)
                for module in comparisons:
                    directory = module.replace("/compare/postgres/", "/")
                    self.assertIn(f"/{directory}] GOWORK=off go test -mod=readonly", plan)
                self.assertNotIn("lint.sh", plan)
        self.assertIn("SyntaxError", self.check("--independent", "--base", base, fail=True))
        self.git("mv", script, "benchmark/compare/renamed.py")
        self.assertIn("stage_release.py", self.check("--independent", "--base", base, fail=True))

    def test_comparison_checks_staged_input_content_and_deletion(self):
        compare = "benchmark/compare"
        module = f"{compare}/postgres/gqlgen-pg"
        schema = f"{module}/schema.graphqls"
        script = f"{compare}/stage_release.py"
        self.write(f"{module}/go.mod", "module example.org/graphql\n\ngo 1.23\n")
        self.write(f"{module}/schema.go", "package graphql\n")
        self.write(schema, "legacy\n")
        self.write(script, (SCRIPTS.parent / script).read_text().replace(
            "            stage_worktree(compare, options.worktree)\n",
            "            stage_worktree(compare, options.worktree)\n"
            "            if os.environ.get('LUXO_CHECK_STALE_SCHEMA'):\n"
            "                (options.worktree / 'benchmark/gqlgen-pg/schema.graphqls').write_text('legacy\\n')\n"))
        self.git("add", compare)
        base = self.git("write-tree")
        self.write(schema, "wanted\n")
        self.check("--independent", "--base", base)
        self.env["LUXO_CHECK_STALE_SCHEMA"] = "1"
        for deleted, message in ((False, "staged source differs"), (True, "unexpected staged source")):
            with self.subTest(deleted=deleted):
                if deleted:
                    (self.root / schema).unlink()
                output = self.check("--independent", "--base", base, fail=True)
                self.assertIn(f"{message}: {schema}", output)
                self.assertNotIn("GOWORK=off go vet", output)

    def test_comparison_checks_unchanged_source_when_staging_script_changes(self):
        compare = "benchmark/compare"
        module = f"{compare}/postgres/gqlgen-pg"
        schema = f"{module}/testdata/schema.txt"
        script = f"{compare}/stage_release.py"
        self.write(f"{module}/go.mod", "module example.org/graphql\n\ngo 1.23\n")
        self.write(schema, "unchanged\n")
        (self.root / compare / "browser").mkdir()
        (self.root / compare / "browser/fixture").symlink_to("../postgres/gqlgen-pg/testdata/schema.txt")
        self.write(f"{compare}/browser/dist/app.mjs", "// Build output.\n")
        original = (SCRIPTS.parent / script).read_text()
        self.write(script, original)
        self.git("add", compare)
        base = self.git("write-tree")
        self.write(script, original.replace(
            "            stage_worktree(compare, options.worktree)\n",
            "            stage_worktree(compare, options.worktree)\n"
            "            (options.worktree / 'benchmark/gqlgen-pg/testdata/schema.txt').write_text('corrupted\\n')\n"))
        output = self.check("--independent", "--base", base, fail=True)
        self.assertIn(f"staged source differs: {schema}", output)
        self.assertNotIn("--prepare-only", output)

    def test_postgres_comparison_inputs_only_prepare_and_compile_the_fixture(self):
        self.independent_fixture()
        inputs = ("benchmark/compare/fixture/posts.luxo", "benchmark/compare/fixture/posts_main.go.txt",
                  "benchmark/compare/fixture/posts_test.go.txt", "benchmark/compare/postgres/contract/check/run.py")
        for path in inputs:
            self.write(path, "original\n")
        self.git("add", "benchmark/compare")
        base = self.git("write-tree")
        for path in inputs:
            with self.subTest(path=path):
                for contents in ("modified\n", None):
                    if contents is None:
                        (self.root / path).unlink()
                    else:
                        self.write(path, contents)
                    for mode in ((), ("--independent",)):
                        plan = self.check(*mode, "--base", base, "--plan")
                        self.assertIn("stage_release.py --worktree", plan)
                        self.assertIn("/benchmark/contract/check/run.py --prepare-only", plan)
                        self.assertIn("go test -mod=readonly -c -o .tmp/posts-fixture/contract.test ./.tmp/posts-fixture/generated", plan)
                        self.assertNotIn("go run -mod=readonly ./cmd/generate", plan)
                        self.assertNotIn("go test -mod=readonly -vet=off ./...", plan)
                        self.assertNotIn("lint.sh", plan)
                    self.write(path, "original\n")

    def test_list_comparison_assets_generate_and_test_the_fixture(self):
        self.independent_fixture()
        inputs = ("benchmark/compare/fixture/list/rows.luxo", "benchmark/compare/fixture/list/compare_test.go.txt",
                  "benchmark/compare/fixture/list/narrow_test.go.txt")
        for path in inputs:
            self.write(path, "original\n")
        self.git("add", "benchmark/compare")
        base = self.git("write-tree")
        for path in inputs:
            for change in ("modify", "remove"):
                with self.subTest(path=path, change=change):
                    if change == "remove":
                        (self.root / path).unlink()
                    else:
                        self.write(path, "modified\n")
                    for mode in ((), ("--independent",)):
                        plan = self.check(*mode, "--base", base, "--plan")
                        self.assertIn("stage_release.py --worktree", plan)
                        self.assertIn("go build -mod=readonly -o .tmp/list-fixture/protoc-gen-go "
                                      "google.golang.org/protobuf/cmd/protoc-gen-go", plan)
                        self.assertIn("go run -mod=readonly ./cmd/generate-list -out .tmp/list-fixture/generated "
                                      "-plugin .tmp/list-fixture/protoc-gen-go", plan)
                        self.assertEqual(plan.count("go test -mod=readonly -count=1 "
                                                    "./.tmp/list-fixture/generated"), 1, plan)
                        model_changed = path.endswith("/rows.luxo")
                        self.assertEqual("TestGenerateListFromTheCompilerContract" in plan, model_changed, plan)
                        self.assertNotIn("go run -mod=readonly ./cmd/generate\n", plan)
                        self.assertNotIn("go test -mod=readonly -vet=off ./...", plan)
                        for module in ("gqlgen-pg", "kitex"):
                            self.assertNotIn(f"/{module}] GOWORK=off go test -mod=readonly", plan)
                        self.assertNotIn("posts-fixture", plan)
                        self.assertNotIn("lint.sh", plan)
                self.write(path, "original\n")

    def test_list_comparison_model_reuses_the_full_comparison_test_when_selected(self):
        self.independent_fixture()
        model = "benchmark/compare/fixture/list/rows.luxo"
        self.write(model, "original\n")
        self.git("add", "benchmark/compare")
        base = self.git("write-tree")
        self.write(model, "changed\n")
        self.assertNotIn("stage_release.py", self.check("--base", base, "--static", "--plan"))
        self.write("benchmark/compare/fixture/echo.luxo", "changed\n")
        plan = self.check("--base", base, "--plan")
        self.assertIn("go run -mod=readonly ./cmd/generate-list", plan)
        self.assertEqual(plan.count("go test -mod=readonly -vet=off ./..."), 1, plan)
        self.assertNotIn("TestGenerateListFromTheCompilerContract", plan)

    def test_list_comparison_checks_only_its_generation_inputs(self):
        self.independent_fixture()
        base = self.git("write-tree")
        for path, selected in (
            ("benchmark/compare/stage_release.py", True),
            ("benchmark/compare/cmd/generate-list/main.go", True),
            ("benchmark/compare/internal/fixturegen/compile.go", True),
            ("benchmark/compare/go.mod", True),
            ("benchmark/compare/go.sum", True),
            ("benchmark/compare/cmd/generate-list/main_test.go", False),
            ("benchmark/compare/fixture/echo.luxo", False),
            ("benchmark/compare/fixture/posts.luxo", False),
            ("benchmark/compare/driver.go", False),
            ("README.md", False),
        ):
            original = self.root / path
            contents = original.read_text() if original.exists() else None
            with self.subTest(path=path):
                self.write(path, "changed\n")
                plan = self.check("--independent", "--base", base, "--plan")
                self.assertEqual("go run -mod=readonly ./cmd/generate-list" in plan, selected, plan)
            if contents is None:
                original.unlink()
            else:
                self.write(path, contents)

    def test_gqlgen_schema_checks_its_independent_module(self):
        directory = "benchmark/compare/postgres/gqlgen-pg"
        schema = f"{directory}/schema.graphqls"
        self.write(f"{directory}/go.mod", "module example.org/gqlgen\n\ngo 1.23\n")
        self.write(f"{directory}/schema.go", 'package gqlgen\n\nimport _ "embed"\n\n'
                   '//go:embed schema.graphqls\nvar schema string\n')
        self.write(f"{directory}/schema_test.go", 'package gqlgen\n\nimport "testing"\n\n'
                   'func TestSchema(t *testing.T) { if schema != "updated\\n" { t.Fatal(schema) } }\n')
        script = Path("benchmark/compare/stage_release.py")
        shutil.copy(SCRIPTS.parent / script, self.root / script)
        self.write(schema, "original\n")
        self.git("add", "benchmark/compare")
        base = self.git("write-tree")
        self.git("update-ref", "HEAD", self.git("commit-tree", base, "-p", "HEAD", "-m", "schema fixture"))
        self.write(schema, "updated\n")
        plan = self.check("--base", base, "--plan")
        self.assertIn("/benchmark/gqlgen-pg] GOWORK=off go test -mod=readonly", plan)
        self.assertNotIn("lint.sh", plan)
        self.check("--base", base)
        self.git("add", schema)
        (self.root / schema).unlink()
        self.check("--staged")
        self.assertIn("no matching files found", self.check("--independent", "--base", base, fail=True))

    def test_independent_check_detects_missing_s3_dependency_outside_workspace(self):
        prefix = "github.com/light-speak/luxo/pkg/lux/"
        self.write("pkg/lux/nats/go.mod", f"module {prefix}nats\n\ngo 1.23\n")
        self.write("pkg/lux/nats/event/event.go", "package event\n")
        self.write("pkg/lux/storage/s3/go.mod", f"module {prefix}storage/s3\n\ngo 1.23\n")
        self.write("pkg/lux/storage/s3/s3.go", "package s3\n")
        self.git("add", "pkg/lux")
        base = self.git("write-tree")
        self.write("pkg/lux/storage/s3/s3_test.go", f'package s3\n\nimport _ "{prefix}nats/event"\n')
        subprocess.run(["go", "work", "init", ".", "./pkg/lux/nats", "./pkg/lux/storage/s3"],
                       cwd=self.root, env=self.env, check=True)
        self.env["GOWORK"] = str(self.root / "go.work")
        subprocess.run(["go", "vet", "./pkg/lux/storage/s3/..."], cwd=self.root, env=self.env, check=True)
        output = self.check("--independent", "--base", base, fail=True)
        self.assertIn("[pkg/lux/storage/s3] GOWORK=off go list -test -deps", output)
        self.assertIn(prefix + "nats", output)
        self.assertIn("replaced but not required", output)
        self.assertNotIn("[pkg/lux/nats]", output)
        self.assertNotIn("go vet", output)

    def test_independent_check_uses_the_whole_push_difference(self):
        directory = "benchmark/compare/postgres/gqlgen-pg"
        schema = f"{directory}/schema.graphqls"
        self.write(f"{directory}/go.mod", "module example.org/gqlgen\n\ngo 1.23\n")
        self.write(schema, "original\n")
        self.git("add", directory)
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "initial schema"))
        push_base = self.git("rev-parse", "HEAD")
        for path, contents in ((schema, "changed\n"), ("README.md", "updated\n")):
            self.write(path, contents)
            self.git("add", path)
            self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "push change"))
        output = self.check("--independent", "--base", push_base, "--plan")
        self.assertIn("/benchmark/gqlgen-pg] GOWORK=off go test -mod=readonly", output)
        self.assertNotIn("lint.sh", output)
        self.assertNotIn("./scripts", output)
        unrelated = self.check("--independent", "--base", "HEAD^", "--plan")
        self.assertNotIn("go test", unrelated)
        self.assertNotIn("go list", unrelated)

    def independent_fixture(self):
        adapters = ("cmd/luxo", "pkg/lux/pg", "pkg/lux/nats", "pkg/lux/cache/redis", "pkg/lux/storage/s3")
        comparisons = ("benchmark/compare", "benchmark/compare/microservices/kitex", "benchmark/compare/microservices/kratos",
                       "benchmark/compare/postgres/contract", "benchmark/compare/postgres/ent-gin",
                       "benchmark/compare/postgres/gin-gorm", "benchmark/compare/postgres/gqlgen-pg")
        for module in adapters[1:] + comparisons:
            self.write(f"{module}/go.mod", f"module example.org/{module}\n\ngo 1.23\n")
        self.write("tests/go-consumer/go.mod", "module example.org/consumer\n\ngo 1.23\n")
        self.write("benchmark/compare/driver.go", "package load\n")
        self.write("benchmark/compare/postgres/contract/row.go",
                   "// Code generated by fixture. DO NOT EDIT.\npackage contract\n")
        self.git("add", ".")
        return adapters, comparisons

    def test_independent_check_covers_declared_modules_when_base_is_unavailable(self):
        adapters, comparisons = self.independent_fixture()
        for base_args in (("--base", ""), ("--base", "0" * 40), ("--base", "f" * 40)):
            with self.subTest(base=base_args):
                output = self.check("--independent", *base_args, "--plan")
                for module in adapters:
                    self.assertIn(f"[{module}] GOWORK=off go list -test -deps", output)
                for module in comparisons:
                    directory = module.replace("/compare/postgres/", "/")
                    self.assertIn(f"/{directory}] GOWORK=off go test -mod=readonly", output)
                self.assertNotIn("changed paths", output)
                self.assertNotIn("lint.sh", output)
                self.assertNotIn("go-consumer", output)
                self.assertIn("check-go.sh format ./benchmark/compare/driver.go ./benchmark/compare/postgres/contract/row.go", output)
                self.assertIn("check-go.sh complexity ./benchmark/compare/driver.go\n", output)

    def test_unavailable_base_rejects_missing_declared_manifest(self):
        self.independent_fixture()
        for module in ("benchmark/compare/microservices/kitex", "pkg/lux/cache/redis"):
            with self.subTest(module=module):
                manifest = f"{module}/go.mod"
                self.git("rm", "-q", "-f", manifest)
                output = self.check("--independent", "--base", "0" * 40, "--plan", fail=True)
                self.assertIn(manifest, output)
                self.write(manifest, f"module example.org/{module}\n\ngo 1.23\n")
                self.git("add", manifest)

    def test_independent_without_base_uses_local_diff(self):
        self.assertIn("No changes to check.", self.check("--independent", "--plan"))
        self.assertIn("No changes to check.", self.check("--independent", "--base", self.base, "--plan"))
        self.write("README.md", "updated\n")
        output = self.check("--independent", "--plan")
        self.assertNotIn("go list", output)
        self.assertNotIn("go test", output)
        self.write("cmd/luxo/candidate.go", "package main\n")
        output = self.check("--independent", "--plan")
        self.assertIn("[cmd/luxo] GOWORK=off go list -test -deps", output)
        self.assertNotIn("go test", output)

    def test_independent_falls_back_when_push_base_is_shallow(self):
        self.independent_fixture()
        self.write("cmd/luxo/main.go", "package main\n")
        self.git("add", "cmd/luxo/main.go")
        head = self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "new CLI")
        previous = self.git("rev-parse", "HEAD")
        self.git("update-ref", "HEAD", head)
        shallow = self.root / ".tmp/clone"
        subprocess.run(["git", "clone", "-q", "--depth=1", self.root.as_uri(), shallow],
                       cwd=self.root, env=self.env, check=True)
        result = subprocess.run(["./scripts/check", "--independent", "--base", previous, "--plan"],
                                cwd=shallow, env=self.env, check=True, capture_output=True, text=True)
        self.assertIn("Independent module baseline unavailable", result.stdout)
        self.assertIn("[cmd/luxo] GOWORK=off go list -test -deps", result.stdout)
        self.assertIn("/benchmark/compare] GOWORK=off go test -mod=readonly", result.stdout)
        self.assertNotIn("go test -vet=off", result.stdout)
        self.assertIn("check-go.sh complexity ./benchmark/compare/driver.go", result.stdout)

    def comparison_core_roots(self):
        roots = ("pkg/codegen", "pkg/lexer", "pkg/lockfile", "pkg/parser", "pkg/lux/api",
                 "pkg/lux/h2transport", "pkg/lux/pg", "pkg/lux/queue", "pkg/lux/rpc")
        for root in roots:
            self.write(f"{root}/source.go", f"package {Path(root).name}\n")
        return roots

    def test_independent_comparison_tracks_core_and_pg_production_imports(self):
        compare = "benchmark/compare"
        pg = "pkg/lux/pg"
        self.write(f"{compare}/go.mod", "module example.org/compare\n\ngo 1.23\n")
        self.write(f"{pg}/go.mod", "module example.org/check/pkg/lux/pg\n\ngo 1.23\n")
        redis = "pkg/lux/cache/redis"
        self.write(f"{redis}/go.mod", "module example.org/check/pkg/lux/cache/redis\n\ngo 1.23\n")
        self.write(f"{redis}/source.go", "package redis\n")
        self.comparison_core_roots()
        self.write("internal/compareleaf/source.go", "package compareleaf\n")
        self.write("pkg/codegen/source.go", 'package codegen\n\nimport _ "example.org/check/internal/compareleaf"\n')
        self.write(f"{compare}/microservices/kitex/go.mod", "module example.org/kitex\n\ngo 1.23\n")
        self.git("add", compare, pg, "pkg", "internal")
        base = self.git("write-tree")
        selected = "/benchmark/compare] GOWORK=off go vet -mod=readonly"
        for change, expected in (
            ("internal/compareleaf/source.go", True),
            ("pkg/codegen/new_file.go", True),
            (f"{pg}/source.go", True),
            ("pkg/codegen/source_test.go", False),
            ("pkg/c/c.go", False),
            ("cmd/luxo/candidate.go", False),
            (f"{redis}/source.go", False),
            ("pkg/codegen/testdata/source.go", False),
        ):
            with self.subTest(change=change):
                original = (self.root / change).read_text() if (self.root / change).is_file() else None
                self.write(change, (original or "package fixture\n") + "\n")
                output = self.check("--independent", "--base", base, "--plan")
                self.assertEqual(selected in output, expected, output)
                self.assertNotIn("kitex]", output)
                if original is None:
                    (self.root / change).unlink()
                else:
                    self.write(change, original)

    def test_independent_comparison_checks_removed_sources_and_unavailable_graph(self):
        compare = "benchmark/compare"
        self.write(f"{compare}/go.mod", "module example.org/compare\n\ngo 1.23\n")
        self.comparison_core_roots()
        self.write("pkg/codegen/removed.go", "package codegen\n")
        self.git("add", compare, "pkg")
        base = self.git("write-tree")
        (self.root / "pkg/codegen/removed.go").unlink()
        static = self.check("--static", "--base", base, "--plan")
        self.assertNotIn("stage_release.py", static)
        self.assertNotIn("./cmd/generate", static)
        self.assertIn("benchmark/compare] GOWORK=off go vet", self.check("--independent", "--base", base, "--plan"))
        self.write("pkg/codegen/removed.go", "package codegen\n")
        self.write("pkg/lux/rpc/source.go", 'package rpc\n\nimport _ "example.org/missing/package"\n')
        output = self.check("--independent", "--base", base, "--plan")
        self.assertIn("Comparison Go dependency graph unavailable", output)
        self.assertIn("benchmark/compare] GOWORK=off go vet", output)

    def test_independent_comparison_verifies_the_generated_dependency_graph(self):
        compare = "benchmark/compare"
        roots = self.comparison_core_roots()
        self.write(f"{compare}/go.mod", "module example.org/compare\n\ngo 1.23\n\n"
                   "require example.org/check v0.0.0\nreplace example.org/check => ../../luxo\n")
        self.write(f"{compare}/cmd/generate/main.go", "package main\n\nfunc main() {}\n")
        self.write(f"{compare}/fixture/echo.luxo", "fixture\n")
        staging = Path(compare) / "stage_release.py"
        shutil.copy(SCRIPTS.parent / staging, self.root / staging)
        consumer = f"{compare}/consumer.go"
        def consumer_source(packages):
            imports = "".join(f'\t_ "example.org/check/{root}"\n' for root in sorted(packages))
            return "package compare\n\nimport (\n" + imports + ")\n"

        self.write("pkg/through/through.go", "package through\n")
        self.write(f"{compare}/postgres/contract/go.mod", "module example.org/contract\n\ngo 1.23\n")
        self.write(f"{compare}/postgres/contract/shared.go",
                   'package contract\n\nimport _ "example.org/check/pkg/through"\n')
        with (self.root / compare / "go.mod").open("a") as mod:
            mod.write("\nrequire example.org/contract v0.0.0\nreplace example.org/contract => ../contract\n")
        self.write(consumer, consumer_source(roots))
        self.git("add", compare, "pkg")
        base = self.git("write-tree")
        self.write(consumer, consumer_source((*roots, "pkg/c")))
        self.assertIn("Different core package dependencies in the generated comparison: pkg/c",
                      self.check("--independent", "--base", base, fail=True))
        self.write(consumer, consumer_source(roots))
        self.write(f"{compare}/consumer_test.go", consumer_source(["pkg/b"]))
        self.write(f"{compare}/via_test.go", 'package compare\n\nimport _ "example.org/contract"\n')
        self.write(f"{compare}/external_test.go", consumer_source(["pkg/c"]).replace("package compare", "package compare_test"))
        selected = "benchmark/compare] GOWORK=off go test"
        self.assertIn(selected, self.check("--independent", "--base", base))
        self.git("add", compare)
        with_tests = self.git("write-tree")
        for path in ("pkg/a/a.go", "pkg/b/b.go", "pkg/c/c.go", "pkg/through/through.go"):
            with self.subTest(path=path):
                original = (self.root / path).read_text()
                self.write(path, original + "\n")
                self.assertIn(selected, self.check("--independent", "--base", with_tests, "--plan"))
                self.write(path, original)
        self.write("pkg/c/c.go", "package c\nconst N = 1\n")
        self.assertIn(selected, self.check("--independent", "--base", with_tests))
        self.write("pkg/c/c.go", "package c\n")
        # A test import must never mask an unexpected production dependency.
        self.write(consumer, consumer_source((*roots, "pkg/c")))
        self.assertIn("Different core package dependencies in the generated comparison: pkg/c",
                      self.check("--independent", "--base", with_tests, fail=True))

        # An external import can still add a dependency outside the local
        # selector. Fail when that edge is introduced, before it can be missed.
        self.write(consumer, consumer_source(roots))
        self.write("pkg/untracked/u.go", "package untracked\n")
        self.write(".tmp/helper/go.mod", "module example.org/helper\n\ngo 1.23\n")
        self.write(".tmp/helper/helper.go", 'package helper\n\nimport _ "example.org/check/pkg/untracked"\n')
        with (self.root / compare / "go.mod").open("a") as mod:
            mod.write('\nrequire example.org/helper v0.0.0\nreplace example.org/helper => "../../luxo/.tmp/helper"\n')
        self.git("add", compare, "pkg")
        with_helper = self.git("write-tree")
        self.write(f"{compare}/via_test.go", 'package compare\n\nimport _ "example.org/helper"\n')
        self.assertIn("Untracked core dependencies of comparison tests: pkg/untracked",
                      self.check("--independent", "--base", with_helper, fail=True))

    def test_comparison_checks_changed_dependencies_and_ignores_unrelated_ones(self):
        directory = "benchmark/compare"
        for suffix in ("", "/microservices/kitex", "/microservices/kratos",
                       "/postgres/contract", "/postgres/gqlgen-pg", "/postgres/gin-gorm", "/postgres/ent-gin"):
            self.write(f"{directory}{suffix}/go.mod", "module fixture.test\n\ngo 1.23\n")
        for suffix, affected, unaffected in (
            ("fixture/echo.luxo", ("compare",), ("gqlgen-pg", "kitex")),
            ("internal/load/request.go", ("compare", "kitex", "kratos"), ("gqlgen-pg",)),
            ("internal/load/request_test.go", ("compare",), ("kitex", "kratos")),
            ("postgres/contract/selection.go", ("compare", "contract", "gqlgen-pg", "ent-gin", "gin-gorm"), ("kitex",)),
            ("postgres/contract/selection_test.go", ("contract",), ("compare", "gqlgen-pg")),
            ("postgres/contract/check/network.go", ("contract", "gqlgen-pg", "ent-gin", "gin-gorm"), ("compare", "kitex")),
            ("postgres/gqlgen-pg/schema.graphqls", ("gqlgen-pg",), ("compare", "contract")),
        ):
            with self.subTest(suffix=suffix):
                self.git("add", directory)
                base = self.git("write-tree")
                self.write(f"{directory}/{suffix}", "updated\n")
                for mode in ((), ("--independent",)):
                    plan = self.check(*mode, "--base", base, "--plan")
                    for module in affected:
                        self.assertEqual(plan.count(f"/{module}] GOWORK=off go test -mod=readonly -vet=off ./..."), 1, plan)
                    for module in unaffected:
                        self.assertNotIn(f"/{module}] GOWORK=off go test -mod=readonly", plan)
                    self.assertNotIn("lint.sh", plan)

    def test_independent_checks_both_sides_of_a_comparison_rename(self):
        source = "benchmark/compare/postgres/gqlgen-pg/schema.graphqls"
        destination = "benchmark/compare/fixture/echo.luxo"
        self.write("benchmark/compare/go.mod", "module fixture.test/bench\n\ngo 1.23\n")
        self.write("benchmark/compare/postgres/gqlgen-pg/go.mod", "module fixture.test/graphql\n\ngo 1.23\n")
        self.write(source, "schema")
        (self.root / destination).parent.mkdir(parents=True)
        self.git("add", "benchmark/compare")
        base = self.git("write-tree")
        self.git("mv", source, destination)
        output = self.check("--independent", "--base", base, "--plan")
        for module in ("compare", "gqlgen-pg"):
            self.assertEqual(output.count(f"/{module}] GOWORK=off go test -mod=readonly"), 1, output)
        (self.root / "benchmark/compare/postgres/gqlgen-pg/go.mod").unlink()
        self.assertIn("cannot locate the changed benchmark module",
                      self.check("--independent", "--base", base, "--plan", fail=True))

    def test_independent_detects_undeclared_comparison_dependency(self):
        compare = "benchmark/compare"
        kitex = f"{compare}/microservices/kitex"
        self.write(f"{compare}/go.mod", "module example.org/compare\n\ngo 1.23\n")
        self.write(f"{kitex}/go.mod", "module example.org/compare/microservices/kitex\n\ngo 1.23\n\n"
                   "require example.org/compare v0.0.0\nreplace example.org/compare => ../..\n")
        self.write(f"{compare}/internal/load/source.go", "package load\n")
        self.write(f"{compare}/internal/extra/source.go", "package extra\n")
        staging = Path(compare) / "stage_release.py"
        shutil.copy(SCRIPTS.parent / staging, self.root / staging)
        consumer = f"{kitex}/consumer.go"
        self.write(consumer, "package kitex\n")
        self.git("add", compare)
        base = self.git("write-tree")
        self.write(consumer, 'package kitex\n\nimport _ "example.org/compare/internal/load"\n')
        self.assertIn("/kitex] GOWORK=off go test -mod=readonly", self.check("--independent", "--base", base))
        self.write(consumer, 'package kitex\n\nimport _ "example.org/compare/internal/extra"\n')
        self.assertIn("Undeclared comparison Go dependencies for " + kitex + ": " + compare + "/internal/extra",
                      self.check("--independent", "--base", base, fail=True))

    def test_independent_formats_and_compiles_generated_comparison_source(self):
        directory = "benchmark/compare/postgres/gqlgen-pg"
        self.write(f"{directory}/go.mod", "module fixture.test/graphql\n\ngo 1.23\n")
        self.git("add", directory)
        base = self.git("write-tree")
        self.write(f"{directory}/generated.go", "// Code generated by gqlgen, DO NOT EDIT.\n\npackage gqlgen\n")
        self.write(f"{directory}/helper.go", "package gqlgen\n")
        output = self.check("--independent", "--base", base, "--plan")
        self.assertIn(f"check-go.sh format ./{directory}/generated.go ./{directory}/helper.go", output)
        self.assertIn(f"check-go.sh complexity ./{directory}/helper.go", output)
        self.assertIn("/gqlgen-pg] GOWORK=off go vet -mod=readonly", output)
        self.assertIn("/gqlgen-pg] GOWORK=off go test -mod=readonly", output)

    def test_independent_checks_redis_when_its_embedded_script_changes(self):
        directory = "pkg/lux/cache/redis"
        embedded = f"{directory}/rate_limit.lua"
        self.write(f"{directory}/go.mod", "module fixture.test/redis\n\ngo 1.23\n")
        self.write(f"{directory}/rate_limit.go", 'package redis\n\nimport _ "embed"\n\n'
                   '//go:embed rate_limit.lua\nvar script string\n')
        self.write(embedded, "return 1\n")
        self.write("pkg/codegen/stub.go", "package codegen\n")
        self.write("tests/sdk-interop/stub.go", "package interop\n")
        self.git("add", directory, "pkg/codegen", "tests/sdk-interop")
        base = self.git("write-tree")
        self.write(embedded, "return 2\n")
        output = self.check("--base", base, "--plan")
        self.assertIn(f"./{directory}", output)
        self.assertNotIn("lint.sh", output)
        self.assertIn(f"[{directory}] GOWORK=off go list -test -deps",
                      self.check("--independent", "--base", base, "--plan"))
        (self.root / embedded).unlink()
        self.assertIn("no matching files found", self.check("--independent", "--base", base, fail=True))

    def test_independent_checks_cli_when_the_pg_manifest_changes(self):
        pg = "pkg/lux/pg"
        self.write(f"{pg}/go.mod", "module fixture.test/pg\n\ngo 1.23\n")
        self.git("add", pg)
        base = self.git("write-tree")
        self.write(f"{pg}/go.mod", "module fixture.test/pg\n\ngo 1.24\n")
        output = self.check("--independent", "--base", base, "--plan")
        self.assertIn(f"[{pg}] GOWORK=off go list -test -deps", output)
        self.assertIn("[cmd/luxo] GOWORK=off go list -test -deps", output)
        (self.root / f"{pg}/go.mod").unlink()
        self.assertIn(f"missing Go module manifest: {pg}/go.mod",
                      self.check("--independent", "--base", base, "--plan", fail=True))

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

    def test_sdk_templates_use_verified_go_owners_and_keep_sdk_checks(self):
        interop = "tests/sdk-interop/"
        self.write(interop + "server.go", 'package interop\n\nimport _ "embed"\n\n'
                   '//go:embed server.go.txt\nvar source string\n')
        self.write(interop + "server_test.go", 'package interop\n\nimport "embed"\n\n'
                   '//go:embed server.go.txt gateway.go.txt\nvar inputs embed.FS\n')
        self.write("pkg/c/c.go", 'package c\n\nimport _ "example.org/check/tests/sdk-interop"\n')
        self.write(interop + "server.go.txt", "old")
        self.write(interop + "gateway.go.txt", "old")
        self.git("add", "tests", "pkg/c")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "embed"))
        self.write(interop + "gateway.go.txt", "new")
        plan = self.check("--plan")
        for command in ("-count=1 ./tests/sdk-interop", "pnpm", "test/go_interop_test.dart", "gradle"):
            self.assertIn(command, plan)
        for unrelated in ("lint.sh", "./pkg/c", "./pkg/a", "stage_release.py"):
            self.assertNotIn(unrelated, plan)
        self.write(interop + "server.go.txt", "new")
        plan = self.check("--plan")
        self.assertIn("./pkg/c", plan)
        self.assertNotIn("lint.sh", plan)
        self.write(interop + "unknown.go.txt", "new")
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

    def test_kotlin_gradle_inputs_select_the_environment_test_in_the_offline_plan(self):
        wrapper = "packages/kotlin/gradle/wrapper/gradle-wrapper.properties"
        plugin = "packages/kotlin/gradle-plugin/build.gradle.kts"
        self.write(wrapper, "distributionUrl=gradle.zip\n")
        self.write(plugin, "// Gradle plugin configuration\n")
        plan = self.check("--plan")
        self.assertIn(":test :gradle-plugin:test", plan)
        self.assertNotIn("--tests", plan)
        self.assertIn("BuildEnvironmentTest 离线执行", plan)
        (self.root / wrapper).unlink()
        (self.root / plugin).unlink()
        self.write("packages/kotlin/src/main/kotlin/com/luxo/client/Codec.kt", "// Runtime only\n")
        plan = self.check("--plan", "--all")
        self.assertIn(":test :gradle-plugin:test --tests", plan)
        self.assertNotIn("BuildEnvironmentTest", plan)
        self.assertNotIn("go run ./tests/sdk-interop -run", plan)

    def test_dart_readme_checks_web_commands_only_for_the_relevant_guide(self):
        self.write("packages/dart/README.md", "Dart commands\n")
        plan = self.check("--plan")
        self.assertIn("TestDartCIPinsBothSupportedToolchains", plan)
        self.assertNotIn("lint.sh", plan)
        (self.root / "packages/dart/README.md").unlink()
        self.write("packages/react/README.md", "React commands\n")
        self.assertNotIn("TestDartCIPinsBothSupportedToolchains", self.check("--plan"))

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

    def test_dart_test_edits_preserve_real_go_interop_on_shared_changes(self):
        self.write("tests/sdk-interop/main.go", 'package main\n\nimport _ "example.org/check/pkg/a"\n')
        self.git("add", ".")
        baseline = self.git("write-tree")
        self.write("packages/dart/test/int64_test.dart", "")
        self.write("pkg/c/c.go", "package c\n\nconst X = 1\n")
        independent = self.check("--base", baseline, "--plan")
        self.assertIn("test/int64_test.dart", independent)
        self.write("pkg/a/a.go", "package a\n\nconst X = 2\n")
        plan = self.check("--base", baseline, "--plan")
        self.assertRegex(plan, r"-p vm -j [12] test\n")
        self.assertNotIn("go run ./tests/sdk-interop -run", plan)
        self.assertNotIn("gradle --offline", plan)

    def test_staged_dart_resolves_cached_packages_in_the_snapshot(self):
        self.write("scripts/check-node.sh", "exit 0\n")
        self.write("packages/dart/test/web_suite.dart", "staged\n")
        self.git("add", "scripts/check-node.sh", "packages/dart")
        self.write("packages/dart/test/web_suite.dart", "worktree\n")
        self.write(".tmp/bin/dart", """#!/bin/sh
set -eu
[ "$*" = 'pub get --offline' ] && [ "$(cat test/web_suite.dart)" = staged ] || exit 42
mkdir .dart_tool
echo "offline snapshot"
exit 33
""")
        (self.tools / "dart").chmod(0o700)
        self.assertNotIn("dart pub get", self.check("--plan"))
        self.assertNotIn("dart pub get", self.check("--static", "--staged", "--plan"))
        plan = self.check("--staged", "--plan")
        self.assertEqual(plan.count("dart pub get --offline"), 1, plan)
        self.assertLess(plan.index("dart pub get --offline"), plan.index("dart analyze"))
        actual = self.check("--staged", fail=True)
        self.assertIn("offline snapshot", actual)
        self.assertNotIn("dart analyze", actual)
        self.assertFalse((self.root / "packages/dart/.dart_tool").exists())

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

    def test_interop_tools_do_not_hide_pending_sdk_checks(self):
        self.write("tests/sdk-interop/main.go", 'package main\n\nimport _ "example.org/check/pkg/a"\n')
        self.git("add", ".")
        baseline = self.git("write-tree")
        self.write("pkg/a/a.go", "package a\n\nconst X = 7\n")
        for name in ("README.md", "acceptance.sh"):
            with self.subTest(name=name):
                path = "tests/sdk-interop/" + name
                self.write(path, "tooling\n")
                plan = self.check("--base", baseline, "--plan")
                (self.root / path).unlink()
                self.assertEqual(plan.count("SDK interoperability: covered by PR checks"), 1, plan)
                self.assertNotIn("go run ./tests/sdk-interop -run", plan)
        self.write("tests/sdk-interop/schema.luxo", "model Example {}\n")
        plan = self.check("--base", baseline, "--plan")
        self.assertNotIn("SDK interoperability: covered by PR checks", plan)
        self.assertEqual(plan.count("go run ./tests/sdk-interop -run"), 4)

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
        plan = self.check("--plan")
        tests = [line for line in plan.splitlines() if "go test " in line]
        self.assertEqual(len(tests), 2, plan)
        self.assertIn("-count=1 ./scripts/benchrun", tests[0])
        self.assertIn("./pkg/a", tests[1])
        self.assertNotIn("./scripts/benchrun", tests[1])
        self.assertNotIn("./pkg/b", plan)
        static = self.check("--static", "--plan")
        self.assertNotIn("./scripts/benchrun", static)
        self.assertNotIn("go test ", static)

    def test_compiler_benchmark_source_selects_the_existing_frozen_input_test(self):
        shutil.copy(SCRIPTS / "compiler_benchmark_test.go", self.root / "scripts")
        fixture = "pkg/semantic/analyzer_bench_test.go"
        self.write("pkg/semantic/analyzer.go", "package semantic\n")
        self.write(fixture, "package semantic\n")
        self.git("add", "scripts", "pkg/semantic")
        base = self.git("write-tree")

        self.write("pkg/a/analyzer_bench_test.go", "package a\n")
        self.assertNotIn("TestCompilerBenchmarksUseFrozenInput", self.check("--plan", "--base", base))
        (self.root / "pkg/a/analyzer_bench_test.go").unlink()

        self.write(fixture, "package semantic\n// changed\n")
        plan = self.check("--plan", "--base", base)
        self.assertIn("-run '^TestCompilerBenchmarksUseFrozenInput$'", plan)
        self.assertLess(plan.index("TestCompilerBenchmarksUseFrozenInput"), plan.index("go vet"), plan)
        focus = self.check("--run", "^TestCompilerBenchmarksUseFrozenInput$", "--plan", "--base", base)
        self.assertIn("go vet ./scripts", focus)
        runs = [line for line in focus.splitlines() if "go test " in line]
        self.assertEqual(len(runs), 1, focus)
        self.assertIn("-run '^TestCompilerBenchmarksUseFrozenInput$' ./scripts", runs[0])
        self.assertNotIn("TestCompilerBenchmarksUseFrozenInput", self.check("--static", "--plan", "--base", base))
        self.write("unknown.input", "unknown\n")
        full = self.check("--plan", "--base", base)
        self.assertIn("lint.sh", full)
        self.assertNotIn("TestCompilerBenchmarksUseFrozenInput", full)
        (self.root / "unknown.input").unlink()
        (self.root / fixture).rename(self.root / "pkg/semantic/renamed_bench_test.go")
        self.assertIn("-run '^TestCompilerBenchmarksUseFrozenInput$'", self.check("--plan", "--base", base))
        (self.root / "pkg/semantic/renamed_bench_test.go").unlink()
        self.assertIn("-run '^TestCompilerBenchmarksUseFrozenInput$'", self.check("--plan", "--base", base))

        self.write("README.md", "updated\n")
        plan = self.check("--plan", "--base", base)
        self.assertIn("TestReleaseLicenses", plan)
        self.assertIn("TestCompilerBenchmarksUseFrozenInput", plan)
        self.assertEqual(plan.count("go test ./scripts "), 1, plan)
        for path, content in (("scripts/check_test.py", "# partial tooling change\n"),
                              ("scripts/example.go", "package scripts\n// changed\n")):
            with self.subTest(path=path):
                self.write(path, content)
                plan = self.check("--plan", "--base", base)
                tests = [line for line in plan.splitlines() if "go test " in line and "./scripts" in line.split()]
                self.assertEqual(len(tests), 1, plan)
                self.assertNotIn("-run", tests[0])
                (self.root / path).unlink()

    def test_test_filename_suffix_does_not_select_the_benchmark_runner(self):
        self.write("scripts/benchrun/linked.go", 'package benchrun\n\nconst fixture = "event_contract_test.go"\n')
        self.git("add", "scripts/benchrun")
        self.git("update-ref", "HEAD", self.git("commit-tree", self.git("write-tree"), "-p", "HEAD", "-m", "runner"))
        self.write("pkg/a/contract_test.go", "package a\n")
        self.assertNotIn("./scripts/benchrun", self.check("--plan"))


def load_tests(_loader, tests, _pattern):
    shard = os.environ.get("LUXO_CHECK_TEST_SHARD")
    if not shard:
        return tests
    if shard not in {"0", "1"}:
        raise ValueError(f"Invalid checker test shard: {shard}")
    cases = [case for group in tests for case in group]
    return unittest.TestSuite(cases[int(shard)::2])


if __name__ == "__main__":
    unittest.main()
