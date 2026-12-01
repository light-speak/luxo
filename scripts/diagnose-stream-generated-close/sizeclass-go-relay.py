#!/usr/bin/env python3
"""Invoke the pinned real compiler after adding the diagnostic testing overlay."""
from hashlib import sha256
import json
import os
from pathlib import Path
import sys

real = os.environ['LUXO_PROBE_REAL_GO']
args = sys.argv[1:]
if args[:3] == ['test', '-trimpath', '-c']:
    index, = (i for i,arg in enumerate(args) if arg.startswith('-overlay='))
    compiler_overlay = Path(args[index].split('=', 1)[1])
    original = json.loads(compiler_overlay.read_bytes())['Replace']
    std = Path(os.environ['LUXO_PROBE_TESTING_OVERLAY'])
    additional = json.loads(std.read_bytes())['Replace']
    source, = additional
    patched = Path(additional[source])
    if not source.endswith('/src/testing/benchmark.go') or original.keys() & additional.keys():
        raise ValueError('unexpected or overlapping testing overlay')
    evidence = Path(os.environ['LUXO_WITNESS_PROFILE_LOG'])
    merged = compiler_overlay.parent / (compiler_overlay.stem + '-sizeclass.json')
    with merged.open('x') as output:
        json.dump({'Replace': original | additional}, output, indent=2)
        output.write('\n')
    sha = lambda file: sha256(file.read_bytes()).hexdigest()
    with (evidence / 'testing-sizeclass-overlay.json').open('x') as output:
        json.dump({'originalFixtureOverlaySHA256': sha(compiler_overlay),
                   'testingSourceSHA256': sha(Path(source)), 'testingProbeSHA256': sha(patched),
                   'combinedOverlaySHA256': sha(merged), 'joinedEntryCount': len(original) + 1},
                  output, indent=2)
        output.write('\n')
    args[index] = '-overlay=' + str(merged)
os.execv(real, [real, *args])
