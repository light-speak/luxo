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
            workspace = Path(directory)
            source = workspace / 'benchmark/compare/sdk/swift'
            source.mkdir(parents=True)
            sdk = workspace / 'luxo-swift/Sources/LuxoClient'
            sdk.mkdir(parents=True)
            (sdk / 'Fixture.swift').write_text('public struct Fixture {}')
            schema = workspace / 'schema.json'
            schema.write_text('{"apis":{},"models":{}}')
            with patch.object(builder, '__file__', str(source / 'build.py')), patch.object(builder, 'run') as run:
                builder.build(schema, workspace / '.tmp/output')
            compiles = [call.args[0] for call in run.call_args_list if call.args[0][0] == 'swiftc']
            self.assertEqual(len(compiles), 3)
            for command in compiles:
                self.assertIn('-O', command)
                self.assertIn('-whole-module-optimization', command)
                self.assertIn('-strict-concurrency=complete', command)
                self.assertIn('-warnings-as-errors', command)

    def test_nio_build_links_the_pinned_sdk_product(self):
        source = Path(__file__).resolve().parent
        with tempfile.TemporaryDirectory(dir=source.parents[3] / '.tmp') as directory:
            scratch = Path(directory)
            generated, binaries, output = (scratch / name for name in ('generated', 'binaries', 'output'))
            generated.mkdir()
            (generated / 'Client.swift').write_text('import LuxoClient')
            (generated / 'LuxoSelection.json').write_text('{}')
            binaries.mkdir()
            (binaries / 'NIOEcho').write_bytes(b'compiled fixture')
            with patch.object(builder.subprocess, 'run') as run, \
                    patch.object(builder.subprocess, 'check_output', return_value=str(binaries)):
                builder.build_nio(generated, output)
            command = run.call_args.args[0]
            self.assertIn('--force-resolved-versions', command)
            self.assertEqual(command[-2:], ['--product', 'NIOEcho'])
            self.assertEqual((output / 'Package.resolved').read_bytes(),
                             (source / 'nio/Package.resolved').read_bytes())
            self.assertIn('.product(name: "LuxoNIO", package: "luxo-swift")',
                          (output / 'Package.swift').read_text())
            self.assertFalse((output / 'Sources/NIOEcho/LuxoSelection.json').exists())
            self.assertEqual((output / 'echo').read_bytes(), b'compiled fixture')


if __name__ == '__main__':
    unittest.main()
