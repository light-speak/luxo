"""Compare the stock API profiles and an isolated linker option on Intel 6975P-C."""

from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import shlex
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr83-intel-layout'
OUT = ROOT / '.tmp' / (NAME + '-native')
PARENT = 'c4d671f3ed822892aa0bbaa291a9f857582d8a9b'
MODES = ('stock', 'aligned')
ALIGN = '-ldflags=-funcalign=64'
STOCK = {
    '01': {
        'A': ('1eaccaa086fd254c694589be1b21c42580c8bfa327376d5bc3faff63441ce818',
              '0ca629ebbeef33930e4854f8014fba9b177035693f1dc84c05bfeb50a02feef2'),
        'H': ('4e59c225035428173de1671e9e5e1dad6e16a6dff4ff8505dbec9cc5e467f6cc',
              '8d7f72c5f9af751f6b24b0d043e5708f2373d94dda334e5f07c4e63e4bbf2f81'),
    },
    '05': {
        'A': ('12255ad5fa4b33adf5cde5621095f460d58a052e69f047db7a2dcfc9a07fd72b',
              '39fae2039cc89f7972de55ee21db43e16e7e1fbf26c13591d865802a72ccdd4b'),
        'H': ('4d1a6d95f549d47c7882351e6f55004b72c92da6bf4e2b979162184bbcc53a6e',
              '3c4b99c84bca2700796980c7fa17b38fb65c77cf7ca737f52593398846d05d81'),
    },
}


def require(value, problem):
    if not value:
        raise RuntimeError(problem)


def setup(checkout):
    prior = ROOT / 'scripts/diagnose-pr83-remaining-api/run.py'
    p = runpy.run_path(str(prior))['configure'].__globals__
    require(prior.read_bytes() == p['git']('show', f'{PARENT}:scripts/diagnose-pr83-remaining-api/run.py'),
            'changed stock measurement wrapper')
    p.update(NAME=NAME, OUT=OUT, SUMMARY=OUT.parent / (NAME + '-summary.json'),
             REF='refs/heads/diagnostics/' + NAME, SLOTS=range(1, 4))
    e = p['configure'](checkout)
    e['SCOPES'] = {key: e['SCOPES'][key] for key in STOCK}
    ws = e['SCOPES']['05']
    e['SCOPES']['05'] = ws._replace(selectors=(*ws.selectors, 'BenchmarkWSJSONEnvelopeUnicode/ascii1024/strict'),
                                    hot=ws.hot + r'|isStreamMsgBeforeUnicode|jsonutil\.ParseObject')
    e['CPUS'] = {case.cpu for case in e['SCOPES'].values()}
    p['FORMAL'] = {key: p['FORMAL'][key] for key in STOCK}
    stock_binding, check = e['binding'], e['verify_scope']

    def bind():
        return stock_binding() | {'previousStockRun': 46337630929, 'previousStockAttempt': 1,
                                  'previousStockELF': json.loads(json.dumps(STOCK)), 'linkerExperiment': ALIGN,
                                  'alignmentCanReplaceStockGate': False, 'outstandingFormalShard': '08'}

    def activation():
        git, text = p['git'], p['text']
        active = text(git('rev-parse', 'HEAD'))
        env = ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF')
        require(tuple(os.environ[key] for key in env) == (active, p['REPO'], 'push', p['REF']), 'wrong diagnostic event')
        files = (f'.github/workflows/diagnose-{NAME}.yml', f'scripts/diagnose-{NAME}/run.py')
        require(text(git('show', '-s', '--format=%P', active)) == PARENT and
                set(text(git('diff', '--no-renames', '--name-status', PARENT, active)).splitlines())
                == {'A\t' + file for file in files} and
                all((ROOT / file).read_bytes() == git('show', f'{active}:{file}') for file in files),
                'wrong diagnostic change set')
        return active, os.environ['GITHUB_RUN_ID'], os.environ['GITHUB_RUN_ATTEMPT']

    original_call = e['call']
    e.update(activation=activation, binding=bind, call=lambda *args, **kw: trace_call(original_call, *args, **kw),
             execute_scope=lambda *args: execute_scope(e, *args),
             verify_scope=lambda *args: verify_scope(check, *args))
    return e


def linker_command(trace):
    records = []
    for line in trace.splitlines():
        marker = re.search(r'(?<!\S)(/[^\s]+/pkg/tool/linux_amd64/link)(?=\s)', line)
        if marker:
            command = shlex.split(line[marker.start():])
            if '-importcfg' in command and '-o' in command:
                records.append(command)
    require(len(records) == 1, 'expected one executed test linker command')
    return records[0]


