import copy
import unittest

from results import compare


def run(implementation, round_number, position):
    return {
        "implementation": implementation,
        "round": round_number,
        "position": position,
        "platform": "node",
        "runtime": "26.9.0",
        "workload": "echo-bytes",
        "payload_bytes": 4,
        "payload_sha256": "a" * 64,
        "artifact_sha256": ("b" if implementation == "luxo" else "c") * 64,
        "transport": "h2-tls",
        "concurrency": 2,
        "warmup_calls": 100,
        "connection_mode": "warm",
        "elapsed_ns": 1000,
        "measurement_started_unix_ms": 1792900000000,
        "measurement_finished_unix_ms": 1792900000001,
        "latencies_ns": [100, 200, 300, 400],
        "verified_calls": 4,
        "failed_calls": 0,
    }


def batch():
    return [run(name, number, position) for number in range(1, 4)
            for position, name in enumerate(
                ("luxo", "grpc") if number % 2 else ("grpc", "luxo"))]


class ResultsTest(unittest.TestCase):
    def test_pairing_uses_wall_duration_not_sum_of_concurrent_latencies(self):
        rows = batch()
        rows[0]["elapsed_ns"] = 2000
        result = compare(rows)
        self.assertEqual(result["pairs"][0]["luxo"]["qps"], 2_000_000)
        self.assertEqual(result["pairs"][0]["luxo"]["p99_ns"], 400)
        self.assertEqual(result["pairs"][0]["qps_ratio"], 0.5)

    def test_rejects_mismatches_and_unverified_calls(self):
        for field, value in {
            "payload_sha256": "d" * 64, "transport": "h1-tls",
            "concurrency": 8, "runtime": "other", "platform": "other",
            "verified_calls": 3, "failed_calls": 1,
            "latencies_ns": [1, -1, 3, 4], "elapsed_ns": float("nan"),
            "artifact_sha256": "not-a-hash", "warmup_calls": 0,
            "connection_mode": "cold", "round": True,
            "payload_bytes": 1 << 1000,
            "measurement_started_unix_ms": 0,
            "measurement_finished_unix_ms": 1792900001000,
        }.items():
            with self.subTest(field=field):
                rows = batch()
                rows[0][field] = value
                with self.assertRaises(ValueError):
                    compare(rows)

    def test_rejects_partial_duplicate_changed_artifact_and_fixed_order(self):
        for mutate in (
            lambda rows: rows.pop(),
            lambda rows: rows.append(copy.deepcopy(rows[0])),
            lambda rows: rows[2].update(artifact_sha256="d" * 64),
            lambda rows: [r.update(position=0 if r["implementation"] == "luxo" else 1) for r in rows],
        ):
            rows = batch()
            mutate(rows)
            with self.assertRaises(ValueError):
                compare(rows)

    def test_rejects_out_of_range_values_even_when_both_sides_match(self):
        rows = batch()
        for row in rows:
            row["elapsed_ns"] = 1 << 10000
        with self.assertRaises(ValueError):
            compare(rows)

    def test_rejects_different_measured_work_even_with_valid_samples(self):
        rows = batch()
        rows[0]['verified_calls'] = 2
        rows[0]['latencies_ns'] = [100, 200]
        with self.assertRaises(ValueError):
            compare(rows)

    def test_rejects_subsecond_clock_steps(self):
        for drift in (-200, 200):
            rows = batch()
            rows[0]["elapsed_ns"] = 10_000_000_000
            rows[0]["measurement_finished_unix_ms"] = rows[0]["measurement_started_unix_ms"] + 10000 + drift
            with self.subTest(drift=drift), self.assertRaisesRegex(ValueError, "clocks diverged"):
                compare(rows)

    def test_rejects_empty_and_too_few_rounds(self):
        for rows in ([], batch()[:2]):
            with self.assertRaises(ValueError):
                compare(rows)


if __name__ == "__main__":
    unittest.main()
