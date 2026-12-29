"""Verify merge evidence offline, including unsuccessful and stale runs."""
import io
import os
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest.mock import patch

from verified_merge import main, verified_run

BASE, HEAD, MERGE, PUSH, TREE = (char * 40 for char in "abcde")


class TestVerifiedMerge(unittest.TestCase):
    def setUp(self):
        self.pr = dict(number=7, merged_at="2026-12-27T18:00:00Z", merge_commit_sha=PUSH,
                       base=dict(ref="main", sha=BASE), head=dict(sha=HEAD))
        self.run = dict(id=42, event="pull_request", status="completed", conclusion="success",
                        path=".github/workflows/test.yml", head_sha=HEAD)
        self.artifact = dict(name=f"coverage-7-{MERGE}", expired=False)
        names = ["pr-test-scope", "test", "go-coverage", "codegen-coverage",
                 "runtime-race", "external-go-consumer", "fuzz", "lint",
                 "performance", "performance-scope", "sdk-ts (client)", "sdk-ts (react)",
                 "sdk-ts (vite-plugin)", "sdk-kotlin", "sdk-dart (3.13.0)", "sdk-dart (3.13.4)",
                 "race (0)", "race (1)", "race (2)", "race (3)"]
        self.jobs = [dict(name=name, conclusion="success") for name in names]
        for job in self.jobs:
            if job["name"].startswith("sdk-ts ("):
                checks = ["Test and build package", "Type-check SDK package"]
            elif job["name"] == "external-go-consumer":
                checks = ["Check generated Go interoperability fixture", "Build Luxo CLI",
                          "Generate and compile an external project"]
            elif job["name"].startswith("sdk-dart ("):
                checks = ["Test SDK", "Test JavaScript and Wasm precision and WebSocket adapter"]
            elif job["name"] == "sdk-kotlin":
                checks = ["Test Kotlin SDK and Gradle plugin", "Test external Kotlin consumer",
                          "Test generated Kotlin client against Go",
                          "Test Kotlin gateway responses, errors and stream terminals",
                          "Test old Kotlin SDK against new enum services"]
            else:
                continue
            job["steps"] = [dict(name=check, conclusion="success") for check in checks]
        self.commit = dict(sha=MERGE, parents=[dict(sha=BASE), dict(sha=HEAD)], tree=dict(sha=TREE))
        self.records = {
            f"commits/{PUSH}/pulls": [self.pr],
            f"actions/workflows/test.yml/runs?event=pull_request&head_sha={HEAD}&per_page=1":
                {"workflow_runs": [self.run]},
            "actions/runs/42/artifacts?per_page=100": {"artifacts": [self.artifact]},
            "actions/runs/42/jobs?per_page=100": {"jobs": self.jobs},
            f"git/commits/{MERGE}": self.commit,
        }

    def result(self):
        return verified_run(self.records.__getitem__, PUSH, BASE, TREE)

    def test_scoped_sdk_merges_need_matching_tests_and_parents_without_go_artifacts(self):
        del self.records["actions/runs/42/artifacts?per_page=100"]
        for scope, required in {
            "react-only": ["sdk-ts (react)"],
            "typescript-only": ["sdk-ts (react)", "sdk-ts (client)", "sdk-ts (vite-plugin)"],
            "dart-only": ["sdk-dart (3.13.0)", "sdk-dart (3.13.4)"],
            "kotlin-only": ["sdk-kotlin"],
        }.items():
            with self.subTest(scope=scope):
                self.scoped_jobs(required)
                def result():
                    return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope)

                self.assertEqual(result(), f"42 sdk-7-{MERGE}")
                for job in self.jobs:
                    job["conclusion"] = "skipped"
                    self.assertIsNone(result(), job["name"])
                    job["conclusion"] = "success"
                    for step in job["steps"]:
                        step["conclusion"] = "skipped"
                        self.assertIsNone(result(), step["name"])
                        step["conclusion"] = "success"
                self.commit["parents"].reverse()
                self.assertIsNone(result())
                self.commit["parents"].reverse()
                self.commit["tree"]["sha"] = BASE
                self.assertIsNone(result())
                self.commit["tree"]["sha"] = TREE
                marker = self.jobs[0]["steps"][0]
                for invalid in (f"Classify 6 at {MERGE}", f"Classify 7 at {HEAD}1", "missing"):
                    marker["name"] = invalid
                    self.assertIsNone(result())

    def test_checker_merges_require_project_checks_lint_and_every_affected_sdk(self):
        del self.records["actions/runs/42/artifacts?per_page=100"]
        dart = ["sdk-dart (3.13.0)", "sdk-dart (3.13.4)"]
        for scope, required in (("checks-only", []), ("checks-dart", dart),
                                ("checks-kotlin", ["sdk-kotlin"]), ("checks-mobile", dart + ["sdk-kotlin"])):
            with self.subTest(scope=scope):
                self.scoped_jobs(required)
                for job in self.jobs:
                    job["steps"] = [s for s in job["steps"] if s["name"] != "Check mobile SDK examples"]
                self.jobs.extend([
                    dict(name="project-checks", conclusion="success",
                         steps=[dict(name="Test local checkers and project rules", conclusion="success")]),
                    dict(name="lint", conclusion="success",
                         steps=[dict(name=step, conclusion="success") for step in (
                             "Vet", "Gofmt check", "Gocyclo check", "Check independent Go modules", "Build")]),
                ])

                def result():
                    return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope)

                self.assertEqual(result(), f"42 sdk-7-{MERGE}")
                for job in self.jobs:
                    job["conclusion"] = "skipped"
                    self.assertIsNone(result(), job["name"])
                    job["conclusion"] = "success"
                    for step in job["steps"]:
                        step["conclusion"] = "skipped"
                        self.assertIsNone(result(), step["name"])
                        step["conclusion"] = "success"
                    steps = job["steps"]
                    job["steps"] = []
                    self.assertIsNone(result(), job["name"])
                    job["steps"] = steps + [dict(steps[0], conclusion="skipped")]
                    self.assertIsNone(result(), job["name"])
                    job["steps"] = steps
                self.assertIsNone(verified_run(self.records.__getitem__, PUSH, BASE, "f" * 40, scope=scope))

    def scoped_jobs(self, names):
        m = dict(name=f"Classify 7 at {MERGE}", conclusion="success")
        scope = dict(name="pr-test-scope", conclusion="success", steps=[m])
        self.jobs[:] = [scope]
        for name in names:
            if name == "sdk-kotlin":
                steps = ["Test Kotlin SDK and Gradle plugin", "Test external Kotlin consumer",
                         "Test generated Kotlin client against Go",
                         "Test Kotlin gateway responses, errors and stream terminals",
                         "Test old Kotlin SDK against new enum services", "Check mobile SDK examples"]
            elif name.startswith("sdk-dart"):
                steps = ["Test SDK", "Test JavaScript and Wasm precision and WebSocket adapter"]
                if name == "sdk-dart (3.13.4)":
                    steps.append("Check mobile SDK examples")
            else:
                steps = ["Test and build package", "Type-check SDK package"]
            self.jobs.append(dict(name=name, conclusion="success",
                                  steps=[dict(name=step, conclusion="success") for step in steps]))

    def test_sdk_evidence_cannot_expand_scope_or_substitute_for_go(self):
        self.scoped_jobs(["sdk-ts (react)"])
        for scope in ("typescript-only", "dart-only", "kotlin-only", "go-interop", "full"):
            self.assertIsNone(verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope))
        job = self.jobs[0]
        job["steps"].append(dict(job["steps"][0]))
        self.assertIsNone(verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope="react-only"))

    def test_exact_match(self):
        self.assertEqual(self.result(), f"42 coverage-7-{MERGE}")
        for job in self.jobs:
            with self.subTest(job=job["name"]):
                job["conclusion"] = "skipped"
                self.assertIsNone(self.result())
                job["conclusion"] = "success"

    def test_full_run_also_proves_mobile_interop(self):
        def interop():
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope="go-interop")

        self.assertEqual(interop(), f"42 coverage-7-{MERGE}")
        for job in self.jobs:
            if job["name"].startswith("sdk-dart ("):
                for step in job["steps"]:
                    step["conclusion"] = "skipped"
                    self.assertIsNone(interop())
                    step["conclusion"] = "success"

    def test_only_go_only_can_skip_the_shared_fixture(self):
        def proof(scope):
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope)

        consumer = next(job for job in self.jobs if job["name"] == "external-go-consumer")
        steps = consumer["steps"]
        steps[0]["conclusion"] = "skipped"
        self.assertEqual(proof("go-only"), f"42 coverage-7-{MERGE}")
        for scope in ("go-interop", "full"):
            self.assertIsNone(proof(scope), scope)
        for index, step in enumerate(steps):
            saved = step["conclusion"]
            for status in ("skipped", "failure", "cancelled"):
                if index == 0 and status == "skipped":
                    continue
                step["conclusion"] = status
                self.assertIsNone(proof("go-only"), step)
            step["conclusion"] = saved
            consumer["steps"] = steps[:index] + steps[index + 1:]
            self.assertIsNone(proof("go-only"), step)
            consumer["steps"] = steps

        steps.append(dict(steps[0]))
        self.assertIsNone(proof("go-only"))

    def test_go_only_needs_all_go_checks_and_cannot_prove_interop(self):
        def verify(scope):
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope)

        self.jobs[:] = [job for job in self.jobs if not job["name"].startswith("sdk-")]
        self.assertEqual(verify("go-only"), f"42 coverage-7-{MERGE}")
        for scope in ("go-interop", "full", "unknown", "react-only"):
            self.assertIsNone(verify(scope), scope)
        for job in self.jobs:
            job["conclusion"] = "skipped"
            self.assertIsNone(verify("go-only"), job["name"])
            job["conclusion"] = "success"
        self.artifact["expired"] = True
        self.assertIsNone(verify("go-only"))

    def test_go_interop_requires_vite_evidence(self):
        self.jobs[:] = [job for job in self.jobs if job["name"] not in {"sdk-ts (client)", "sdk-ts (react)"}]
        self.assertIsNone(self.result())

        def interop():
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope="go-interop")

        self.assertEqual(interop(), f"42 coverage-7-{MERGE}")
        vite = next(job for job in self.jobs if job["name"] == "sdk-ts (vite-plugin)")
        for status in ("failure", "skipped", "cancelled"):
            vite["conclusion"] = status
            self.assertIsNone(interop())
        vite["conclusion"] = "success"
        for step in vite["steps"]:
            step["conclusion"] = "skipped"
            self.assertIsNone(interop(), step["name"])
            step["conclusion"] = "success"
        self.jobs.remove(vite)
        self.assertIsNone(interop())

    def test_compiler_scope_keeps_all_compiler_shards_and_fuzz(self):
        def verify(scope):
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope, race_scope="compiler")

        runtime = next(job for job in self.jobs if job["name"] == "runtime-race")
        runtime["conclusion"] = "skipped"
        self.assertEqual(verify("go-interop"), f"42 coverage-7-{MERGE}")
        self.assertIsNone(verify("full"))
        for job in self.jobs:
            if job["name"].startswith("race (") or job["name"] in {"fuzz", "test", "external-go-consumer"}:
                job["conclusion"] = "skipped"
                self.assertIsNone(verify("go-interop"), job["name"])
                job["conclusion"] = "success"
        runtime["conclusion"] = "failure"
        self.assertIsNone(verify("go-interop"))

    def test_cli_scope_requires_evidence_for_explicit_skips(self):
        self.jobs[:] = [job for job in self.jobs if not job["name"].startswith("sdk-")]
        for job in self.jobs:
            if job["name"].startswith("race (") or job["name"] in {"runtime-race", "fuzz"}:
                job["conclusion"] = "skipped"

        def verify(scope="go-only", plan="none"):
            return verified_run(self.records.__getitem__, PUSH, BASE, TREE, scope=scope, race_scope=plan)

        self.assertEqual(verify(), f"42 coverage-7-{MERGE}")
        for scope, plan in (("go-interop", "none"), ("full", "none"), ("go-only", "all"), ("go-only", "invalid")):
            self.assertIsNone(verify(scope, plan))
        for job in self.jobs:
            if job["conclusion"] == "skipped":
                job["conclusion"] = "cancelled"
                self.assertIsNone(verify(), job["name"])
                job["conclusion"] = "skipped"
        self.jobs[:] = [job for job in self.jobs if not job["name"].startswith("race (")]
        self.assertIsNone(verify())
        self.jobs.append(dict(name="race", conclusion="skipped"))
        self.assertEqual(verify(), f"42 coverage-7-{MERGE}")
        self.jobs.append(dict(name="race (0)", conclusion="failure"))
        self.assertIsNone(verify())

    def test_mobile_interop_evidence_is_not_a_full_sdk_run(self):
        for job in self.jobs:
            if job["name"] != "sdk-kotlin" and not job["name"].startswith("sdk-dart ("):
                continue
            for step in job["steps"][:2]:
                step["conclusion"] = "skipped"
            if job["name"].startswith("sdk-dart ("):
                job["steps"].append(dict(name="Test Go interoperability", conclusion="success"))
        self.assertIsNone(self.result())
        with patch.dict(os.environ, EVENT_NAME="push", TESTED_SHA=PUSH, EVENT_BASE_SHA=BASE,
                        CI_TEST_SCOPE="go-interop"), patch("verified_merge.github", side_effect=self.records.__getitem__):
            with redirect_stdout(io.StringIO()):
                self.assertEqual(main(TREE), 0)
                for job in self.jobs:
                    if job["name"] in {"sdk-ts (client)", "sdk-ts (react)"}:
                        continue
                    for step in job.get("steps", []):
                        if step["conclusion"] == "success":
                            step["conclusion"] = "skipped"
                            self.assertEqual(main(TREE), 1)
                            step["conclusion"] = "success"

    def test_complete_run_requires_the_sdk_checks(self):
        for job in self.jobs:
            for step in job.get("steps", []):
                step["conclusion"] = "skipped"
                self.assertIsNone(self.result())
                step["conclusion"] = "success"

    @patch.dict(os.environ, EVENT_NAME="push", TESTED_SHA=PUSH, EVENT_BASE_SHA=BASE)
    def test_push_only(self):
        with patch("verified_merge.github", side_effect=self.records.__getitem__) as api:
            self.assertEqual(main(""), 1)
            api.assert_not_called()
            output = io.StringIO()
            with redirect_stdout(output):
                self.assertEqual(main(TREE), 0)
            self.assertEqual(output.getvalue(), f"42 coverage-7-{MERGE}\n")
            self.pr["merged_at"] = None
            self.assertEqual(main(TREE), 1)
        for error in (OSError("offline"), ValueError(), KeyError(), TypeError()):
            with patch("verified_merge.github", side_effect=error), redirect_stderr(io.StringIO()):
                self.assertEqual(main(TREE), 1)
        with patch.dict(os.environ, EVENT_NAME="pull_request"), patch("verified_merge.github") as api:
            self.assertEqual(main(TREE), 1)
            api.assert_not_called()

    def test_fallback(self):
        for target, key, invalid in [
            (self.pr, "merged_at", None), (self.pr, "merge_commit_sha", HEAD),
            (self.pr["base"], "sha", HEAD), (self.pr["base"], "ref", "feature"),
            (self.pr["head"], "sha", "HEAD"), (self.run, "head_sha", BASE),
            (self.run, "event", "push"), (self.run, "path", ".github/workflows/other.yml"),
            (self.run, "status", "in_progress"), (self.run, "conclusion", "failure"),
            (self.run, "id", "unexpected"),
            (self.artifact, "name", f"coverage-8-{MERGE}"),
            (self.artifact, "name", f"coverage-7-{MERGE}1"),
            (self.artifact, "name", "no merge identity"),
            (self.artifact, "expired", True),
            (self.records, "actions/runs/42/artifacts?per_page=100", {"artifacts": []}),
            (self.commit, "sha", HEAD), (self.commit["tree"], "sha", HEAD),
            (self.commit, "parents", [dict(sha=HEAD), dict(sha=BASE)]),
            (self.commit, "parents", [dict(sha=BASE)]),
            (self.records, f"commits/{PUSH}/pulls", []),
            (self.records, f"commits/{PUSH}/pulls", [self.pr, self.pr]),
        ]:
            with self.subTest(key=key, value=invalid):
                previous, target[key] = target[key], invalid
                self.assertIsNone(self.result())
                target[key] = previous


if __name__ == "__main__":
    unittest.main()
