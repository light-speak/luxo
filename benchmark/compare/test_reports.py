import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from reports import browser, paired
from run import control_paths


def write(path, data):
    path.write_text(json.dumps(data))


class ReportsTest(unittest.TestCase):
    def test_shared_control_returns_partial_evidence_and_removes_mount(self):
        with TemporaryDirectory() as temp:
            base = Path(temp)
            workspace = base / "workspace"
            (workspace / ".tmp").mkdir(parents=True)
            shared = base / "shared"
            shared.mkdir()
            destination = workspace / ".tmp" / "example"
            with self.assertRaisesRegex(RuntimeError, "partial"):
                with control_paths(workspace, destination, None, shared) as (cwd, output, _):
                    self.assertEqual((cwd / "../../.tmp").resolve(), output.parent)
                    output.mkdir()
                    (output / "status.json").write_text("{}")
                    raise RuntimeError("partial")
            self.assertEqual((destination / "status.json").read_text(), "{}")
            self.assertEqual(list(shared.iterdir()), [])

    def test_paired_checks_inventory_and_uses_run_quantiles(self):
        with TemporaryDirectory() as temp:
            directory = Path(temp)
            write(directory / "paired.json", {"Config": {
                "Rounds": 2, "BaselineFramework": "grpc", "CandidateFramework": "luxo-h2-prototype",
            }})
            for side, framework in (("baseline", "grpc"), ("candidate", "luxo-h2-prototype")):
                for number in (1, 2):
                    case = directory / side / f"{number:02d}-{framework}"
                    case.mkdir(parents=True)
                    counts = {"Failures": 0, "Success": number * 20, "ElapsedSeconds": 2,
                              "Throughput": number * 10, "P50Ns": 12, "P95Ns": 20 + number, "P99Ns": 40}
                    write(case / "status.json", {"Round": number, "Framework": framework, "Valid": True, "Error": ""})
                    write(case / "result.json", {"Framework": framework, "Valid": True, "Error": "",
                                                 "Warmup": counts, "Measurement": counts})
            result = paired(directory)["candidate"]
            self.assertEqual(result["requestsPerSecond"], {"min": 10, "median": 15, "max": 20})
            self.assertEqual(result["medianLatencyNs"]["P95Ns"], 21.5)
            (directory / "candidate" / "03-luxo-h2-prototype").mkdir()
            with self.assertRaisesRegex(ValueError, "inventory"):
                paired(directory)

    def test_browser_requires_every_journey(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "measurements.json"
            frameworks = ("a", "b", "c", "d")
            variants = [(app, framework) for app in ("react", "vue") for framework in frameworks]
            runs = [
                {"number": number, "app": app, "kind": framework, "position": (index + number) % 8,
                 **{phase: {"frameMs": number + 10} for phase in ("initial", "next", "detail")}}
                for number in range(1, 9) for index, (app, framework) in enumerate(variants)
            ]
            write(path, {"rows": runs})
            self.assertEqual(browser(path, frameworks, 8)["vue/b"]["detail"], {"p50Ms": 14.5, "p95Ms": 18})
            write(path, {"rows": runs[:-1]})
            with self.assertRaisesRegex(ValueError, "inventory"):
                browser(path, frameworks, 8)
