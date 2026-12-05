import hashlib
import json
from pathlib import Path
import tempfile
import unittest

from stage import stage


class StageTest(unittest.TestCase):
    def test_context_is_complete_and_does_not_copy_build_sources(self):
        root = Path(__file__).resolve().parents[4] / '.tmp'
        with tempfile.TemporaryDirectory(dir=root) as directory:
            base = Path(directory)
            generated = base / 'generated'
            for mode in ('cjs', 'esm'):
                for name in ('package.json', 'out/client.js', 'node_modules/@luxojs/client/package.json'):
                    file = generated / mode / name
                    file.parent.mkdir(parents=True, exist_ok=True)
                    file.write_text('{}')
                (generated / mode / 'unused.ts').write_text('not in runtime')
            output = base / 'context'
            hashes = stage(generated, output)
            self.assertEqual(hashes, json.loads((output / 'manifest.json').read_text()))
            for name, digest in hashes.items():
                self.assertEqual(hashlib.sha256((output / name).read_bytes()).hexdigest(), digest)
            self.assertFalse((output / 'cjs/unused.ts').exists())
            with self.assertRaises(FileExistsError):
                stage(generated, output)
            (generated / 'cjs/out/client.js').unlink()
            with self.assertRaises(ValueError):
                stage(generated, base / 'incomplete')
            self.assertFalse((base / 'incomplete').exists())


if __name__ == '__main__':
    unittest.main()
