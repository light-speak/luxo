from pathlib import Path
from runpy import run_path
import sys
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import run
import stage_release
import transport_report


class SourceRevisionTest(unittest.TestCase):
    def test_recorded_workloads_use_their_pinned_runner(self):
        owner = Path(__file__).resolve().parents[2]
        compare = owner / "benchmark/compare"
        work = owner / ".tmp"
        with patch.object(stage_release, "checkout_source") as checkout:
            for revision in (run.PROFILE["core"], "4891d1395440098367a31d9ac6ad9584b1dc0b27"):
                archived = stage_release.harness_source(compare, work, revision)
                self.assertEqual(archived, work / "runner/benchmark/compare")
                checkout.assert_called_once_with(owner, work / "runner", "25381193bb8247cf6686c65f60d26a7644efca37")
                checkout.reset_mock()
            self.assertEqual(stage_release.harness_source(compare, work, "a"*40), compare)
            checkout.assert_not_called()

    def test_worktree_staging_uses_live_source_and_the_release_layout(self):
        source = Path(__file__).resolve().parents[2]
        with TemporaryDirectory() as tmp:
            destination = Path(tmp) / "checks"
            compare = stage_release.stage_worktree(source / "benchmark/compare", destination)
            self.assertTrue((destination / ".tmp").is_dir())
            self.assertEqual((destination / "luxo").resolve(), source)
            self.assertTrue((compare / "cmd/generate/main.go").is_file())
            self.assertTrue((compare.parent / "contract/go.mod").is_file())
            self.assertTrue((compare / "microservices/kitex/go.mod").is_file())
            with self.assertRaises(FileExistsError):
                stage_release.stage_worktree(source / "benchmark/compare", destination)

    def test_worktree_copies_new_packages_and_assets_but_regenerates_fixtures(self):
        with TemporaryDirectory() as tmp:
            source = Path(tmp) / "source/benchmark/compare"
            live = ("regression_test.go", "tool/tool.go", "tool/testdata/dist/input.txt",
                    "postgres/notes.txt", "microservices/kitex/example.go")
            omitted = ("internal/generated/old.go", "browser/node_modules/cache",
                       "sdk/ts/dist/out.js", ".tmp/old", "sdk/swift/.build/cache")
            for name in (*live, *omitted, "postgres/contract/api.go"):
                path = source / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(name)
            compare = stage_release.stage_worktree(source, Path(tmp) / "stage")
            for name in live:
                self.assertEqual((compare / name).read_text(), name)
            for name in (*omitted, "postgres/contract"):
                self.assertFalse((compare / name).exists(), name)
            self.assertEqual((compare.parent / "contract/api.go").read_text(), "postgres/contract/api.go")

    def test_worktree_rejects_recursive_copy_before_creating_destination(self):
        with TemporaryDirectory() as tmp:
            source = Path(tmp) / "source/benchmark/compare"
            source.mkdir(parents=True)
            destination = source / "checks"
            with patch.object(stage_release.shutil, "copytree") as copy:
                with self.assertRaisesRegex(ValueError, "outside"):
                    stage_release.stage_worktree(source, destination)
                copy.assert_not_called()
            self.assertFalse(destination.exists())


