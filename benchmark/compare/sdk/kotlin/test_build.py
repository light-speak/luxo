import json
import unittest
import tempfile
from pathlib import Path
from unittest.mock import patch
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from build import build, introspection, bundle_runtime


class SchemaEndpointTest(unittest.TestCase):
    def test_requires_key_and_introspection_query_and_preserves_schema(self):
        raw = b'{"apis":{},"models":{}}'
        with introspection(raw) as endpoint:
            for path, key in [(endpoint, "benchmark"), (endpoint + "?$schema=", "wrong")]:
                with self.assertRaises(HTTPError) as caught:
                    urlopen(Request(path, headers={"X-Introspection-Key": key}), timeout=2)
                self.assertEqual(caught.exception.code, 403)
                caught.exception.close()
            with urlopen(Request(endpoint + "?$schema=", headers={
                    "X-Introspection-Key": "benchmark"}), timeout=2) as response:
                self.assertEqual(response.status, 200)
                self.assertEqual(response.read(), raw)
                self.assertEqual(int(response.headers["Content-Length"]), len(raw))


class RuntimeClasspathTest(unittest.TestCase):
    def test_bundle_preserves_classpath_order_without_compiler_dependencies(self):
        root = Path(__file__).resolve().parents[4]
        with tempfile.TemporaryDirectory(dir=root / '.tmp') as directory:
            base = Path(directory)
            classes = base / 'classes'
            classes.mkdir()
            (classes / 'Echo.class').write_bytes(b'compiled')
            runtime = base / 'runtime.jar'
            runtime.write_bytes(b'runtime')
            output = base / 'bundle'
            bundle_runtime([classes, runtime], output)
            self.assertEqual((output / 'classpath.txt').read_text(),
                             'runtime/0000:runtime/0001.jar\n')
            self.assertEqual((output / 'runtime/0000/Echo.class').read_bytes(), b'compiled')
            self.assertEqual((output / 'runtime/0001.jar').read_bytes(), b'runtime')
            manifest = json.loads((output / 'manifest.json').read_text())
            self.assertEqual(set(manifest), {'classpath.txt', 'runtime/0000/Echo.class',
                                             'runtime/0001.jar'})
            with self.assertRaises(FileExistsError):
                bundle_runtime([classes], output)

    def test_bundle_rejects_empty_missing_and_recursive_inputs(self):
        root = Path(__file__).resolve().parents[4]
        with tempfile.TemporaryDirectory(dir=root / '.tmp') as directory:
            base = Path(directory)
            output = base / 'bundle'
            for entries in ([], [base]):
                with self.assertRaises(ValueError):
                    bundle_runtime(entries, output)
            with self.assertRaises(FileNotFoundError):
                bundle_runtime([base / 'missing.jar'], output)
            self.assertFalse(output.exists())

    def test_generator_and_measurement_do_not_use_compiler_classpath(self):
        root = Path(__file__).resolve().parents[4]
        commands = []
        with tempfile.TemporaryDirectory(dir=root / ".tmp") as directory:
            output = Path(directory) / "consumer"
            schema = Path(directory) / "schema.json"
            schema.write_text('{"apis":{},"models":{}}')

            def capture(command, **kwargs):
                commands.append(command)
                if "benchmarkClasspaths" in command:
                    (output / "classpath.txt").write_text("runtime.jar")
                    (output / "compiler-classpath.txt").write_text("runtime.jar:compiler.jar")

            with patch("build.run", side_effect=capture):
                build(schema, output)
            generator = next(c for c in commands if "com.luxo.client.LuxoCodegenCli" in c)
            compiler = next(c for c in commands if "org.jetbrains.kotlin.cli.jvm.K2JVMCompiler" in c)
            self.assertEqual(generator[generator.index("-cp") + 1], "runtime.jar")
            self.assertEqual(compiler[compiler.index("-cp") + 1], "runtime.jar:compiler.jar")
            self.assertEqual(compiler[compiler.index("-classpath") + 1], "runtime.jar")
            self.assertEqual(compiler[compiler.index("-jvm-target") + 1], "26")
            self.assertEqual((output / "classpath.txt").read_text(), "runtime.jar")


if __name__ == '__main__':
    unittest.main()
