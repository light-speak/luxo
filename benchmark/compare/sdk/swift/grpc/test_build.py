import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('swift_grpc_build', Path(__file__).with_name('build.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
ROOT = Path(__file__).resolve().parents[5]


class BuildBoundaryTest(unittest.TestCase):
    def test_stages_shared_proto_and_runs_locked_tests(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.tmp') as directory:
            output = Path(directory) / 'build'
            with patch.object(module.subprocess, 'run') as execute, \
                    patch.object(module.subprocess, 'check_output', return_value=str(output / 'bin') + '\n'):
                module.build(output)
            self.assertEqual(
                (output / 'Sources/BenchmarkCore/Protos/echo.proto').read_bytes(),
                (ROOT / 'benchmark/compare/fixture/echo.proto').read_bytes())
            self.assertEqual(
                (output / 'Sources/BenchmarkCore/MeasurementPhase.swift').read_bytes(),
                (ROOT / 'benchmark/compare/sdk/swift/MeasurementPhase.swift').read_bytes())
            self.assertEqual([call.args[0][:2] for call in execute.call_args_list],
                             [['swift', 'test'], ['swift', 'build']])
            for call in execute.call_args_list:
                self.assertIn('--force-resolved-versions', call.args[0])
                self.assertTrue(call.kwargs['check'])
            self.assertEqual((output / 'executable.txt').read_text(), str(output / 'bin/GrpcEcho') + '\n')

    def test_reject_outside_and_temporary_root(self):
        for path in (ROOT, ROOT / '.tmp', ROOT / 'benchmark/generated'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                module.build(path)

    def test_existing_directory_is_not_overwritten(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.tmp') as directory:
            marker = Path(directory) / 'keep'
            marker.write_text('unchanged')
            with self.assertRaises(FileExistsError):
                module.build(Path(directory))
            self.assertEqual(marker.read_text(), 'unchanged')

    def test_symlink_cannot_escape_temporary_directory(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.tmp') as directory:
            link = Path(directory) / 'outside'
            link.symlink_to(ROOT / 'benchmark', target_is_directory=True)
            with self.assertRaises(ValueError):
                module.build(link / 'generated')


if __name__ == '__main__':
    unittest.main()