def trace_call(original, *args, cwd=ROOT, env=None):
    if Path(args[0]).name != 'benchrun' or len(args) < 2 or not args[1].startswith('compile-performance'):
        return original(*args, cwd=cwd, env=env)
    completed = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if completed.returncode != 0:
        sys.stderr.buffer.write(completed.stderr)
        completed.check_returncode()
    command = linker_command(completed.stderr.decode())
    linker = Path(command[0])
    receipt = {'command': command, 'sha256': sha256(linker.read_bytes()).hexdigest()}
    (Path(env['LUXO_WITNESS_PROFILE_LOG']) / 'linker.json').write_text(json.dumps(receipt) + '\n')
    return completed.stdout


def prepare(e, go, tools, wrapper, runtime, arms, work, key, case):
    scopes, binaries = {}, {}
    for mode in MODES:
        scope = OUT / f'{key}-{mode}'
        scope.mkdir()
        scopes[mode] = scope
        (scope / 'samples').mkdir()
        previous = os.environ['GOFLAGS']
        os.environ['GOFLAGS'] = '-x ' + ALIGN if mode == 'aligned' else '-x'
        try:
            binaries[mode] = {
                role: e['compile_arm'](go, tools, wrapper, runtime, role, source, work, scope, case, True)
                for role, source in arms.items()
            }
        finally:
            os.environ['GOFLAGS'] = previous
    return scopes, binaries


def measure(runtime, arms, case, key, scopes, binaries):
    header = 'process\tblock\tpair\tcomparison\tside\tarm\n'
    counts = dict.fromkeys(MODES, 0)
    with ExitStack() as stack:
        orders = {mode: stack.enter_context((scopes[mode] / 'samples/order.tsv').open('x')) for mode in MODES}
        mixed = stack.enter_context((OUT / (key + '-mixed-order.tsv')).open('x'))
        mixed.write('mode\t' + header)
        for order in orders.values():
            order.write(header)
        for block, index, comparison, sides in runtime['schedule']():
            for mode in MODES if (block + index) % 2 else MODES[::-1]:
                for side in sides:
                    side_name, role = ('left', 'right')[side], comparison[side]
                    counts[mode] += 1
                    row = f'{counts[mode]}\t{block}\t{index}\t{comparison}\t{side_name}\t{role}\n'
                    orders[mode].write(row)
                    mixed.write(mode + '\t' + row)
                    sample = runtime['sample'](binaries[mode][role], arms[role], case.package, case.selector, '200ms')
                    runtime['inventory'](sample, case.leaves, case.cpu, case.package)
                    filename = f'{comparison}-{block}.{side_name}.raw'
                    with (scopes[mode] / 'samples' / filename).open('ab') as stream:
                        stream.write(sample)
    return counts


def execute_scope(e, go, tools, wrapper, runtime, arms, work, key, case, native):
    require(native, 'timing requires the pinned hosted CPU')
    scopes, binaries = prepare(e, go, tools, wrapper, runtime, arms, work, key, case)
    runtime['CONFIG']['cpu'] = case.cpu
    counts = measure(runtime, arms, case, key, scopes, binaries)
    result = {}
    for mode, scope in scopes.items():
        expected = e['plan'](tools, scope, case)
        codes = runtime['gate'](tools, expected, arms['H'], scope / 'samples', case.package, case.leaves)
        result[mode] = {'processes': counts[mode], 'codes': codes}
    return result


class ModeArchive:
    def __init__(self, archive, key, mode):
        self.archive, self.key, self.mode = archive, key, mode

    def read(self, name):
        prefix = self.key + '/'
        if name.startswith(prefix):
            name = self.key + '-' + self.mode + '/' + name[len(prefix):]
        return self.archive.read(name)


def instruction(raw, operation):
    data = bytes.fromhex(raw)
    if len(data) == 5 and data[0] in (0xe8, 0xe9) and operation.endswith('(SB)'):
        return [data[:1].hex(), operation]
    if len(data) == 7 and data[:2] == b'\x83\x3d' and operation.startswith('CMPL runtime.writeBarrier(SB),'):
        return [(data[:2] + data[-1:]).hex(), operation]
    if len(data) == 7 and data[0] in (0x48, 0x4c) and data[1] in (0x8b, 0x89, 0x8d) and data[2] & 0xc7 == 5:
        if '(SB)' in operation or '(IP)' in operation:
            return [data[:3].hex(), re.sub(r'[-+]?0x[0-9a-f]+\(IP\)', '<disp>(IP)', operation)]
    return [raw]