class NativeRPCWorkloadTest(unittest.TestCase):
    def test_native_pairs_use_stock_clients_and_no_tls(self):
        cases = {
            "lrpc-grpc-cleartext": "grpc",
            "lrpc-http2-cleartext": "luxo-h2-prototype",
        }
        for workload, baseline in cases.items():
            with self.subTest(workload=workload):
                self.assertEqual(run.TRANSPORT[workload], (4, False, "stock"))
                self.assertEqual(run.paired_transport_args(workload, "sha256:stock"), [
                    "-baseline-image", "sha256:stock", "-baseline-framework", baseline,
                    "-candidate-framework", "luxo-rpc", "-observe-host-cpu", "-min-host-idle", "85",
                ])

    def test_native_rpc_results_bind_payload_and_concurrency(self):
        self.assertEqual(
            run.measurement_shape("lrpc-grpc-cleartext"),
            (4096, 8, "lrpc-grpc-cleartext-4096b-c8"),
        )
        self.assertEqual(
            run.measurement_shape("lrpc-http2-cleartext", 65536, 32),
            (65536, 32, "lrpc-http2-cleartext-65536b-c32"),
        )

    def test_published_profiles_keep_their_original_arguments(self):
        self.assertEqual(run.measurement_shape("grpc-tls-stock"), (4096, 8, "grpc-tls-stock"))
        self.assertEqual(run.paired_transport_args("grpc-tls-stock", "sha256:stock"), [
            "-baseline-image", "sha256:stock", "-baseline-framework", "grpc",
            "-candidate-framework", "luxo-h2-prototype", "-observe-host-cpu", "-min-host-idle", "85",
        ])
        with self.assertRaisesRegex(ValueError, "native RPC"):
            run.measurement_shape("pg-wide", 128, 1)

    def test_stock_echo_build_skips_tuned_overlay(self):
        workspace = Path("workspace")
        artifact = workspace / ".tmp/compare-build.test"
        image = {"tag": "luxo-benchmark:release-test-stock", "id": "sha256:stock"}
        args = SimpleNamespace(workspace=workspace, group="echo", stock_only=True,
                               connect=False, connect_codecs=False, dataset="large")
        with (patch.object(run, "workspace_path", return_value=workspace),
              patch.object(run, "verify_release"),
              patch.object(run, "read_builds", return_value={}),
              patch.object(run, "build_command", return_value=artifact) as build,
              patch.object(run, "image_ref", return_value=image) as inspect,
              patch.object(run, "save") as save,
              patch("builtins.print")):
            run.build(args)
        self.assertEqual(build.call_args.args[0], ["bash", "build.sh"])
        inspect.assert_called_once_with(artifact / "image.json")
        save.assert_called_once_with(workspace / ".tmp/builds.json", {
            "echo": {"path": str(artifact), "stock": image},
        })

    def test_stock_echo_cleanup_removes_only_the_verified_image(self):
        workspace = Path("workspace")
        tag = "luxo-benchmark:release-test-stock"
        image = {"tag": tag, "id": "sha256:stock"}
        with (patch.object(run, "workspace_path", return_value=workspace),
              patch.object(run, "read_builds", return_value={"echo": {"stock": image}}),
              patch.object(run, "docker", side_effect=["sha256:stock\n", ""]) as docker,
              patch.object(Path, "unlink") as unlink):
            run.cleanup(SimpleNamespace(workspace=workspace))
        self.assertEqual(docker.call_args_list[-1].args, ("image", "rm", tag))
        unlink.assert_called_once_with(missing_ok=True)

    def test_stock_transport_export_requires_recorded_command_and_pair_order(self):
        config = {"Size": 4096, "Concurrency": 8, "Rounds": 4, "Image": "sha256:test",
                  "BaselineFramework": "grpc", "CandidateFramework": "luxo-rpc",
                  "TLS": False, "ObserveHostCPU": True}
        args = ["/work/build/runner", "-size", "4096", "-concurrency", "8", "-rounds", "4",
                "-image", "sha256:test", "-baseline-image", "sha256:test",
                "-baseline-framework", "grpc", "-candidate-framework", "luxo-rpc",
                "-observe-host-cpu", "-resource-observer", "/work/probe", "-output", "/work/out"]
        command = transport_report.portable_command(args)
        self.assertEqual(command[0], "<runner>")
        self.assertEqual(command[-4:], ["-resource-observer", "<resource-observer>", "-output", "<output>"])
        transport_report.verify_command(command, config)
        with self.assertRaisesRegex(ValueError, "differs"):
            transport_report.verify_command([*command, "-tls"], config)

        first = {"started": "2026-12-06T10:01:01.003000047Z", "finished": "2026-12-06T10:01:02Z"}
        second = {"started": "2026-12-06T19:01:02.00301+09:00",
                  "finished": "2026-12-06T19:01:03.000000122+09:00"}
        self.assertEqual(transport_report.verify_pair_order([first, second], [second, first]),
                         [["baseline", "candidate"], ["candidate", "baseline"]])
        with self.assertRaisesRegex(ValueError, "pair order"):
            transport_report.verify_pair_order([second], [first])
        with self.assertRaisesRegex(ValueError, "pair order"):
            transport_report.verify_pair_order([{**first, "finished": second["finished"]}], [second])

    def test_native_matrix_exports_same_stock_build_and_exact_arms(self):
        workspace = Path("workspace")
        build = {"core": "candidate", "image": {"id": "stock"}}

        def sample(cohort):
            tls = cohort == "grpc-tls-stock"
            workload = "grpc-tls-stock" if tls else cohort.rsplit("-", 2)[0]
            payload = 4096 if tls else int(cohort.rsplit("-", 2)[1][:-1])
            workers = 8 if tls else int(cohort.rsplit("-", 1)[1][1:])
            return {
                "cohort": cohort, "build": build, "payloadBytes": payload, "concurrency": workers,
                "tls": tls, "rounds": 4,
                "summary": {
                    "baseline": {"framework": run.NATIVE_RPC_BASELINES.get(workload, "grpc")},
                    "candidate": {"framework": "luxo-h2-prototype" if tls else "luxo-rpc"},
                },
                "samples": {role: [{"measurement": {"Success": 10, "Failures": 0}}] * 4
                            for role in ("baseline", "candidate")},
            }

        with patch.object(transport_report, "export", side_effect=lambda _, key: sample(key)):
            matrix = transport_report.export_native_matrix(workspace)
        self.assertEqual(matrix["build"], build)
        self.assertEqual(len(matrix["cohorts"]), 9)
        self.assertEqual(matrix["verifiedRequests"], 720)
        self.assertTrue(all("build" not in row for row in matrix["cohorts"].values()))

        def other_build(_, key):
            row = sample(key)
            if key == "grpc-tls-stock":
                row["build"] = {"core": "candidate", "image": {"id": "other"}}
            return row

        with patch.object(transport_report, "export", side_effect=other_build):
            with self.assertRaisesRegex(ValueError, "different stock"):
                transport_report.export_native_matrix(workspace)

    def test_native_markdown_uses_absolute_rates_and_resource_units(self):
        rate = {"min": 1010.0, "median": 1020.0, "max": 1030.0}
        latency = {"P50Ns": 125000.0, "P95Ns": 200000.0, "P99Ns": 310000.0}
        result = {
            "cohort": "grpc-tls-stock",
            "payloadBytes": 4096,
            "concurrency": 8,
            "tls": True,
            "summary": {
                role: {"framework": name, "requestsPerSecond": rate, "medianLatencyNs": latency}
                for role, name in (("baseline", "grpc"), ("candidate", "luxo-h2-prototype"))
            },
            "samples": {
                role: [{"resources": {
                    "client": {"Cores": 1.25, "SampledPeakWorkingSet": 2097152},
                    "server": {"Cores": 0.75, "SampledPeakWorkingSet": 4194304},
                }}]
                for role in ("baseline", "candidate")
            },
        }
        matrix = {"verifiedRequests": 200, "cohorts": {"grpc-tls-stock": result}}

        markdown = transport_report.render_native_matrix(matrix)

        self.assertIn("TLS 1.3 | 4 KiB | 8 | grpc-go | 1,020 [1,010–1,030] | 125.0 | 200.0 | 310.0", markdown)
        self.assertIn("grpc-go | 1.25 | 0.75 | 2.0 | 4.0", markdown)
        self.assertIn("Sampled working set", markdown)


