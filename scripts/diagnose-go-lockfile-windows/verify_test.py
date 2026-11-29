import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
import os

import verify
from verify import IMPORT, MULTI_STATEMENT_BLOCKS, PACKAGES, REQUIRED_PUBLICATION_BLOCKS, REQUIRED_TESTS, REQUIRED_WINDOWS_ACCESS_BLOCKS, verify_coverage, verify_results

TEST_TMP = Path(__file__).resolve().parents[2] / ".tmp"


def fixture(target):
    events = []
    for package, tests in REQUIRED_TESTS[target].items():
        name = IMPORT + package
        for test in tests:
            events.extend({"Package": name, "Action": action, "Test": test} for action in ("run", "pass"))
        events.append({"Package": name, "Action": "pass"})
    return events


def jsonlines(events):
    return "\n".join(json.dumps(event) for event in events)


class VerifyNativeTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        TEST_TMP.mkdir(exist_ok=True)

    @classmethod
    def tearDownClass(cls):
        if TEST_TMP.is_dir() and not any(TEST_TMP.iterdir()):
            TEST_TMP.rmdir()

    def test_requires_regressions_from_their_own_package(self):
        events = fixture("linux")
        self.assertEqual(set(verify_results(jsonlines(events), "linux")), set(PACKAGES))
        for event in events:
            if event.get("Test") == "TestSaveShortWritePreservesPreviousLock":
                event["Package"] = IMPORT + PACKAGES[0]
        with self.assertRaisesRegex(RuntimeError, "missing required tests"):
            verify_results(jsonlines(events), "linux")

    def test_rejects_partial_and_failed_native_results(self):
        events = fixture("windows")
        self.assertEqual(set(verify_results(jsonlines(events), "windows")), set(PACKAGES))
        with self.assertRaisesRegex(RuntimeError, "missing unique package pass"):
            verify_results(jsonlines(events[:-1]), "windows")
        events[-1]["Action"] = "fail"
        with self.assertRaisesRegex(RuntimeError, "failed test or package"):
            verify_results(jsonlines(events), "windows")

    def test_requires_changed_destination_subtests_and_platform_specific_tests(self):
        for target, test in (
            ("linux", "TestReplaceRejectsNonRegularUnixPath"),
            ("windows", "TestWindowsOpenExistingRejectsNonRegularMetadata"),
            ("windows", "TestWindowsLinkTargetInheritsVolumeForRootRelativePath"),
            ("windows", "TestReplaceExistingRejectsChangedDestination/replaced"),
            ("windows", "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/first"),
            ("windows", "TestWindowsReplacePreservesNativeSymlinkTargets/absolute"),
            ("windows", "TestWindowsStagePreservesSourceWhenParentIsMissing"),
            ("windows", "TestWindowsStageRejectsUnpreservedAccessMetadata/descriptor-mismatch"),
        ):
            with self.subTest(target=target, test=test):
                events = fixture(target)
                event = next(event for event in events if event.get("Test") == test)
                event["Action"] = "skip"
                with self.assertRaisesRegex(RuntimeError, "skipped test"):
                    verify_results(jsonlines(events), target)

    def test_rejects_skipped_required_test_even_if_also_reported_as_passed(self):
        events = fixture("windows")
        events.append({"Package": IMPORT + PACKAGES[0], "Action": "skip",
                       "Test": "TestWindowsReplacePreservesNativeSymlinkCycleError"})
        with self.assertRaisesRegex(RuntimeError, "skipped test"):
            verify_results(jsonlines(events), "windows")

    def test_requires_both_native_coverage_packages_and_mode(self):
        with TemporaryDirectory(dir=TEST_TMP) as tmp:
            coverage = Path(tmp) / "coverage.out"
            rows = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            rows.extend(f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} 1 1\n" for block in REQUIRED_PUBLICATION_BLOCKS["linux"])
            coverage.write_text("mode: atomic\n" + "".join(rows), encoding="utf-8")
            self.assertEqual(verify_coverage(coverage, "atomic", "linux"), REQUIRED_PUBLICATION_BLOCKS["linux"])
            with self.assertRaisesRegex(RuntimeError, "coverage mode differs"):
                verify_coverage(coverage, "set", "linux")
            coverage.write_text("mode: atomic\n" + rows[1], encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "missing profile"):
                verify_coverage(coverage, "atomic", "linux")
            coverage.write_text("mode: atomic\n" + "".join(rows[:-1]) + rows[-1].replace("1 1\n", "1 0\n"), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "required publication block not covered: filepublish.go:181"):
                verify_coverage(coverage, "atomic", "linux")

    def test_requires_windows_access_blocks_from_the_access_source(self):
        with TemporaryDirectory(dir=TEST_TMP) as tmp:
            coverage = Path(tmp) / "coverage.out"
            rows = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            rows.extend(f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} {MULTI_STATEMENT_BLOCKS.get(('filepublish.go', block), 1)} 1\n"
                        for block in REQUIRED_PUBLICATION_BLOCKS["windows"])
            access = windows_access_rows()
            coverage.write_text("mode: set\n" + "".join(rows + access), encoding="utf-8")
            self.assertEqual(verify_coverage(coverage, "set", "windows"), REQUIRED_PUBLICATION_BLOCKS["windows"])
            prefix = f"{IMPORT}{PACKAGES[0]}/access_windows.go:{REQUIRED_WINDOWS_ACCESS_BLOCKS[-1]} "
            changed = [row.replace("access_windows.go", "filepublish.go") if row.startswith(prefix) else row for row in access]
            coverage.write_text("mode: set\n" + "".join(rows + changed), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "required publication block not covered: access_windows.go:168"):
                verify_coverage(coverage, "set", "windows")

    def test_rejects_any_skip_even_outside_required_names(self):
        events = fixture("windows")
        events.append({"Package": IMPORT + PACKAGES[0], "Action": "skip", "Test": "TestAnotherNativeBoundary"})
        with self.assertRaisesRegex(RuntimeError, "skipped test"):
            verify_results(jsonlines(events), "windows")

    def test_requires_unique_run_and_pass(self):
        events = fixture("windows")
        duplicate = next(row.copy() for row in events if row.get("Test") and row["Action"] == "pass")
        events.append(duplicate)
        with self.assertRaisesRegex(RuntimeError, "unique test run/pass"):
            verify_results(jsonlines(events), "windows")
        events = [row for row in fixture("windows") if row["Action"] != "run"]
        with self.assertRaisesRegex(RuntimeError, "missing required tests"):
            verify_results(jsonlines(events), "windows")

    def test_preserves_prior_windows_hits_and_physical_denominator(self):
        with TemporaryDirectory(dir=TEST_TMP) as temporary:
            coverage = Path(temporary) / "coverage.out"
            common = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            common += [f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} {MULTI_STATEMENT_BLOCKS.get(('filepublish.go', block), 1)} 1\n"
                       for block in REQUIRED_PUBLICATION_BLOCKS["windows"]]
            access = windows_access_rows()
            selected = next(block for block, value in verify.PREVIOUS_WINDOWS_ACCESS_PROFILE.items()
                            if value[1] and block not in REQUIRED_WINDOWS_ACCESS_BLOCKS)
            prefix = f"{IMPORT}{PACKAGES[0]}/access_windows.go:{selected} "
            cold = [row.rsplit(" ", 1)[0] + " 0\n" if row.startswith(prefix) else row for row in access]
            coverage.write_text("mode: set\n" + "".join(common + cold), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "lost previous Windows access hit"):
                verify_coverage(coverage, "set", "windows")
            selected = next(block for block, value in verify.PREVIOUS_WINDOWS_ACCESS_PROFILE.items()
                            if not value[1] and block not in REQUIRED_WINDOWS_ACCESS_BLOCKS)
            prefix = f"{IMPORT}{PACKAGES[0]}/access_windows.go:{selected} "
            coverage.write_text("mode: set\n" + "".join(common + [row for row in access if not row.startswith(prefix)]), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "Windows access physical profile differs"):
                verify_coverage(coverage, "set", "windows")

    def test_fixed_diagnostic_parent_and_modified_paths(self):
        active = "f" * 40
        environment = {"GITHUB_REPOSITORY": "light-speak/luxo", "GITHUB_REF": verify.BRANCH,
                       "GITHUB_EVENT_NAME": "push", "RUNNER_KIND": "github-hosted", "GITHUB_SHA": active}
        answers = [active, verify.DIAGNOSTIC_PARENT, "\n".join("M\t" + path for path in verify.DIAGNOSTIC_PATHS)]
        with patch.dict(os.environ, environment), patch.object(verify, "git", side_effect=answers):
            self.assertEqual(verify.bind_diagnostic(Path.cwd()), active)
        for wrong in ([active, "0" * 40], [active, verify.DIAGNOSTIC_PARENT,
                       "\n".join("A\t" + path for path in verify.DIAGNOSTIC_PATHS)]):
            with patch.dict(os.environ, environment), patch.object(verify, "git", side_effect=wrong):
                with self.assertRaises(RuntimeError):
                    verify.bind_diagnostic(Path.cwd())

    def test_requires_complete_verify_comparison_event(self):
        events = [event for event in fixture("windows") if
                  event.get("Test") != "TestWindowsVerifyPropagatesAbsoluteComparisonError"]
        with self.assertRaisesRegex(RuntimeError, "missing required tests"):
            verify_results(jsonlines(events), "windows")

    def test_requires_actual_compare_error_block(self):
        with TemporaryDirectory(dir=TEST_TMP) as temporary:
            coverage = Path(temporary) / "coverage.out"
            rows = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            rows += [f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} {MULTI_STATEMENT_BLOCKS.get(('filepublish.go', block), 1)} 1\n"
                     for block in REQUIRED_PUBLICATION_BLOCKS["windows"]]
            prefix = f"{IMPORT}{PACKAGES[0]}/access_windows.go:121.5,122.1 "
            access = [row.rsplit(" ", 1)[0] + " 0\n" if row.startswith(prefix) else row
                      for row in windows_access_rows()]
            coverage.write_text("mode: set\n" + "".join(rows + access), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "required publication block not covered: access_windows.go:121"):
                verify_coverage(coverage, "set", "windows")

    def test_requires_native_resolver_error_events(self):
        for test in ("TestWindowsReplacePreservesInvalidDestinationError",
                     "TestWindowsResolveTargetPreservesRemovedLinkError",
                     "TestWindowsResolveTargetKeepsLinkBudgetAfterReplacement"):
            with self.subTest(test=test):
                events = [event for event in fixture("windows") if event.get("Test") != test]
                with self.assertRaisesRegex(RuntimeError, "missing required tests"):
                    verify_results(jsonlines(events), "windows")

    def test_requires_native_resolver_error_blocks(self):
        with TemporaryDirectory(dir=TEST_TMP) as temporary:
            coverage = Path(temporary) / "coverage.out"
            baseline = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            baseline += [f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} {MULTI_STATEMENT_BLOCKS.get(('filepublish.go', block), 1)} 1\n"
                         for block in REQUIRED_PUBLICATION_BLOCKS["windows"]]
            for block in ("185.4,186.1", "192.4,193.1", "200.2,200.98"):
                with self.subTest(block=block):
                    prefix = f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} "
                    changed = [line.rsplit(" ", 1)[0] + " 0\n" if line.startswith(prefix) else line for line in baseline]
                    coverage.write_text("mode: set\n" + "".join(changed + windows_access_rows()), encoding="utf-8")
                    with self.assertRaisesRegex(RuntimeError, "required publication block not covered: filepublish.go"):
                        verify_coverage(coverage, "set", "windows")


    def test_binds_native_stat_observation_and_coverage(self):
        event = {"Package": IMPORT + PACKAGES[0], "Action": "output", "Test": verify.STAT_PROBE_TEST + "/restricted"}
        cold = {"cold": [verify.STAT_PROBE_BLOCK]}
        hot = {"cold": []}
        for outcome in ("access-denied", "stat-succeeded", "inheritance-unavailable", "security-query-failed"):
            with self.subTest(outcome=outcome):
                observation = {**event, "Output": f"restricted-reparse-stat={outcome} (control=0x400)\n"}
                profile = hot if outcome == "access-denied" else cold
                self.assertEqual(verify.verify_restricted_stat_probe(jsonlines([observation]), profile),
                                 {"outcome": outcome, "nativeStatErrorBlockHit": outcome == "access-denied"})
        denied = {**event, "Output": "restricted-reparse-stat=access-denied (control=0x400)\n"}
        with self.assertRaisesRegex(RuntimeError, "Stat denial did not hit"):
            verify.verify_restricted_stat_probe(jsonlines([denied]), cold)
        for observations in ([], [denied, denied], [{**denied, "Test": verify.STAT_PROBE_TEST}]):
            with self.assertRaisesRegex(RuntimeError, "missing or invalid restricted reparse Stat observation"):
                verify.verify_restricted_stat_probe(jsonlines(observations), hot)


    def test_requires_loopback_stat_denial_and_exact_coverage(self):
        event = {"Package": IMPORT + PACKAGES[0], "Action": "output", "Test": verify.LOOPBACK_STAT_TEST,
                 "Output": "loopback-stat=access-denied (control=0x8404, op=GetFileInformationByHandle, source-preserved=1)\n"}
        profile = {"total": 104, "cold": ["33.3,34.1", "175.5,176.1"]}
        self.assertEqual(verify.verify_loopback_stat_probe(jsonlines([event]), profile),
                         {"statDenied": True, "sourcePreserved": True, "nativeStatErrorBlockHit": True})
        for events in ([], [event, event], [{**event, "Test": "TestWrong"}],
                       [{**event, "Output": event["Output"].replace("preserved=1", "preserved=0")}]):
            with self.assertRaisesRegex(RuntimeError, "missing native loopback Stat"):
                verify.verify_loopback_stat_probe(jsonlines(events), profile)
        for changed in ({**profile, "total": 103}, {**profile, "cold": [verify.STAT_PROBE_BLOCK]}):
            with self.assertRaisesRegex(RuntimeError, "did not cover the production block"):
                verify.verify_loopback_stat_probe(jsonlines([event]), changed)

    def test_binds_real_native_callback_observation_to_physical_hit(self):
        control = callback_event("standard-control", "represented-stage-succeeded")
        for outcome in ("native-rejected", "not-retained", "represented-stage-rejected", "represented-stage-succeeded"):
            with self.subTest(outcome=outcome):
                events = jsonlines([control, callback_event("opaque-callback", outcome)])
                result = verify.verify_opaque_callback_probe(events, {"cold": [verify.OPAQUE_PROBE_BLOCK]})
                self.assertFalse(result["newErrorEvidence"])
                self.assertTrue(result["notAnExemption"])
        events = jsonlines([control, callback_event("opaque-callback", "sddl-unrepresentable")])
        result = verify.verify_opaque_callback_probe(events, {"cold": []})
        self.assertTrue(result["newErrorEvidence"])
        self.assertFalse(result["requiresReview"])
        with self.assertRaisesRegex(RuntimeError, "did not hit production propagation"):
            verify.verify_opaque_callback_probe(events, {"cold": [verify.OPAQUE_PROBE_BLOCK]})
        for outcome in ("native-rejected", "not-retained", "represented-stage-succeeded"):
            with self.subTest(outcome=outcome):
                events = jsonlines([control, callback_event("opaque-callback", outcome)])
                with self.assertRaisesRegex(RuntimeError, "error block changed"):
                    verify.verify_opaque_callback_probe(events, {"cold": []})
        events = jsonlines([control, callback_event("opaque-callback", "represented-stage-rejected")])
        self.assertTrue(verify.verify_opaque_callback_probe(events, {"cold": []})["requiresReview"])

    def test_rejects_missing_duplicate_or_unbound_native_callback_observation(self):
        control = callback_event("standard-control", "represented-stage-succeeded")
        sample = callback_event("opaque-callback", "sddl-unrepresentable")
        for events in ([sample], [control], [control, sample, sample],
                       [control, {**sample, "Package": IMPORT + PACKAGES[1]}],
                       [control, {**sample, "Test": verify.OPAQUE_PROBE_TEST}],
                       [control, {**sample, "Action": "pass"}]):
            with self.subTest(events=events):
                with self.assertRaisesRegex(RuntimeError, "missing or duplicate"):
                    verify.verify_opaque_callback_probe(jsonlines(events), {"cold": []})
        with self.assertRaisesRegex(RuntimeError, "ordinary native ACE control failed"):
            verify.verify_opaque_callback_probe(jsonlines([
                callback_event("standard-control", "native-rejected"), sample]), {"cold": []})
        with self.assertRaisesRegex(RuntimeError, "unknown native callback outcome"):
            verify.verify_opaque_callback_probe(jsonlines([
                control, callback_event("opaque-callback", "unknown")]), {"cold": []})

    def test_requires_a_protected_acl_and_exact_restoration_for_each_native_callback_sample(self):
        control = callback_event("standard-control", "represented-stage-succeeded")
        sample = callback_event("opaque-callback", "sddl-unrepresentable")
        cold = {"cold": []}
        for replacement in (
            {"Output": sample["Output"].replace(" protected-explicit=1", "")},
            {"Output": sample["Output"].replace(" restored=1", " restored=0")},
            {"Output": sample["Output"].replace(" retained=1", " retained=0")},
        ):
            with self.subTest(replacement=replacement):
                with self.assertRaisesRegex(RuntimeError, "invalid protected native callback evidence"):
                    verify.verify_opaque_callback_probe(jsonlines([control, {**sample, **replacement}]), cold)

    def test_requires_only_native_auto_inheritance_normalization_and_exact_restore(self):
        control = callback_event("standard-control", "represented-stage-succeeded")
        sample = callback_event("opaque-callback", "sddl-unrepresentable")
        equivalent = sample["Output"].replace("0x9004->", "0x9404->")
        result = verify.verify_reproduced_callback_probe(jsonlines([control, {**sample, "Output": equivalent}]), {"cold": []})
        self.assertEqual(result["baselineControls"]["opaque-callback"], {"original": "0x9404", "normalized": "0x9404"})
        for wrong, message in (
            (sample["Output"].replace("0x9004", "0x8004"), "unexpected native DACL normalization"),
            (sample["Output"].replace("->0x9404", "->0x9405"), "unexpected native DACL normalization"),
            (sample["Output"].replace("0x9004->0x9404", "0x9404->0x9004"), "unexpected native DACL normalization"),
            (sample["Output"].replace("restored-control=0x9404", "restored-control=0x9004"), "native restore did not match"),
            (sample["Output"].replace("baseline-control=", "baseline-missing="), "invalid native DACL baseline"),
        ):
            with self.subTest(wrong=wrong):
                with self.assertRaisesRegex(RuntimeError, message):
                    verify.verify_reproduced_callback_probe(jsonlines([control, {**sample, "Output": wrong}]), {"cold": []})
        with self.assertRaisesRegex(RuntimeError, "previously observed native callback error was not reproduced"):
            verify.verify_reproduced_callback_probe(jsonlines([
                control, callback_event("opaque-callback", "represented-stage-succeeded")]), {"cold": [verify.OPAQUE_PROBE_BLOCK]})

    def test_requires_new_native_callback_root_and_both_subtests(self):
        for suffix in ("", "/standard-control", "/opaque-callback"):
            events = [event for event in fixture("windows") if
                      event.get("Test") != verify.OPAQUE_PROBE_TEST + suffix]
            with self.subTest(suffix=suffix):
                with self.assertRaisesRegex(RuntimeError, "missing required tests"):
                    verify_results(jsonlines(events), "windows")


