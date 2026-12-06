"""Run fixed SDK commands in balanced orders and retain the verified samples."""

import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import select
import signal
import subprocess
import time

from results import MATCH_FIELDS, compare, compare_startup, integer, measurement_orders, require, validate


def fingerprint(files):
    require(isinstance(files, list) and bool(files), 'artifact files required')
    entries = {}
    for name in files:
        path = Path(name).resolve(strict=True)
        require(path.is_file(), 'artifact must be a file')
        digest = hashlib.sha256()
        with path.open('rb') as stream:
            for chunk in iter(lambda: stream.read(1024 * 1024), b''):
                digest.update(chunk)
        entries[str(path)] = digest.hexdigest()
    return hashlib.sha256(json.dumps(entries, sort_keys=True).encode()).hexdigest()


def execute(command, output, name, timeout):
    require(isinstance(command, list) and command and
            all(isinstance(arg, str) and arg for arg in command), 'nonempty argv required')
    with (output / (name + '.stdout')).open('wb') as stdout, \
            (output / (name + '.stderr')).open('wb') as stderr:
        process = subprocess.Popen(command, stdout=stdout, stderr=stderr, start_new_session=True)
        try:
            status = process.wait(timeout=timeout)
        except BaseException as error:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait()
            if isinstance(error, subprocess.TimeoutExpired):
                raise TimeoutError(name + ': deadline exceeded') from None
            raise
    require(status == 0, name + ': command failed; see stderr')
    row = json.loads((output / (name + '.stdout')).read_text())
    require(isinstance(row, dict), name + ': JSON object required')
    return row


def startup_lines(pipe, transcript, deadline):
    pending = bytearray()
    descriptor = pipe.fileno()
    while True:
        newline = pending.find(b'\n')
        if newline >= 0:
            line = bytes(pending[:newline])
            del pending[:newline + 1]
            yield line
            continue
        wait = deadline - time.monotonic()
        if wait <= 0 or not select.select([descriptor], [], [], wait)[0]:
            raise TimeoutError('SDK startup controller deadline exceeded')
        received = os.read(descriptor, 65536)
        if not received:
            require(not pending, 'incomplete benchmark phase line')
            return
        transcript.write(received)
        pending.extend(received)
        require(len(pending) <= 65536, 'oversized benchmark phase line')


def execute_startup(command, output, name, timeout):
    env = dict(os.environ, LUXO_BENCH_PHASE_CONTROL='1')
    with (output / (name + '.stdout')).open('wb') as transcript, (output / (name + '.stderr')).open('wb') as stderr:
        deadline = time.monotonic() + timeout
        started = time.monotonic_ns()
        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=stderr,
                              env=env, start_new_session=True) as child:
            try:
                lines = startup_lines(child.stdout, transcript, deadline)
                ready = next(lines, b'null')
                elapsed = time.monotonic_ns() - started
                require(json.loads(ready) == {'benchmark_phase': 'ready'}, 'expected benchmark phase ready')
                child.stdin.write(b'go\n')
                child.stdin.flush()
                require(json.loads(next(lines, b'null')) == {'benchmark_phase': 'done'}, 'expected benchmark phase done')
                child.stdin.write(b'ack\n')
                child.stdin.flush()
                row = json.loads(next(lines, b'null'))
                require(next(lines, None) is None, 'unexpected data after SDK startup report')
                require(child.wait(timeout=max(0, deadline - time.monotonic())) == 0, name + ': command failed')
            except BaseException as error:
                try:
                    os.killpg(child.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                child.wait()
                if isinstance(error, subprocess.TimeoutExpired):
                    raise TimeoutError(name + ': SDK startup deadline exceeded') from None
                raise
    require(isinstance(row, dict) and 'process_to_first_echo_ns' not in row, 'invalid SDK startup JSON report')
    return dict(row, process_to_first_echo_ns=elapsed)


def save(path, value):
    path.write_text(json.dumps(value, indent=2, allow_nan=False) + '\n')


def prepare(config):
    require(isinstance(config, dict), 'configuration object required')
    rounds, timeout = config.get('rounds'), config.get('timeout_seconds')
    require(type(timeout) in (int, float) and math.isfinite(timeout) and timeout > 0,
            'positive finite command timeout required')
    expected = config.get('expected', {})
    require(set(expected) == set(MATCH_FIELDS), 'complete expected workload required')
    orders = measurement_orders(config.get('clients', {}), rounds, expected['platform'])
    calls = config.get('measured_calls')
    require(integer(calls, 1), 'measured call count required')
    hashes = {name: fingerprint(client['artifacts']) for name, client in config['clients'].items()}
    return orders, timeout, expected, calls, hashes


def verify_artifacts(clients, hashes):
    for name, client in clients.items():
        require(fingerprint(client['artifacts']) == hashes[name], 'artifact changed: ' + name)


def collect(config, output):
    orders, timeout, expected, calls, hashes = prepare(config)
    startup = config.get('measure_startup', False)
    require(type(startup) is bool, 'invalid SDK startup mode')
    if startup:
        require(calls == expected['concurrency'] == expected['warmup_calls'] == 1 and config['rounds'] % 2 == 0,
                'startup requires a single worker, first echo and follow-up call')
    launch = execute_startup if startup else execute
    output.mkdir(parents=True, exist_ok=False)
    save(output / 'config.json', config)
    rows = []
    try:
        for number, order in enumerate(orders, 1):
            for position, name in enumerate(order):
                client = config['clients'][name]
                verify_artifacts(config['clients'], hashes)
                raw = launch(client['command'], output, f'{number}-{name}', timeout)
                verify_artifacts(config['clients'], hashes)
                row = normalize(raw, expected, name, number, position, hashes[name], calls)
                rows.append(row)
                save(output / 'runs.json', rows)
        result = compare_startup(rows) if startup else compare(rows)
        save(output / 'comparison.json', result)
        return result
    except (ValueError, OSError, TimeoutError, KeyboardInterrupt) as error:
        save(output / 'failure.json', {'error': str(error), 'completed_runs': len(rows)})
        raise


def normalize(raw, expected, name, number, position, artifact, calls):
    implementation = 'luxo' if name in ('urlsession', 'luxonio') else name
    metadata = dict(expected, implementation=implementation, round=number, position=position, artifact_sha256=artifact)
    for key, value in metadata.items():
        require(key not in raw or raw[key] == value, 'client metadata mismatch: ' + key)
    row = dict(raw, **metadata)
    row['implementation'] = name
    require(row.get('verified_calls') == calls, 'unexpected measured call count')
    validate(row)
    return row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('config', type=Path)
    parser.add_argument('output', type=Path, help='new directory inside project .tmp')
    args = parser.parse_args()
    try:
        args.output.resolve().relative_to(Path(__file__).resolve().parents[3] / '.tmp')
        result = collect(json.loads(args.config.read_text()), args.output)
    except (ValueError, OSError, TimeoutError) as error:
        parser.exit(1, str(error) + '\n')
    print(json.dumps(result, indent=2, allow_nan=False))


if __name__ == '__main__':
    main()
