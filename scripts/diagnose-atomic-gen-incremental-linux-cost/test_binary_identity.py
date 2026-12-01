"""Check that only the verified root Save control permits identical binaries."""

from pathlib import Path
import runpy
import unittest
from unittest.mock import patch


RUNNER = runpy.run_path(str(Path(__file__).with_name("run.py")))
verify = RUNNER["verify_binary_identity"]


class BinaryIdentityTest(unittest.TestCase):
    def setUp(self):
        self.sources = {role: Path(role) for role in ("MarkerGen", "Gen")}
        self.digests = {role: "a" * 64 for role in self.sources}
        self.trees = RUNNER["SAVE_CONTROL_TREES"].copy()
        self.changed = RUNNER["SAVE_CONTROL_PATHS"].copy()

    def run_case(self, suite="save", scope="structure-parent", profile="short"):
        def fake_git(*args, cwd):
            if args == ("git", "write-tree"):
                return self.trees[cwd.name]
            self.assertEqual(args, (
                "git", "diff-tree", "--no-commit-id", "--no-renames", "--name-only", "-r",
                self.trees["MarkerGen"], self.trees["Gen"],
            ))
            return "\n".join(self.changed)

        with patch.dict(verify.__globals__, {"cmd": fake_git}):
            return verify(suite, scope, profile, self.sources, self.digests)

    def test_exact_equal_save_source_pair(self):
        result = self.run_case()
        self.assertEqual(result["kind"], "same-binary-control")
        self.assertEqual(result["trees"], self.trees)
        self.assertEqual(result["changedPaths"], self.changed)

    def test_scope_suite_and_profile_do_not_accept_identical_binaries(self):
        for suite, scope, profile in (
            ("gen", "structure-parent", "short"),
            ("save", "release", "short"),
            ("save", "structure-parent", "full"),
        ):
            with self.subTest(suite=suite, scope=scope, profile=profile):
                with self.assertRaisesRegex(ValueError, "expected distinct"):
                    self.run_case(suite, scope, profile)

    def test_regular_distinct_binaries(self):
        self.digests["Gen"] = "b" * 64
        self.assertEqual(self.run_case(suite="gen"), {"kind": "distinct"})
        with self.assertRaisesRegex(ValueError, "expected identical"):
            self.run_case()

    def test_source_identity_changes_fail(self):
        self.changed.append("pkg/lockfile/lockfile.go")
        with self.assertRaisesRegex(ValueError, "verified CLI paths"):
            self.run_case()
        self.trees["Gen"] = "b" * 40
        with self.assertRaisesRegex(ValueError, "wrong Save control trees"):
            self.run_case()

    def test_wrong_binary_role_or_unbound_digest_fails(self):
        self.digests["MarkerGen"] = "not-a-digest"
        with self.assertRaisesRegex(ValueError, "invalid exact-arms binary evidence"):
            self.run_case()
        del self.digests["MarkerGen"]
        with self.assertRaisesRegex(ValueError, "invalid exact-arms binary evidence"):
            self.run_case()


if __name__ == "__main__":
    unittest.main(verbosity=2)