def callback_event(suffix, outcome):
    retained = int(outcome not in {"native-rejected", "not-retained"})
    return {"Package": IMPORT + PACKAGES[0], "Action": "output",
            "Test": verify.OPAQUE_PROBE_TEST + "/" + suffix,
            "Output": (f"opaque-callback-sddl={outcome} protected-explicit=1 retained={retained} restored=1 "
                       "baseline-control=0x9004->0x9404 restored-control=0x9404\n")}


def windows_access_rows():
    return [f"{IMPORT}{PACKAGES[0]}/access_windows.go:{block} {value[0]} {int(value[1] or block in REQUIRED_WINDOWS_ACCESS_BLOCKS)}\n"
            for block, value in verify.PREVIOUS_WINDOWS_ACCESS_PROFILE.items()]


class WindowsNormalizerTests(unittest.TestCase):
    def test_requires_both_observations_and_real_error_block(self):
        def event(test, outcome):
            return {"Action": "output", "Package": IMPORT + PACKAGES[0],
                    "Test": verify.OPAQUE_PROBE_TEST + "/" + test,
                    "Output": f"windows-normalizer={outcome} input-preserved=1\n"}

        control = event("standard-control", "represented")
        rejection = event("opaque-callback", "sddl-unrepresentable")
        actual = verify.verify_native_normalizer(jsonlines([control, rejection]), {"cold": []})
        self.assertTrue(actual["inputPreserved"])
        self.assertTrue(actual["sddlErrorBlockHit"])
        for wrong in ([control], [rejection], [control, rejection, rejection],
                      [control, {**rejection, "Output": "windows-normalizer=sddl-unrepresentable input-preserved=0"}]):
            with self.subTest(wrong=wrong):
                with self.assertRaisesRegex(RuntimeError, "normalizer input and preservation"):
                    verify.verify_native_normalizer(jsonlines(wrong), {"cold": []})
        with self.assertRaisesRegex(RuntimeError, "normalizer error block not covered"):
            verify.verify_native_normalizer(jsonlines([control, rejection]),
                                            {"cold": [verify.NORMALIZER_ERROR_BLOCK]})

    def test_second_read_requires_the_exact_native_case_and_coverage(self):
        observation = {"Action": "output", "Package": IMPORT + PACKAGES[0],
                       "Test": verify.OPAQUE_PROBE_TEST + "/opaque-callback",
                       "Output": "windows-verification-readback=sddl-unrepresentable first-represented=1\n"}
        actual = verify.verify_native_second_read(jsonlines([observation]), {"cold": []})
        self.assertTrue(actual["secondReadErrorBlockHit"])
        for wrong in ([], [observation, observation], [{**observation, "Test": verify.OPAQUE_PROBE_TEST}]):
            with self.subTest(wrong=wrong):
                with self.assertRaisesRegex(RuntimeError, "native second read evidence differs"):
                    verify.verify_native_second_read(jsonlines(wrong), {"cold": []})
        with self.assertRaisesRegex(RuntimeError, "native second read block not covered"):
            verify.verify_native_second_read(jsonlines([observation]), {"cold": [verify.READBACK_ERROR_BLOCK]})


if __name__ == "__main__":
    unittest.main(verbosity=2)
