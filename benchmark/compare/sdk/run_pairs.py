"""Run fixed SDK commands in alternating order; resource/protocol certification is separate."""

import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import signal
import subprocess

from results import MATCH_FIELDS, compare, integer, require, validate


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


def save(path, value):
    path.write_text(json.dumps(value, indent=2, allow_nan=False) + '\n')


def prepare(config):
    require(isinstance(config, dict), 'configuration object required')
    rounds, timeout = config.get('rounds'), config.get('timeout_seconds')
    require(integer(rounds, 3), 'at least three rounds required')
    require(type(timeout) in (int, float) and math.isfinite(timeout) and timeout > 0,
            'positive finite command timeout required')
    require(set(config.get('clients', {})) == {'luxo', 'grpc'}, 'both clients required')
    expected = config.get('expected', {})
    require(set(expected) == set(MATCH_FIELDS), 'complete expected workload required')
    calls = config.get('measured_calls')
    require(integer(calls, 1), 'measured call count required')
    hashes = {name: fingerprint(client['artifacts']) for name, client in config['clients'].items()}
    return rounds, timeout, expected, calls, hashes


def verify_artifacts(clients, hashes):
    for name, client in clients.items():
        require(fingerprint(client['artifacts']) == hashes[name], 'artifact changed: ' + name)


def collect(config, output):
    rounds, timeout, expected, calls, hashes = prepare(config)
    output.mkdir(parents=True, exist_ok=False)
    save(output / 'config.json', config)
    rows = []
    try:
        for number in range(1, rounds + 1):
            order = ('luxo', 'grpc') if number % 2 else ('grpc', 'luxo')
            for position, name in enumerate(order):
                client = config['clients'][name]
                verify_artifacts(config['clients'], hashes)
                raw = execute(client['command'], output, f'{number}-{name}', timeout)
                verify_artifacts(config['clients'], hashes)
                row = normalize(raw, expected, name, number, position, hashes[name], calls)
                rows.append(row)
                save(output / 'runs.json', rows)
        result = compare(rows)
        save(output / 'comparison.json', result)
        return result
    except (ValueError, OSError, TimeoutError, KeyboardInterrupt) as error:
        save(output / 'failure.json', {'error': str(error), 'completed_runs': len(rows)})
        raise


def normalize(raw, expected, name, number, position, artifact, calls):
    metadata = dict(expected, implementation=name, round=number, position=position, artifact_sha256=artifact)
    for key, value in metadata.items():
        require(key not in raw or raw[key] == value, 'client metadata mismatch: ' + key)
    row = dict(raw, **metadata)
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
