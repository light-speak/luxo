from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from prepare import node


class PrepareSDKTest(unittest.TestCase):
    def test_node_reuses_generated_stubs_with_runtime_dependencies_only(self):
        scratch = Path(__file__).resolve().parents[3] / ".tmp"
        scratch.mkdir(exist_ok=True)
        with TemporaryDirectory(dir=scratch) as directory:
            root = Path(directory)
            source = root / "sdk"
            grpc = source / "ts/grpc"
            stubs = grpc / "generated"
            stubs.mkdir(parents=True)
            (stubs / "echo_grpc_pb.js").write_text("generated stub")
            output = root / "out"
            output.mkdir()
            with patch("prepare.shutil.which", return_value="/node"), patch(
                "prepare.tool_version", return_value="v26.9.0"
            ), patch("prepare.stage_core_node"), patch("prepare.run") as command:
                node(root, source, output, root / "schema", SimpleNamespace(offline=True), {})
            command.assert_any_call(
                ["npm", "ci", "--ignore-scripts", "--omit=dev", "--offline"], grpc, {}
            )
            self.assertEqual((output / "grpc/echo_grpc_pb.js").read_text(), "generated stub")


if __name__ == "__main__":
    unittest.main()
