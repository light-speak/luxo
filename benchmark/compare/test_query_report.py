import unittest
from base64 import b64encode
from pathlib import Path
from unittest.mock import patch

from query_report import CODECS, measured_exchange, report, run_order, verify_summary


class QueryReportTest(unittest.TestCase):
    def test_codec_control_uses_the_original_seed(self):
        source = {"core": "pin", "coreTree": "tree", "go": "go1.27.4"}
        original = {"seedSHA256": "original-seed"}
        codec = Path("codec")
        with patch("query_report.pack_dataset", side_effect=[(source, original),
                                                             (source, {"seedSHA256": "other-seed"})]):
            with self.assertRaisesRegex(ValueError, "original fixture seed"):
                report(Path("original"), codec_workspace=codec)
        with patch("query_report.pack_dataset", side_effect=[(source, original), (source, original)]):
            self.assertEqual(report(Path("original"), codec_workspace=codec)["codecControl"]["seedSHA256"],
                             original["seedSHA256"])

    def test_codec_rounds_balance_each_position_across_four_runs(self):
        order = [["connect-pg", "connect-json-pg"], ["connect-json-pg", "connect-pg"]] * 2
        cases = [{"Round": number, "Framework": name}
                 for number, names in enumerate(order, 1) for name in names]

        def read(path):
            number, name = path.parent.name.split("-", 1)
            position = order[int(number) - 1].index(name)
            return {"Round": int(number), "Framework": name, "Valid": True, "Error": "",
                    "Started": f"2026-12-06T11:{int(number):02}:{position:02}Z"}

        with patch("query_report.read", side_effect=read):
            self.assertEqual(run_order(Path("probe"), cases, 4, CODECS), order)
            order[3] = order[0]
            with self.assertRaisesRegex(ValueError, "not balanced"):
                run_order(Path("probe"), cases, 4, CODECS)

    def test_json_control_records_the_actual_bound_body_length(self):
        contract = {"requestBodyBytes": 7, "responseBodyBytes": 7}
        raw = b'{"a": 1}'
        timing = {"RequestBytes": 7, "ResponseBytes": len(raw), "PreflightResponse": b64encode(raw).decode()}
        report = measured_exchange(timing, contract, bound_json=True)
        self.assertEqual(report["responseBodyBytes"], len(raw))
        self.assertEqual(len(report["preflightResponseSHA256"]), 64)
        timing["ResponseBytes"] = contract["responseBodyBytes"]
        with self.assertRaisesRegex(ValueError, "body lengths"):
            measured_exchange(timing, contract, bound_json=True)

    def test_quantiles_and_requests_recompute_from_the_same_samples(self):
        phase = {"Success": 20, "Failures": 0, "ElapsedSeconds": 2, "Throughput": 10,
                 "P50Ns": 100, "P95Ns": 200, "P99Ns": 300, "FirstError": ""}
        samples = [{"warmup": dict(phase), "measurement": dict(phase)} for _ in range(5)]
        summaries = {"Framework": "connect-pg", **{key: {"Min": value, "Median": value, "Max": value}
                     for key, value in (("RPS", 10), ("P50Ns", 100), ("P95Ns", 200), ("P99Ns", 300))}}
        verify_summary(summaries, samples)
        samples[0]["measurement"]["P95Ns"] = 201
        with self.assertRaisesRegex(ValueError, "summary differs"):
            verify_summary(summaries, samples)
        samples[0]["warmup"]["Failures"] = 1
        with self.assertRaisesRegex(ValueError, "invalid counted"):
            verify_summary(summaries, samples)