def hot_shape(archive, key, role):
    base = f'{key}/{role}/'
    names = {name: (int(addr, 16), int(size)) for addr, size, _, name in
             (row.split(maxsplit=3) for row in archive.read(base + 'symbols.txt').decode().splitlines())}
    code = {}
    for section in archive.read(base + 'hot.txt').decode().split('TEXT ')[1:]:
        title, *rows = section.splitlines()
        name, sep, _ = title.partition('(SB) ')
        require(sep and name in names and name not in code, 'incomplete or duplicated disassembly')
        start, size = names[name]
        parsed = [(int(addr, 16)-start, *instruction(raw, op)) for _, addr, raw, op in
                  (row.strip().split(maxsplit=3) for row in rows if row.strip())]
        require(parsed and parsed[0][0] == 0 and parsed[-1][0] < size, 'wrong disassembly extent')
        code[name] = {'address': start, 'size': size, 'sha256': sha256(json.dumps(parsed).encode()).hexdigest()}
    return code


def linker_delta(stock, aligned):
    flag = '-funcalign=64'

    def stable(record):
        return [re.sub(r'/[^/ ]*/go-build[0-9]+/', '$WORK/', value)
                for value in record['command'] if not value.startswith('-buildid=') and value != flag]

    return (re.fullmatch('[a-f0-9]{64}', stock['sha256']) is not None and stock['sha256'] == aligned['sha256']
            and not any(arg.startswith('-funcalign') for arg in stock['command'])
            and [arg for arg in aligned['command'] if arg.startswith('-funcalign')] == [flag]
            and stable(stock) == stable(aligned))


def linkage(stock, aligned, key, role):
    base = f'{key}/{role}/'
    a, h = (hot_shape(archive, key, role) for archive in (stock, aligned))
    a_flags, h_flags = (archive.read(base + 'buildinfo.txt').decode().splitlines()[1:] for archive in (stock, aligned))
    require(a_flags == h_flags, 'linked build metadata differs')
    stock_link, aligned_link = (json.loads(archive.read(base + 'linker.json')) for archive in (stock, aligned))
    link_delta = linker_delta(stock_link, aligned_link)
    require(link_delta, 'traced linker changed more than the alignment flag')
    a_elf, h_elf = (json.loads(archive.read(base + 'elf.json')) for archive in (stock, aligned))
    same = {name: a[name]['size'] == h[name]['size'] and a[name]['sha256'] == h[name]['sha256']
            for name in a.keys() & h.keys()}
    return {'stockSectionMatch': (a_elf['text'], a_elf['rodata']) == STOCK[key][role],
            'executableMoved': a_elf['text'] != h_elf['text'], 'linkerDeltaVerified': link_delta, 'stock': a, 'aligned': h,
            'sameHotInstructionShape': same, 'allHotEntriesAligned': bool(h) and
            all(record['address'] % 64 == 0 for record in h.values()), 'sameSymbols': a.keys() == h.keys()}


def verify_scope(check, archive, runtime, key, case, result):
    require(result.keys() == set(MODES), 'missing stock or diagnostic samples')
    views = {mode: ModeArchive(archive, key, mode) for mode in MODES}
    verified = {mode: check(views[mode], runtime, key, case, result[mode]) for mode in MODES}
    counts = dict.fromkeys(MODES, 0)
    mixed = ['mode\tprocess\tblock\tpair\tcomparison\tside\tarm']
    for block, index, comparison, sides in runtime['schedule']():
        for mode in MODES if (block + index) % 2 else MODES[::-1]:
            for side in sides:
                counts[mode] += 1
                mixed.append(f"{mode}\t{counts[mode]}\t{block}\t{index}\t{comparison}\t{('left', 'right')[side]}\t{comparison[side]}")
    require(archive.read(key + '-mixed-order.tsv').decode().splitlines() == mixed, 'wrong interleaved process order')
    gates = {mode: view.read(f'{key}/samples/AH-1.forward.gate.txt').decode() for mode, view in views.items()}
    for role in 'AH':
        name = f'{key}/{role}/{case.stem}.dependencies.tsv'
        require(views['stock'].read(name) == views['aligned'].read(name), 'linker experiment changed the dependencies')
    evidence = {role: linkage(views['stock'], views['aligned'], key, role) for role in 'AH'}
    return verified['stock'] | {'stockGate': gates['stock'], 'alignmentGate': gates['aligned'],
                                'alignmentCodes': verified['aligned']['codes'], 'linkageExperiment': evidence,
                                'alignmentCanReplaceStockGate': False}


if __name__ == '__main__':
    require(sys.argv[1:] in ([], ['--probe'], ['--summarize']), 'use --probe or --summarize')
    setup(OUT.parent / 'pr83-remaining-engine')['main']()
