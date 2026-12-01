"""Read diagnostic raw samples in the same on-disk schedule as the strict runner."""
from fractions import Fraction
import json
from pathlib import Path
import re
import statistics
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from verify import require, verify

PREFIX = 'BenchmarkGeneratedGatewayTCPDisconnect/'
OWNED = (PREFIX + 'Owned=1-2', PREFIX + 'Owned=24-2')
CPU = 'cpu: AMD EPYC 7763 64-Core Processor'


def paired_samples(read, kind, group, side):
    raw = read(f'{kind}-{group}.{side}.raw')
    blocks = [x for x in re.split(r'(?=^goos: linux$)', raw, flags=re.M) if x]
    require(len(blocks) == 10, 'missing original 10-process sample group')
    for block in blocks:
        require(block.splitlines()[3].strip() == CPU and block.splitlines()[-1] == 'PASS',
                'invalid CPU or bench process result')
        result = verify(block, PREFIX)
        require(set(result) == set(OWNED), 'missing named benchmark or extra leaf')
        yield result


def compare(left, right):
    require(left and len(left) == len(right), "incomplete paired input")
    def per_op(row, field):
        return Fraction(row[field], row['N'])

    def per_class(row, size):
        return Fraction(row['allocationClasses'].get(size, 0), row['N'])

    sizes = sorted({k for row in left + right for k in row['allocationClasses']})
    classes = {}
    for size in sizes:
        lef, rig = ([per_class(row, size) for row in group] for group in (left, right))
        med_delta = statistics.median(rig) - statistics.median(lef)
        classes[str(size)] = {'medianDeltaObjectsPerOp': str(med_delta), 'medianDeltaBytesPerOp': str(size*med_delta),
                         'pairDeltaObjectsPerOp': [str(b-a) for a,b in zip(lef,rig)]}
    result = {'allocationClasses': classes}
    for field in ('objects', 'bytes', 'residualObjects', 'residualBytes'):
        lef, rig = ([per_op(row, field) for row in group] for group in (left, right))
        result[field] = {'leftMedian': str(statistics.median(lef)), 'rightMedian': str(statistics.median(rig)),
                         'pairDeltasPerOp': [str(b-a) for a,b in zip(lef,rig)]}
    return result


def summarize(read):
    groups = {}
    for group in (1,2):
        for kind in ('AA','AH','HH'):
            left,right = (list(paired_samples(read,kind,group,side)) for side in ('left','right'))
            groups[f'{kind}-{group}'] = {name:compare([row[name] for row in left],[row[name] for row in right]) for name in OWNED}
    return {'diagnosticOnly': True, 'groups': groups}


def main():
    samples = Path(sys.argv[1])
    print(json.dumps(summarize(lambda name: (samples/name).read_text()), indent=2))


if __name__ == '__main__':
    main()
