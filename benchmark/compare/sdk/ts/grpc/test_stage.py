import hashlib
import json
from pathlib import Path
import tempfile
import unittest

from stage import stage


class StageTest(unittest.TestCase):
    def test_runtime_only_fixed_context(self):
        root = Path(__file__).resolve().parents[5] / '.tmp'
        with tempfile.TemporaryDirectory(dir=root) as directory:
            base = Path(directory)
            package = base / 'package'
            generated = base / 'generated'
            generated.mkdir()
            for name in ('echo_pb.js', 'echo_grpc_pb.js'):
                (generated / name).write_text('generated')
            for name in ('runtime', 'tool'):
                path = package / 'node_modules' / name
                path.mkdir(parents=True)
                (path / 'index.js').write_text(name)
            (package / 'package-lock.json').write_text(json.dumps({'packages': {
                '': {}, 'node_modules/runtime': {'version': '1'},
                'node_modules/tool': {'version': '1', 'dev': True}}}))
            output = base / 'context'
            hashes = stage(package, generated, output)
            self.assertTrue((output / 'node_modules/runtime/index.js').is_file())
            self.assertFalse((output / 'node_modules/tool').exists())
            self.assertEqual(hashes, json.loads((output / 'manifest.json').read_text()))
            for name, digest in hashes.items():
                self.assertEqual(hashlib.sha256((output / name).read_bytes()).hexdigest(), digest)
            with self.assertRaises(FileExistsError):
                stage(package, generated, output)
            (package / 'node_modules/runtime/index.js').unlink()
            (package / 'node_modules/runtime/index.js').symlink_to(package / 'node_modules/tool/index.js')
            with self.assertRaises(ValueError):
                stage(package, generated, base / 'bad')
            self.assertFalse((base / 'bad').exists())


if __name__ == '__main__':
    unittest.main()