class BrowserWorkloadTest(unittest.TestCase):
    def test_cli_passes_resolved_store_to_all_pnpm_installs(self):
        script = Path(__file__).resolve().with_name("browser") / "run.py"
        scratch = script.parents[3] / ".tmp"
        scratch.mkdir(exist_ok=True)
        relative_store = Path("test-pnpm-store")

        for use_store in (False, True):
            with self.subTest(use_store=use_store), TemporaryDirectory(dir=scratch) as name:
                workspace = Path(name).resolve()
                (workspace / "release-source.json").write_text("{}")
                source = workspace / "benchmark/compare/browser"
                source.mkdir(parents=True)
                client = workspace / "luxo/packages/client"
                client.mkdir(parents=True)
                plugin = client.with_name("vite-plugin")
                plugin.mkdir()
                browser = workspace / ".tmp/browser-1"
                tool = workspace / "unused-tool"
                tool.touch()
                argv = [str(script), str(workspace), "--edge", str(tool), "--protoc", str(tool),
                        "--rounds", "1", "--offline"]
                expected_flags = ["--offline"]
                if use_store:
                    argv += ["--pnpm-store", str(relative_store)]
                    expected_flags += ["--store-dir", str(relative_store.resolve())]
                installs = []

                def record_command(arguments, *, cwd, **kwargs):
                    if arguments[:2] == ["pnpm", "install"]:
                        installs.append((cwd, arguments[2:]))
                        if cwd == browser:
                            raise RuntimeError("browser install captured")

                with (patch.object(sys, "argv", argv), patch.object(sys, "path", sys.path.copy()),
                      patch("subprocess.check_output", return_value=run.PROFILE["node"]),
                      patch("subprocess.run", side_effect=record_command),
                      self.assertRaisesRegex(RuntimeError, "browser install captured")):
                    run_path(str(script), run_name="__main__")

                self.assertEqual(installs, [
                    (client, ["--frozen-lockfile", *expected_flags]),
                    (plugin, ["--frozen-lockfile", *expected_flags]),
                    (browser, ["--frozen-lockfile", "--ignore-scripts", *expected_flags]),
                ])


if __name__ == "__main__":
    unittest.main()
