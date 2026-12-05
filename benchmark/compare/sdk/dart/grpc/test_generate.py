import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location('dart_grpc_generate', Path(__file__).with_name('generate.py'))
generate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(generate)
ROOT = Path(__file__).resolve().parents[5]


class GenerationBoundaryTests(unittest.TestCase):
    def test_reject_outside_project_temporary_directory(self):
        for output in (ROOT, ROOT / '.tmp', ROOT / 'benchmark/generated'):
            with self.subTest(output=output), self.assertRaises(ValueError):
                generate.prepare(output, 'missing-dart')

    def test_missing_tool_does_not_create_output(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.tmp') as directory:
            output = Path(directory) / 'new'
            with self.assertRaises(ValueError):
                generate.prepare(output, 'missing-luxo-benchmark-dart')
            self.assertFalse(output.exists())

    def test_symlink_cannot_escape_project_temporary_directory(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.tmp') as directory:
            link = Path(directory) / 'outside'
            link.symlink_to(ROOT / 'benchmark', target_is_directory=True)
            with self.assertRaises(ValueError):
                generate.prepare(link / 'new', 'missing-dart')


if __name__ == '__main__':
    unittest.main()
