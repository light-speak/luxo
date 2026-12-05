from contextlib import redirect_stderr
import hashlib
from io import StringIO
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from prepare import PROFILES, main, prepare

ROOT = Path(__file__).resolve().parents[3]


class TestGoHTTP2Overlay(unittest.TestCase):
    def test_exact_toolchain_and_independent_profiles(self):
        goroot, version = subprocess.check_output(['go', 'env', 'GOROOT', 'GOVERSION'], text=True).splitlines()
        self.assertIn(version, ('go1.27.1', 'go1.27.4'))
        tmp = ROOT / '.tmp'
        tmp.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=tmp) as folder:
            output = Path(folder)
            with self.assertRaisesRegex(ValueError, 'requires'):
                prepare(Path(goroot), version + 'rc1', 'optimized', output / 'wrong-version')
            with self.assertRaisesRegex(ValueError, 'Go source differs'):
                fake = output / 'goroot'
                original = fake / 'src/net/http/internal/http2/flow.go'
                original.parent.mkdir(parents=True)
                original.write_text('unrecognized source')
                prepare(fake, version, 'credit', output / 'wrong-source')
            for name, features in PROFILES.items():
                with self.subTest(name=name):
                    path = output / name
                    prepare(Path(goroot), version, name, path)
                    profile = json.loads((path / 'profile.json').read_bytes())
                    self.assertEqual(profile['go'], version)
                    self.assertEqual(profile['features'], list(features))
                    overlay = json.loads((path / 'overlay.json').read_bytes())['Replace']
                    self.assertEqual(len(profile['overlaySHA256']), len(overlay))
                    for source, target in overlay.items():
                        self.assertTrue(Path(target).is_relative_to(path))
                        if str(Path(source).relative_to(goroot)) in profile['originalSHA256']:
                            self.assertNotEqual(Path(source).read_bytes(), Path(target).read_bytes())
                    for rel, sha in profile['originalSHA256'].items():
                        self.assertEqual(hashlib.sha256((Path(goroot) / rel).read_bytes()).hexdigest(), sha)
                    with self.assertRaises(FileExistsError):
                        prepare(Path(goroot), version, name, path)

    def test_cli_keeps_toolchain_alias_and_rejects_a_cached_target(self):
        goroot, version = subprocess.check_output(['go', 'env', 'GOROOT', 'GOVERSION'], text=True).splitlines()
        tmp = ROOT / '.tmp'
        tmp.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=tmp) as folder:
            root = Path(folder)
            alias = root / 'go'
            alias.symlink_to(goroot, target_is_directory=True)
            output = root / 'profile'
            env = {'GOROOT': str(alias), 'GOVERSION': version, 'GOMODCACHE': str(root / 'cache')}
            with patch('sys.argv', ['prepare.py', 'optimized', str(output)]):
                with patch('prepare.subprocess.check_output', return_value=json.dumps(env)):
                    main()
                overlay = json.loads((output / 'overlay.json').read_bytes())['Replace']
                self.assertTrue(all(Path(source).is_relative_to(alias) for source in overlay))
                env['GOMODCACHE'] = str(Path(goroot).resolve().parent)
                with patch('prepare.subprocess.check_output', return_value=json.dumps(env)):
                    with self.assertRaises(SystemExit), redirect_stderr(StringIO()) as error:
                        main()
                self.assertIn('outside GOMODCACHE', error.getvalue())
