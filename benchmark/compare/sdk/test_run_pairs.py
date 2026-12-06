import json
from contextlib import nullcontext
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch
import signal
import os
import subprocess
import time
import sys

from measure import measure
from run_pairs import collect, execute, execute_startup, fingerprint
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

    def configuration(self, swift=False):
        clients = {}
        expected = {key: run('luxo', 1, 0)[key] for key in MATCH_FIELDS}
        if swift:
            expected['platform'] = 'swift-macos'
        for name in (('urlsession', 'luxonio', 'grpc') if swift else ('luxo', 'grpc')):
            artifact = self.root / (name + '.bin')
            artifact.write_text(name)
            raw = run('grpc' if name == 'grpc' else 'luxo', 1, 0)
            raw.update(expected)
            if swift and name != 'grpc':
                raw['transport_backend'] = name
            for key in ('round', 'position', 'artifact_sha256'):
                raw.pop(key)
            clients[name] = {'command': self.command('print(' + repr(json.dumps(raw)) + ')'),
                             'artifacts': [str(artifact)]}
        return {'rounds': 6 if swift else 3, 'timeout_seconds': 5, 'measured_calls': 4,
                'clients': clients, 'expected': expected}

    def test_collect_alternates_and_retains_all_raw_runs(self):
        output = self.root / 'runs'
        result = collect(self.configuration(), output)
        self.assertEqual([pair['first'] for pair in result['pairs']], ['luxo', 'grpc', 'luxo'])
        self.assertEqual(len(list(output.glob('*.stdout'))), 6)
        self.assertEqual(len(json.loads((output / 'runs.json').read_text())), 6)

    def test_swift_comparison_runs_every_transport_in_every_order(self):
        output = self.root / 'swift'
        result = collect(self.configuration(swift=True), output)
        self.assertEqual([round['order'] for round in result['rounds']], [
            ['urlsession', 'luxonio', 'grpc'], ['luxonio', 'grpc', 'urlsession'],
            ['grpc', 'urlsession', 'luxonio'], ['urlsession', 'grpc', 'luxonio'],
            ['grpc', 'luxonio', 'urlsession'], ['luxonio', 'urlsession', 'grpc'],
        ])
        self.assertEqual(set(result['summary']), {'urlsession', 'luxonio', 'grpc'})
        self.assertEqual(len(list(output.glob('*.stdout'))), 18)

    def test_swift_comparison_rejects_wrong_backend_and_incomplete_rotation(self):
        config = self.configuration(swift=True)
        config['rounds'] = 4
        with self.assertRaisesRegex(ValueError, 'multiple of six'):
            collect(config, self.root / 'unbalanced')
        config['rounds'] = 6
        command = config['clients']['luxonio']['command']
        command[-1] = command[-1].replace('"luxonio"', '"urlsession"')
        with self.assertRaisesRegex(ValueError, 'transport backend'):
            collect(config, self.root / 'wrong-backend')
        self.assertFalse((self.root / 'wrong-backend/comparison.json').exists())

    def test_public_swift_measurement_shares_one_luxo_server(self):
        start = Mock(side_effect=['luxo', 'grpc'])
        builds = {'echo': {'path': str(self.root), 'stock': {'id': 'server-image'}}}
        with patch('measure.read_builds', return_value=builds), \
                patch('measure.containers', return_value=nullcontext(start)), \
                patch('measure.local_port', side_effect=[4441, 4442]), \
                patch('measure.wait_port'), \
                patch('measure.command_for', return_value=(['client'], ['artifact'], 'Swift 6.4.2')) as command, \
                patch('measure.collect') as collect_runs:
            measure(self.root, 'swift-transports', 2, 1, 6)
        self.assertEqual([call.args[0] for call in start.call_args_list], ['luxo', 'grpc'])
        self.assertEqual(start.call_args_list[-1].args[-1], 'grpc-static-window')
        self.assertEqual({call.args[2]: call.args[-1] for call in command.call_args_list}, {
            'urlsession': 'https://localhost:4441',
            'luxonio': 'https://localhost:4441',
            'grpc': 'https://localhost:4442',
        })
        self.assertEqual(set(collect_runs.call_args.args[0]['clients']), {'urlsession', 'luxonio', 'grpc'})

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

    def test_startup_requires_the_complete_client_phase_protocol(self):
        child = '''
import json
print('{"benchmark_phase":"ready"}', flush=True)
assert input() == 'go'
print('{"benchmark_phase":"done"}', flush=True)
assert input() == 'ack'
print(json.dumps({"verified_calls": 1}), flush=True)
'''
        result = execute_startup(self.command(child), self.root, 'first-echo', 5)
        self.assertEqual(result['verified_calls'], 1)
        self.assertGreater(result['process_to_first_echo_ns'], 0)
        lines = (self.root / 'first-echo.stdout').read_text().splitlines()
        self.assertEqual([json.loads(line) for line in lines], [
            {'benchmark_phase': 'ready'}, {'benchmark_phase': 'done'}, {'verified_calls': 1},
        ])
        wrong = child.replace('{"benchmark_phase":"done"}', '{"benchmark_phase":"ready"}')
        with self.assertRaisesRegex(ValueError, 'expected benchmark phase done'):
            execute_startup(self.command(wrong), self.root, 'invalid-phase', 5)

    def test_startup_collection_balances_process_order_and_retains_samples(self):
        config = self.configuration()
        config.update(rounds=4, measured_calls=1, measure_startup=True)
        config['expected'].update(concurrency=1, warmup_calls=1)
        for name, client in config['clients'].items():
            raw = run(name, 1, 0)
            raw.update(concurrency=1, warmup_calls=1, verified_calls=1, latencies_ns=[100])
            for key in ('round', 'position', 'artifact_sha256'):
                raw.pop(key)
            source = '''
print('{"benchmark_phase":"ready"}', flush=True)
assert input() == 'go'
print('{"benchmark_phase":"done"}', flush=True)
assert input() == 'ack'
'''
            client['command'] = self.command(source + 'print(' + repr(json.dumps(raw)) + ')')
        output = self.root / 'startup'
        result = collect(config, output)
        self.assertEqual(result['orders'], [('luxo', 'grpc'), ('grpc', 'luxo')] * 2)
        self.assertEqual(result['configuration']['connection_mode'], 'fresh-client-process')
        self.assertEqual([item['samples'] for item in result['summary'].values()], [4, 4])
        self.assertTrue(all(row['process_to_first_echo_ns'] > 0
                            for row in json.loads((output / 'runs.json').read_text())))

    def test_startup_timeout_reaps_the_owned_client(self):
        marker = self.root / 'startup.pid'
        child = '''
import os, time
from pathlib import Path
Path(%r).write_text(str(os.getpid()))
print('{"benchmark_phase":"ready"}', flush=True)
assert input() == 'go'
time.sleep(30)
''' % str(marker)
        with self.assertRaises(TimeoutError):
            execute_startup(self.command(child), self.root, 'startup-timeout', 1)
        self.assertIn('ready', (self.root / 'startup-timeout.stdout').read_text())
        with self.assertRaises(ProcessLookupError):
            os.kill(int(marker.read_text()), 0)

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
