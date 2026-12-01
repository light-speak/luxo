"""Verify per-B size classes against the original Go benchmark result lines."""
import json
from pathlib import Path
import re
import sys


ROW = re.compile(r'^(Benchmark\S+)\s+(\d+)\s+\S+ ns/op\s+(\d+) B/op\s+(\d+) allocs/op$')


def require(value, message):
    if not value:
        raise ValueError(message)


def verify(text, prefix):
    rows, probes = {}, {}
    for line in text.splitlines():
        original = ROW.fullmatch(line)
        if original and original[1].startswith(prefix):
            name, n, bytes_, objects = original.groups()
            require(name not in rows, f'duplicate benchmark result: {name}')
            rows[name] = tuple(map(int, (n, objects, bytes_)))
        if line.startswith('LUXO_SIZECLASS_INVALID '):
            raise ValueError(line)
        if not line.startswith('LUXO_SIZECLASS '):
            continue
        _, name, n, objects, bytes_, residual_objects, residual_bytes, *sizes = line.split()
        require(name.startswith(prefix) and name not in probes, f'unexpected or repeated probe row: {name}')
        claims = [part.split(':', 1) for part in sizes]
        classes = {int(size): int(count) for size, count in claims}
        require(len(classes) == len(claims) and all(s > 0 and c > 0 for s, c in classes.items()),
                f'invalid class inventory: {name}')
        n, objects, bytes_, residual_objects, residual_bytes = map(int, (n, objects, bytes_, residual_objects, residual_bytes))
        require(n > 0 and min(residual_objects, residual_bytes) >= 0, f'negative residual: {name}')
        require(sum(classes.values()) + residual_objects == objects, f'object sum disagrees: {name}')
        require(sum(s*c for s,c in classes.items()) + residual_bytes == bytes_, f'byte sum disagrees: {name}')
        probes[name] = {'N': n, 'objects': objects, 'bytes': bytes_, 'residualObjects': residual_objects,
                        'residualBytes': residual_bytes, 'allocationClasses': classes}
    require(rows and rows.keys() == probes.keys(), 'missing named benchmark or size-class report')
    for name, result in rows.items():
        probe = probes[name]
        n = probe['N']
        require(result == (n, probe['objects'] // n, probe['bytes'] // n), f'benchmark arithmetic mismatch: {name}')
    return probes


if __name__ == '__main__':
    prefix, fname = sys.argv[1:]
    print(json.dumps(verify(Path(fname).read_text(), prefix), indent=2))
