import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('luxo_swift_benchmark_build', Path(__file__).with_name('build.py'))
builder = importlib.util.module_from_spec(spec)
spec.loader.exec_module(builder)


class ReleaseBuildTest(unittest.TestCase):
    def test_runtime_and_fixture_use_release_whole_module_optimization(self):
        root = Path(__file__).resolve().parents[4]
        with tempfile.TemporaryDirectory(dir=root / '.tmp') as directory:
            schema = Path(directory) / 'schema.json'
            schema.write_text('{"apis":{},"models":{}}')
            with patch.object(builder, 'run') as run:
                builder.build(schema, Path(directory) / 'output')
            compiles = [call.args[0] for call in run.call_args_list if call.args[0][0] == 'swiftc']
            self.assertEqual(len(compiles), 3)
            for command in compiles:
                self.assertIn('-O', command)
                self.assertIn('-whole-module-optimization', command)
                self.assertIn('-strict-concurrency=complete', command)
                self.assertIn('-warnings-as-errors', command)


if __name__ == '__main__':
    unittest.main()
