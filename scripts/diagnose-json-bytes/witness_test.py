from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from witness import IMPORT, NAMES, REJECTED_VARIANT, VARIANT_TREE, file_json, sample, summarize


class NativeBenchmarkHeaderTest(unittest.TestCase):
    def test_padded_cpuid_matches_native_cpu_model(self):
        cpu = "AMD EPYC 7763 64-Core Processor"
        header = f"goos: linux\ngoarch: amd64\npkg: {IMPORT}\ncpu: {cpu}                \n"
        rows = "".join(f"{name} 1 1 ns/op 0 B/op 0 allocs/op\n" for name in sorted(NAMES))
        with patch("witness.command", return_value=(header + rows + "PASS\n").encode()):
            self.assertTrue(sample(Path("benchmark"), None, "1x", cpu))
            with self.assertRaisesRegex(RuntimeError, "wrong native sample"):
                sample(Path("benchmark"), None, "1x", "Intel(R) Xeon(R) 6975P-C")

    def test_missing_or_duplicate_leaves_are_rejected(self):
        names = sorted(NAMES)
        for rows in (names[1:], names + names[:1]):
            text = "".join(f"{name} 1 1 ns/op 0 B/op 0 allocs/op\n" for name in rows) + "PASS\n"
            with patch("witness.command", return_value=text.encode()):
                with self.assertRaisesRegex(RuntimeError, "benchmark inventory differs"):
                    sample(Path("benchmark"), None, "1x")

    def test_summary_requires_a_real_passing_candidate(self):
        with TemporaryDirectory(dir=Path(__file__).parent) as tmp:
            folder = Path(tmp)
            for slot in range(1, 6):
                receipt = folder / str(slot)
                receipt.mkdir()
                file_json(receipt / "host.json", {"matched": False})
            with self.assertRaisesRegex(RuntimeError, "no native EPYC 7763"):
                summarize(folder)

            receipt = folder / "1"
            stock = receipt / "stock"
            stock.mkdir()
            host = {"matched": True}
            file_json(receipt / "host.json", host)
            binding = {"host": host, "native": True, "diagnostic": "pinned-head",
                       "variantTree": REJECTED_VARIANT["variantTree"]}
            statuses = {f"{arm}.{group}{side}": 0 for arm in ("AA", "HH", "CC")
                        for group in (1, 2) for side in ("", ".reverse")}
            statuses.update(AH=1, AC=0, HC=0)
            with patch.dict("os.environ", {"GITHUB_SHA": "pinned-head"}), patch("builtins.print") as output:
                file_json(stock / "status.json", statuses)
                file_json(receipt / "binding.json", binding)
                with self.assertRaisesRegex(RuntimeError, "wrong native witness binding"):
                    summarize(folder)
                binding["variantTree"] = VARIANT_TREE
                file_json(receipt / "binding.json", binding)
                summarize(folder)
                output.assert_called_once()
                statuses["CC.2.reverse"] = 1
                file_json(stock / "status.json", statuses)
                with self.assertRaisesRegex(RuntimeError, "native witness rejected"):
                    summarize(folder)
