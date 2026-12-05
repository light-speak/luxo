import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch
import signal
import os
import subprocess
import time
import sys

from run_pairs import collect, execute, fingerprint
from results import MATCH_FIELDS
from test_results import run


class RunnerTest(unittest.TestCase):
    def setUp(self):
        root = Path(__file__).resolve().parents[3] / '.tmp'
        root.mkdir(exist_ok=True)
        self.directory = tempfile.TemporaryDirectory(dir=root)
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)

    def command(self, source):
        return [sys.executable, '-c', source]

    def configuration(self):
        clients = {}
        for name in ('luxo', 'grpc'):
            artifact = self.root / (name + '.bin')
            artifact.write_text(name)
            raw = run(name, 1, 0)
            for key in ('round', 'position', 'artifact_sha256'):
                raw.pop(key)
            clients[name] = {'command': self.command('print(' + repr(json.dumps(raw)) + ')'),
                             'artifacts': [str(artifact)]}
        expected = {key: run('luxo', 1, 0)[key] for key in MATCH_FIELDS}
        return {'rounds': 3, 'timeout_seconds': 5, 'measured_calls': 4,
                'clients': clients, 'expected': expected}

    def test_collect_alternates_and_retains_all_raw_runs(self):
        output = self.root / 'runs'
        result = collect(self.configuration(), output)
        self.assertEqual([pair['first'] for pair in result['pairs']], ['luxo', 'grpc', 'luxo'])
        self.assertEqual(len(list(output.glob('*.stdout'))), 6)
        self.assertEqual(len(json.loads((output / 'runs.json').read_text())), 6)

    def test_collect_rejects_mutation_metadata_and_incomplete_calls(self):
        for index, mode in enumerate(('mutation', 'metadata', 'count')):
            with self.subTest(mode=mode):
                config = self.configuration()
                if mode == 'mutation':
                    client = config['clients']['luxo']
                    prefix = 'from pathlib import Path; Path(' + repr(client['artifacts'][0]) + ').write_text("changed"); '
                    client['command'][-1] = prefix + client['command'][-1]
                elif mode == 'metadata':
                    config['expected']['platform'] = 'different'
                else:
                    config['measured_calls'] = 5
                output = self.root / str(index)
                with self.assertRaises(ValueError):
                    collect(config, output)
                self.assertTrue((output / 'failure.json').exists())
                self.assertFalse((output / 'comparison.json').exists())

    def test_interrupt_kills_only_owned_process_group_and_reaps(self):
        process = Mock(pid=123456)
        process.wait.side_effect = [KeyboardInterrupt(), 0]
        with patch('run_pairs.subprocess.Popen', return_value=process), patch('run_pairs.os.killpg') as kill:
            with self.assertRaises(KeyboardInterrupt):
                execute(['unused'], self.root, 'interrupted', 5)
        kill.assert_called_once_with(process.pid, signal.SIGKILL)
        self.assertEqual(process.wait.call_count, 2)

    def test_real_interrupt_reaps_benchmark_child(self):
        marker = self.root / 'child.pid'
        child = 'import os,time; from pathlib import Path; Path(' + repr(str(marker)) + ').write_text(str(os.getpid())); time.sleep(30)'
        wrapper = (
            'from pathlib import Path; from run_pairs import execute; execute('
            + repr(self.command(child)) + ', Path(' + repr(str(self.root)) + '), "owned", 40)'
        )
        process = subprocess.Popen(self.command(wrapper), cwd=Path(__file__).parent,
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            deadline = time.monotonic() + 5
            while not marker.exists() and time.monotonic() < deadline:
                time.sleep(0.01)
            self.assertTrue(marker.exists(), 'child did not start')
            child_pid = int(marker.read_text())
            process.send_signal(signal.SIGINT)
            self.assertNotEqual(process.wait(timeout=5), 0)
            with self.assertRaises(ProcessLookupError):
                os.kill(child_pid, 0)
        finally:
            if process.poll() is None:
                process.send_signal(signal.SIGINT)
                process.wait(timeout=5)

    def test_final_run_cannot_modify_other_client_artifact(self):
        config = self.configuration()
        victim = config['clients']['luxo']['artifacts'][0]
        marker = str(self.root / 'count')
        command = config['clients']['grpc']['command']
        command[-1] = (
            'from pathlib import Path; p=Path(' + repr(marker) + '); '
            'n=int(p.read_text())+1 if p.exists() else 1; p.write_text(str(n)); '
            'Path(' + repr(victim) + ').write_text("changed") if n==3 else None; '
        ) + command[-1]
        with self.assertRaises(ValueError):
            collect(config, self.root / 'cross-change')
        self.assertFalse((self.root / 'cross-change/comparison.json').exists())

    def test_preserves_stdout_stderr_and_json(self):
        command = self.command('import sys; print("diagnostic", file=sys.stderr); print(\'{"calls": 4}\')')
        result = execute(command, self.root, 'one', 5)
        self.assertEqual(result, {'calls': 4})
        self.assertIn('diagnostic', (self.root / 'one.stderr').read_text())
        self.assertEqual(json.loads((self.root / 'one.stdout').read_text()), result)

    def test_failure_and_bad_output_never_become_success(self):
        for index, source in enumerate(['raise SystemExit(2)', 'print("broken")', 'print("[]")']):
            with self.subTest(source=source), self.assertRaises(ValueError):
                execute(self.command(source), self.root, str(index), 5)
            self.assertTrue((self.root / f'{index}.stdout').exists())

    def test_timeout_preserves_diagnostics(self):
        with self.assertRaises(TimeoutError):
            execute(self.command('import time; print("started", flush=True); time.sleep(10)'),
                    self.root, 'slow', 0.2)
        self.assertIn('started', (self.root / 'slow.stdout').read_text())

    def test_fingerprint_tracks_content_and_rejects_missing_files(self):
        file = self.root / 'artifact'
        file.write_text('before')
        before = fingerprint([str(file)])
        self.assertEqual(before, fingerprint([str(file)]))
        file.write_text('after')
        self.assertNotEqual(before, fingerprint([str(file)]))
        with self.assertRaises(ValueError):
            fingerprint([])
        with self.assertRaises(OSError):
            fingerprint([str(self.root / 'missing')])


if __name__ == '__main__':
    unittest.main()
