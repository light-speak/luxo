from collections import Counter
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import witness as w


def link(mode):
    args = ["/opt/go/pkg/tool/linux_amd64/link", "-o", "$WORK/b001/api.test",
            "-importcfg", "$WORK/b001/importcfg.link", "-buildmode=exe", "-buildid=old-build-id",
            "-X", "testing.testBinary=1", "-extld=gcc", "$WORK/b001/_pkg_.a"]
    if mode == "aligned":
        args.insert(-1, "-funcalign=64")
    return args


def benchmark(iterations=1):
    header = f"goos: linux\ngoarch: amd64\npkg: {w.IMPORT}\ncpu: {w.CPU}    \n"
    results = "".join(f"{name} {iterations} 1 ns/op 0 B/op 0 allocs/op\n" for name in sorted(w.NAMES))
    return (header + results + "PASS\n").encode()


class WitnessTest(unittest.TestCase):
    def test_actual_linker_argument_is_the_only_change(self):
        self.assertEqual(w.normalize_link_args(link("stock"), "stock"),
                         w.normalize_link_args(link("aligned"), "aligned"))
        for bad in ([], ["-funcalign=32"], ["-funcalign=64", "-funcalign=64"]):
            args = link("stock")
            args[-1:-1] = bad
            with self.assertRaisesRegex(RuntimeError, "actual linker alignment"):
                w.normalize_link_args(args, "aligned")
        args = link("aligned")
        args[args.index("-extld=gcc")] = "-extld=clang"
        self.assertNotEqual(w.normalize_link_args(link("stock"), "stock"), w.normalize_link_args(args, "aligned"))
        with self.assertRaisesRegex(RuntimeError, "test archive"):
            w.normalize_link_args([*link("stock")[:-1], "/tmp/foreign.a"], "stock")

    def test_extracts_one_native_linker_invocation(self):
        linker = Path(link("stock")[0])
        args = link("aligned")
        trace = "WORK=/unrelated\nGOROOT='' " + " ".join(args) + "\n"
        self.assertEqual(w.link_args(trace, linker, "aligned"), args)
        with self.assertRaisesRegex(RuntimeError, "one actual"):
            w.link_args(trace + trace, linker, "aligned")

    def test_strict_inventory_and_process_count(self):
        raw = benchmark()
        w.validate_samples(raw, "1x", 1)
        w.validate_samples(benchmark(10) * 10, "200ms", 10)
        for data in (raw + raw, b"", raw.replace(b" 1 ns/op", b" 1 ns/xx", 1)):
            with self.assertRaises(RuntimeError):
                w.validate_samples(data, "1x", 1)
        with self.assertRaisesRegex(RuntimeError, "wrong native sample metadata"):
            w.validate_samples(raw.replace(w.CPU.encode(), b"unexpected CPU"), "1x", 1)
        with self.assertRaisesRegex(RuntimeError, "benchmark inventory differs"):
            names = sorted(w.NAMES)
            w.validate_samples(raw.replace(names[0].encode(), names[1].encode()), "1x", 1)

    def test_schedule_covers_both_blocks_and_modes(self):
        self.assertEqual(len(w.schedule()), 240)
        counts = Counter((group, mode, pair, side) for group, _, mode, pair, side, _ in w.schedule())
        self.assertEqual(len(counts), 24)
        self.assertEqual(set(counts.values()), {10})
        self.assertEqual(len({tuple(entry) for entry in w.schedule()}), 240)

    def test_rejects_tampering_missing_samples_and_wrong_binding(self):
        with TemporaryDirectory(dir=Path(__file__).parent) as directory, patch.dict(
                "os.environ", GITHUB_SHA="current-run-head", GITHUB_RUN_ID="123", GITHUB_RUN_ATTEMPT="1"):
            folder = Path(directory)
            host = {"matched": True, "boot": "test-boot", "model": w.CPU}
            binaries = {mode: {tag: code * 64 for tag in w.ARMS} for mode, code in zip(w.MODES, "ab")}
            profile = b"test stock profile\n"
            (folder / "benchmark-compile-profile.txt").write_bytes(profile)
            w.file_json(folder / "order.json", w.schedule())
            for mode in w.MODES:
                measured = folder / mode
                measured.mkdir()
                for tag in w.ARMS:
                    deps = w.STOCK_MODULES[tag]
                    w.file_json(measured / (tag + ".dependencies.json"), deps)
                    (measured / (tag + ".inventory")).write_bytes(benchmark())
                    (measured / (tag + ".wire")).write_text(
                        "".join(f"--- PASS: {name} (0.00s)\n" for name in sorted(w.TESTS)))
                    w.file_json(measured / (tag + ".link.json"), link(mode))
                    (measured / (tag + ".buildinfo")).write_text("".join(f"\tdep\t{name}\t{version}\n" for name, version in deps.items()))
                    for ext in (".build.log", ".asm"):
                        (measured / (tag + ext)).write_bytes(b"")
                for code in w.PAIR_CODES:
                    for group in (1, 2):
                        for side in ("left", "right"):
                            (measured / f"{code}.{group}.{side}.raw").write_bytes(benchmark(10) * 10)
                statuses = dict.fromkeys(w.CONTROLS, 0)
                statuses["AH"] = int(mode == "stock")
                w.file_json(measured / "status.json", statuses)
                for key, status in statuses.items():
                    (measured / (key + ".gate")).write_text(
                        "unconfirmed performance variation: test\n" +
                        ("performance gate rejected 1 regression(s)\n" if status else "performance gate passed: test\n"))
                for key in w.CONTROLS | {"AH.1", "AH.2"}:
                    (measured / (key + ".csv")).write_text("test comparison\n")
            proof = w.binding(host, binaries)
            proof["files"] = w.hashes(folder)
            w.file_json(folder / "binding.json", proof)
            with patch.object(w, "PROFILE_SHA", sha256(profile).hexdigest()):
                self.assertEqual(w.validate_receipt(folder, host), {"stock": 1, "aligned": 0})
                w.file_json(folder / "aligned/status.json", dict(dict.fromkeys(w.CONTROLS, 0), AH=1))
                (folder / "aligned/AH.gate").write_text("performance gate rejected 1 regression(s)\n")
                proof["files"] = w.hashes(folder)
                w.file_json(folder / "binding.json", proof)
                self.assertEqual(w.validate_receipt(folder, host), {"stock": 1, "aligned": 1})
                raw = folder / "aligned/AA.1.left.raw"
                raw.write_bytes(benchmark(10) * 9)
                with self.assertRaisesRegex(RuntimeError, "file digest differs"):
                    w.validate_receipt(folder, host)
                proof["files"] = w.hashes(folder)
                w.file_json(folder / "binding.json", proof)
                with self.assertRaisesRegex(RuntimeError, "missing or duplicated benchmark process"):
                    w.validate_receipt(folder, host)
                proof["diagnostic"] = "stale-V4"
                w.file_json(folder / "binding.json", proof)
                with self.assertRaisesRegex(RuntimeError, "wrong native witness binding"):
                    w.validate_receipt(folder, host)
