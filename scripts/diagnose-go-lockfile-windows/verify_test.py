import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from verify import IMPORT, MULTI_STATEMENT_BLOCKS, PACKAGES, REQUIRED_PUBLICATION_BLOCKS, REQUIRED_TESTS, REQUIRED_WINDOWS_ACCESS_BLOCKS, verify_coverage, verify_results


def fixture(target):
    events = []
    for package, tests in REQUIRED_TESTS[target].items():
        name = IMPORT + package
        events.extend({"Package": name, "Action": "pass", "Test": test} for test in tests)
        events.append({"Package": name, "Action": "pass"})
    return events


def jsonlines(events):
    return "\n".join(json.dumps(event) for event in events)


class VerifyNativeTest(unittest.TestCase):
    def test_requires_regressions_from_their_own_package(self):
        events = fixture("linux")
        self.assertEqual(set(verify_results(jsonlines(events), "linux")), set(PACKAGES))
        missing = next(event for event in events if event.get("Test") == "TestSaveShortWritePreservesPreviousLock")
        missing["Package"] = IMPORT + PACKAGES[0]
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
                with self.assertRaisesRegex(RuntimeError, "missing required tests"):
                    verify_results(jsonlines(events), target)

    def test_rejects_skipped_required_test_even_if_also_reported_as_passed(self):
        events = fixture("windows")
        events.append({"Package": IMPORT + PACKAGES[0], "Action": "skip",
                       "Test": "TestWindowsReplacePreservesNativeSymlinkCycleError"})
        with self.assertRaisesRegex(RuntimeError, "skipped required tests"):
            verify_results(jsonlines(events), "windows")

    def test_requires_both_native_coverage_packages_and_mode(self):
        with TemporaryDirectory(dir=Path(__file__).parent) as tmp:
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
        with TemporaryDirectory(dir=Path(__file__).parent) as tmp:
            coverage = Path(tmp) / "coverage.out"
            rows = [f"{IMPORT}{PACKAGES[1]}/probe.go:1.1,2.2 1 1\n"]
            rows.extend(f"{IMPORT}{PACKAGES[0]}/filepublish.go:{block} {MULTI_STATEMENT_BLOCKS.get(('filepublish.go', block), 1)} 1\n"
                        for block in REQUIRED_PUBLICATION_BLOCKS["windows"])
            access = [f"{IMPORT}{PACKAGES[0]}/access_windows.go:{block} 1 1\n"
                      for block in REQUIRED_WINDOWS_ACCESS_BLOCKS]
            coverage.write_text("mode: set\n" + "".join(rows + access), encoding="utf-8")
            self.assertEqual(verify_coverage(coverage, "set", "windows"), REQUIRED_PUBLICATION_BLOCKS["windows"])
            coverage.write_text("mode: set\n" + "".join(rows + access[:-1]) + access[-1].replace("access_windows.go", "filepublish.go"), encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "required publication block not covered: access_windows.go:128"):
                verify_coverage(coverage, "set", "windows")
