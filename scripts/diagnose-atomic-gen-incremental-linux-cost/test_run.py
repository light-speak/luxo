import json
import os
from pathlib import Path
import runpy
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch


RUNNER = Path(__file__).with_name("run.py")
CANDIDATE = "performance gate requires confirmation for 1 regression candidate(s)\n"


class DiagnosticRunnerTest(unittest.TestCase):
    def setUp(self):
        self.runner = runpy.run_path(str(RUNNER))["evaluate"].__globals__
        scratch = self.runner["ROOT"] / ".tmp"
        scratch.mkdir(exist_ok=True)
        directory = TemporaryDirectory(dir=scratch, prefix="cli-runner-test-")
        self.addCleanup(directory.cleanup)
        self.output = Path(directory.name)

    def evaluate(self, signals, product_status=0):
        collected = []
        invoked = []

        def collect(label, roles, *_):
            collected.append((label, roles))
            return (label + "-first", label + "-second")

        def decision(_tools, label, *inputs):
            invoked.append((label, inputs))
            if label == "exact-incremental":
                return product_status
            if label in signals:
                (self.output / (label + ".gate.txt")).write_text(signals[label])
                return 1
            return 0

        engine = {
            **self.runner["ENGINE"],
            "gate": lambda _tools, label, inputs: (label, inputs),
            "evaluate": decision,
        }
        with patch.dict(self.runner, {"collect": collect, "ENGINE": engine, "OUT": self.output}):
            code = self.runner["evaluate"]("gen", "test", None, None, {"Main": None, "Gen": None},
                                           None, None, None)
        result = json.loads((self.output / "result.json").read_bytes())
        return code, result, collected, invoked

    def test_no_control_signal_keeps_the_original_schedule(self):
        code, result, collected, _ = self.evaluate({})
        self.assertEqual(code, 0)
        self.assertEqual([label for label, _ in collected], ["AA", "primary", "GG", "confirmation"])
        self.assertEqual(result["controlConfirmations"], {})

    def test_control_signal_requires_an_independent_bidirectional_block(self):
        code, result, collected, invoked = self.evaluate({"AA-reverse": CANDIDATE})
        self.assertEqual(code, 0)
        self.assertEqual(result["controls"]["AA"], {"forward": 0, "reverse": 1})
        self.assertEqual(result["controlConfirmations"]["AA"], {"forward": 0, "reverse": 0})
        self.assertEqual(collected[-1], ("AA-control-confirmation", ("Main", "Main")))
        second = "AA-control-confirmation"
        self.assertIn((second + "-reverse", ((second + "-reverse", (second + "-second", second + "-first")),)),
                      invoked)

    def test_second_control_signal_or_product_failure_blocks(self):
        code, result, _, _ = self.evaluate({"AA-reverse": CANDIDATE, "AA-control-confirmation": CANDIDATE})
        self.assertEqual(code, 1)
        self.assertFalse(result["controlsPassed"])
        code, result, _, _ = self.evaluate({"AA-reverse": CANDIDATE}, product_status=1)
        self.assertEqual(code, 1)
        self.assertEqual(result["strictGateExit"], 1)

    def test_invalid_control_is_not_confirmable(self):
        with self.assertRaisesRegex(ValueError, "invalid self-control input"):
            self.evaluate({"AA-reverse": "missing benchmark results\n"})

    def test_exact_changed_scope_selects_only_the_published_command(self):
        manifest = json.loads(RUNNER.with_name("binding.json").read_bytes())
        scope = manifest["comparisonScopes"]["published-compose"]
        active = {"ACTIVE_CASES": None, "ACTIVE_EQUIVALENT": False, "ACTIVE_CHANGED_KIND": None}
        with patch.dict(os.environ, {"ATOMIC_TIMING_PROFILE": "full"}), patch.dict(self.runner, active):
            self.runner["configure_profile"](manifest, scope, "changed")
            self.assertEqual(self.runner["benchmark_pattern"]("changed"),
                             "^BenchmarkAtomicPublicationChangedOutputs$/^compose$")
            self.assertEqual(list(self.runner["cases"]("changed")),
                             ["BenchmarkAtomicPublicationChangedOutputs/compose/1",
                              "BenchmarkAtomicPublicationChangedOutputs/compose/8"])


if __name__ == "__main__":
    unittest.main()
