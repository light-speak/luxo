#!/usr/bin/env python3
"""Recheck four PR 84 performance scopes on their original hosted CPU families."""

from collections import Counter
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr84-four-scope'
REF = 'refs/heads/diagnostics/' + NAME
REPO = 'light-speak/luxo'
REPO_ID = 1199679598
OUT = ROOT / '.tmp' / (NAME + '-native')
FILES = {f'.github/workflows/diagnose-{NAME}.yml',
         f'scripts/diagnose-{NAME}/run.py', f'scripts/diagnose-{NAME}/scopes.json'}
CASES = json.loads((HERE / 'scopes.json').read_bytes())
SLOTS = range(1, 9)
FORMAL_RUN = 46343379364
FORMAL_ATTEMPT = 1
SOURCE = {
    'A': {'sha': '645a7e50ba3f7333352d56925ab44aa6e78d349e', 'tree': 'a19a07dec0b57e1477a34b49971bda58ec4218e7'},
    'H': {'sha': '65a63709f25dc0584fd2bb208c179aa27878257b', 'tree': 'a75b090f1454379212880947b11c2d2131735265'},
}
PACKAGE = 'pkg/lux/api'
PROFILE = 'api-non-identity'
STEM = 'pkg-lux-api-api-non-identity'
TRACE_TEST = 'trace_encoding_test.go'
TRACE_HASH = {
    'A': 'fd9747cf063b1422c721ca86cdbf6b2a66db7f3cfeda22bfc1d4d070b6b1fc51',
    'H': '211d4aac2b1065c7f3f03c44c7d7040d94e20094721d2514d149b31f9148400f',
}
MODES = ('stock', 'attribution')
HARNESS = '5376367706e217b18a676dfe932004a0f5419a04'
HARNESS_FILES = {
    'run.py': 'c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea',
    'manifest.json': '0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0',
    'go-capture.py': 'b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9',
}
PROFILE_SHA = '7d212d3a143c70f8978c46ccd56b12e5aaa184cb06bdb061b1dbade9a1e5dad3'
OVERLAY_SHA = '13ed9b58f43344fc4beee5c168faad0ba0fb4ab7d411541d9005b76d559a45d0'
BENCHSTAT = 'golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70'
GO_ENV = dict(GOVERSION='go1.27.1', GOHOSTOS='linux', GOHOSTARCH='amd64', GOOS='linux', GOARCH='amd64',
              GOAMD64='v1', CGO_ENABLED='1', GOFLAGS='', GOTOOLCHAIN='local', CC='gcc', CXX='g++',
              CGO_CFLAGS='-O2 -g', CGO_CPPFLAGS='', CGO_CXXFLAGS='-O2 -g', CGO_LDFLAGS='-O2 -g')


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def sha(data):
    return sha256(data).hexdigest()


def save(path, data):
    with path.open('x') as stream:
        json.dump(data, stream, indent=2, sort_keys=True)
        stream.write('\n')


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return call('git', '--no-replace-objects', *args, cwd=cwd)


def script_source(repo, revision, path):
    return git('show', f'{revision}:{path}', cwd=repo)


def activation():
    active = git('rev-parse', 'HEAD').decode().strip()
    expected = (active, REPO, 'push', REF)
    require(tuple(os.environ[key] for key in ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF')) == expected,
            'unexpected diagnostic event')
    require(git('show', '-s', '--format=%P', active).decode().strip() == SOURCE['H']['sha'], 'unexpected diagnostic parent')
    changed = git('diff', '--no-renames', '--name-status', SOURCE['H']['sha'], active).decode().splitlines()
    require(set(changed) == {'A\t' + path for path in FILES}
            and all((ROOT / path).read_bytes() == script_source(ROOT, active, path) for path in FILES),
            'unexpected diagnostic changes')
    return {'diagnostic': active, 'run': int(os.environ['GITHUB_RUN_ID']), 'attempt': int(os.environ['GITHUB_RUN_ATTEMPT'])}


def scope_for_cpu(cpu):
    return next((scope for scope, case in CASES.items() if case['cpu'] == cpu), None)


def boot():
    return Path('/proc/sys/kernel/random/boot_id').read_text().strip()


def route():
    event = activation()
    models = {row.split(':', 1)[1].strip(' \t') for row in Path('/proc/cpuinfo').read_text().splitlines()
              if row.startswith('model name')}
    slot = int(os.environ['SLOT'])
    require(len(models) == 1 and slot in SLOTS and os.environ['RUNNER_ENVIRONMENT'] == 'github-hosted',
            'wrong hosted runner')
    cpu = models.pop()
    scope = scope_for_cpu(cpu)
    if scope:
        require(call('uname', '-sm').strip() == b'Linux x86_64'
                and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines()
                and call('getconf', '_NPROCESSORS_ONLN').strip() == b'4', 'wrong original runner platform')
    return {**event, 'slot': slot, 'cpu': cpu, 'scope': scope, 'boot': boot()}


def load_harness():
    checkout = ROOT / '.tmp/pr204-native-harness'
    path = checkout / 'scripts/diagnose-pr83-amd'
    require(git('rev-parse', 'HEAD', cwd=checkout).decode().strip() == HARNESS
            and all(sha((path / name).read_bytes()) == digest for name, digest in HARNESS_FILES.items()),
            'wrong paired harness revision or file digest')
    runtime = runpy.run_path(str(path / 'run.py'))['measure'].__globals__
    return runtime, path


def selector(names):
    require(all(re.fullmatch(r'Benchmark[A-Za-z0-9]+(?:/[A-Za-z0-9=-]+)+-2', name) for name in names)
            and len(names) == len(set(names)), 'invalid benchmark leaf inventory')
    return '|'.join('/'.join(f'^{segment}$' for segment in name[:-2].split('/')) for name in sorted(names))


def formal_keys(case):
    return {f'github.com/light-speak/luxo/{PACKAGE}/{name.removeprefix("Benchmark")}' for name in case['formal']}


def check_source(repo):
    for role, source in SOURCE.items():
        require(git('rev-parse', source['sha'] + '^{tree}', cwd=repo).decode().strip() == source['tree'], 'wrong product tree')
        require(sha(script_source(repo, source['sha'], f'{PACKAGE}/{TRACE_TEST}')) == TRACE_HASH[role], 'wrong trace fixture')
        for scope, case in CASES.items():
            payload = script_source(repo, source['sha'], f'{PACKAGE}/{case["fixture"]}')
            require(sha(payload) == case['fixtureSHA256'], 'wrong benchmark fixture')
            if scope != '02':
                require(sha(project_direct(case, payload)) == case['projectedSHA256'], 'wrong direct projection')
    require(set(git('diff', '--no-renames', '--name-only', SOURCE['A']['sha'], SOURCE['H']['sha'],
                    cwd=repo).decode().splitlines()) ==
            {f'{PACKAGE}/trace.go', f'{PACKAGE}/{TRACE_TEST}', 'pkg/lux/rpc/error_data.go', 'pkg/lux/rpc/error_data_test.go'},
            'unexpected product delta')


def project_direct(case, data):
    root = case['formal'][0].split('/')[0]
    begin = f'func {root}(b *testing.B) {{\n'.encode()
    require(data.count(begin) == 1, 'ambiguous benchmark entry')
    start = data.index(begin)
    stop = data.index(b'\n}\n', start) + 3
    old, replacement = (case[key].encode() for key in ('replace', 'with'))
    body = data[start:stop]
    require(body.count(old) == 1 and old != replacement, 'ambiguous direct projection')
    return data[:start] + body.replace(old, replacement, 1) + data[stop:]


def verify_zip(meta, raw, run, head):
    signed = meta['workflow_run']
    require((signed['id'], signed['repository_id'], signed['head_repository_id'], signed['head_sha']) ==
            (run, REPO_ID, REPO_ID, head) and meta['expired'] is False and len(raw) == meta['size_in_bytes']
            and meta['digest'] == 'sha256:' + sha(raw), 'wrong artifact identity or digest')
    archive = ZipFile(BytesIO(raw))
    require(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist()), 'damaged archive')
    return archive


def verify_formal(scope, meta, raw):
    case = CASES[scope]
    require((meta['id'], meta['name'], meta['digest']) ==
            (case['artifact'], f'performance-evidence-{scope}-{FORMAL_ATTEMPT}', 'sha256:' + case['archiveSHA256']),
            'wrong formal artifact')
    with verify_zip(meta, raw, FORMAL_RUN, SOURCE['H']['sha']) as archive:
        revisions = archive.read('benchmark-revisions.txt').decode().splitlines()
        require(revisions == [f"base_sha={SOURCE['A']['sha']}", f"tested_sha={SOURCE['H']['sha']}"]
                and sha(archive.read('benchmark-compile-profile.txt')) == PROFILE_SHA, 'wrong formal revisions or profile')
        require(re.findall(r'^Model name:[ \t]+(.+)$', archive.read('benchmark-environment.txt').decode(), re.M)
                == [case['cpu']], 'wrong official CPU')
        prefix = f'{PACKAGE}\t{PROFILE}\t'
        batch = [row for row in archive.read('benchmark-confirmation-batch.tsv').decode().splitlines() if row.startswith(prefix)]
        require(batch == [prefix + selector(case['formal'])], 'wrong original formal filter')
        for suffix in ('base', 'head'):
            verify_formal_raw(archive.read(f'benchmark-raw-confirmation-{suffix}.txt'), case)
        gate = archive.read('benchmark-gate.txt').decode()
        confirmed = re.findall(r'^confirmed performance regression: (\S+) (\S+) ', gate, re.M)
        require(Counter(confirmed) == Counter((name, 'sec/op') for name in formal_keys(case)), 'wrong formal confirmed failures')
        controls = {name: archive.read(f'benchmark-{name}-gate.txt').decode().strip()
                    for name in ('control', 'control-reversed')}
        require(all(report.startswith('performance gate passed:') for report in controls.values()), 'failed formal control')
    return {'artifact': meta['id'], 'digest': meta['digest'], 'cpu': case['cpu'], 'confirmed': confirmed, 'controls': controls,
            'unconfirmed': [line for line in gate.splitlines() if line.startswith('unconfirmed performance variation: ')]}


def verify_formal_raw(raw, case):
    groups = raw.decode().split('goos: ')
    require(not groups.pop(0).strip(), 'invalid formal raw sample header')
    package = 'pkg: github.com/light-speak/luxo/' + PACKAGE
    count = 0
    for group in groups:
        rows = group.splitlines()
        if package not in rows:
            continue
        count += 1
        require(rows[:3] == ['linux', 'goarch: amd64', package]
                and rows[3].rstrip(' \t') == 'cpu: ' + case['cpu'] and rows[-1] == 'PASS',
                'wrong formal raw environment')
        data = re.findall(r'^(Benchmark\S+-2)\s+[1-9]\d*\s+[0-9.]+ ns/op\s+[0-9.]+ B/op\s+[0-9.]+ allocs/op$',
                          '\n'.join(rows[4:-1]), re.M)
        require(len(data) == len(rows[4:-1]) and Counter(data) == Counter(case['formal']), 'wrong formal raw leaves')
    require(count == 10, 'wrong formal raw repeat count')


def extract_source(role, target):
    target.mkdir()
    with tarfile.open(fileobj=BytesIO(git('archive', SOURCE[role]['sha']))) as archive:
        members = archive.getmembers()
        require(all((member.isfile() or member.isdir()) and not Path(member.name).is_absolute()
                    and '..' not in Path(member.name).parts and Path(member.name).name != '.gitattributes'
                    for member in members), 'unexpected source archive member')
        archive.extractall(target, members=members, filter='data')
    (target / '.tmp').mkdir()
    call('sh', target / 'scripts/setup-modules.sh', target, cwd=target)


def build_tools(go, work, head, runtime):
    tools = work / 'tools'
    tools.mkdir()
    for name in ('benchplan', 'benchrun', 'benchgate'):
        call(go, 'build', '-p', '1', '-o', tools / name, './scripts/' + name, cwd=head)
    call(go, 'install', BENCHSTAT, cwd=head, env={**os.environ, 'GOBIN': str(tools)})
    profile = call(tools / 'benchrun', 'performance-profile')
    require(sha(profile) == PROFILE_SHA, 'wrong formal compiler profile')
    (OUT / 'compile-profile.txt').write_bytes(profile)
    save(OUT / 'tools.json', {p.name: runtime['digest'](p) for p in tools.iterdir()})
    return tools


def groups(case):
    return {'original': case['formal'], 'controls': case['controls']}


def make_plan(tools, directory, leaves):
    directory.mkdir()
    expected = directory / 'expected.json'
    rows = [{'Package': PACKAGE, 'Name': name} for name in sorted(leaves)]
    save(expected, {'Base': rows, 'Head': rows})
    targets, batch, selected = (directory / f for f in ('targets.tsv', 'batch.tsv', 'confirmation.json'))
    targets.write_text(''.join(f'{PACKAGE}\t{name}\n' for name in sorted(leaves)))
    call(tools / 'benchplan', '--confirmation-plan', expected, targets, batch, selected)
    call(tools / 'benchplan', '--verify-profile-batch', 'confirmation', selected, batch)
    require(batch.read_text() == f'{PACKAGE}\t{PROFILE}\t{selector(leaves)}\n', 'wrong confirmation filter')
    return selected


def inventories(case):
    if case['fixture'] == 'websocket_upgrade_bench_test.go':
        return [f'BenchmarkWebSocketUpgradeDetection/{kind}/{version}-2'
                for kind in ('http', 'h2c', 'lowercase', 'mixed', 'list') for version in ('before', 'current')]
    return case['formal'] + case['controls']


def trace_test_record(case, mode, role):
    fixture_sha, trace_sha = case['fixtureSHA256'], TRACE_HASH[role]
    if mode == 'attribution':
        if case['fixture'] == 'binary_payload_bench_test.go':
            trace_sha = TRACE_HASH['A']
        else:
            fixture_sha = case['projectedSHA256']
    return {case['fixture']: fixture_sha, TRACE_TEST: trace_sha}


def compilation_source(case, mode, role, source, common_trace):
    fixture = source / PACKAGE / case['fixture']
    trace = source / PACKAGE / TRACE_TEST
    original = {fixture: fixture.read_bytes(), trace: trace.read_bytes()}
    if mode == 'attribution':
        if case['fixture'] == 'binary_payload_bench_test.go':
            trace.write_bytes(common_trace)
        else:
            fixture.write_bytes(project_direct(case, original[fixture]))
    require({path.name: sha(path.read_bytes()) for path in original} == trace_test_record(case, mode, role),
            'wrong temporary fixture hashes')
    return original


def semantic_tests(case, role):
    names = list(case['tests'])
    if role == 'H':
        names.append('TestDebugTraceVersionUsesMatchingByteBudget')
    return '^(' + '|'.join(names) + ')$'


def compile_arm(runtime, go, tools, wrapper, work, role, source, mode_dir, case, mode, common_trace):
    output = mode_dir / role
    output.mkdir()
    target = work / f'binary-{mode}-{role}'
    paths = compilation_source(case, mode, role, source, common_trace)
    try:
        call(tools / 'benchrun', 'compile-performance-baseline' if role == 'A' else 'compile-performance',
             source, target, PACKAGE, PROFILE, env={**os.environ,
                 'PATH': str(wrapper.parent) + os.pathsep + os.environ['PATH'], 'LUXO_WITNESS_REAL_GO': go,
                 'LUXO_WITNESS_PROFILE_LOG': str(output)})
    finally:
        for path, original in paths.items():
            path.write_bytes(original)
    check_overlay((output / f'{STEM}.overlay.json').read_bytes())
    save(output / 'fixtures.json', trace_test_record(case, mode, role))
    binary = target / f'{STEM}.test'
    runtime['inspect_binary'](go, binary, output, case['hot'], work)
    (output / 'locations.json').write_text(json.dumps(symbol_locations((output / 'symbols.txt').read_bytes()), sort_keys=True))
    names = call(binary, '-test.list=.*', cwd=source / PACKAGE).splitlines()
    trace_test = b'TestDebugTraceVersionUsesMatchingByteBudget'
    require((trace_test in names) == (trace_test_record(case, mode, role)[TRACE_TEST] == TRACE_HASH['H'])
            and set(test.encode() for test in case['tests']) <= set(names), 'wrong compiled test inventory')
    discovered = runtime['sample'](binary, source, PACKAGE, selector(inventories(case)), '1x')
    runtime['inventory'](discovered, inventories(case), case['cpu'], PACKAGE, one_iteration=True)
    (output / 'inventory.raw').write_bytes(discovered)
    if mode == 'stock':
        raw = call(binary, '-test.run=' + semantic_tests(case, role), '-test.v', '-test.timeout=180s', cwd=source / PACKAGE)
        (output / 'semantic.txt').write_bytes(raw)
        check_semantic(raw, case, role)
    return binary


def check_semantic(raw, case, role):
    want = set(case['tests'])
    if role == 'H':
        want.add('TestDebugTraceVersionUsesMatchingByteBudget')
    passed = set(re.findall(r'^--- PASS: (\w+) \(', raw.decode(), re.M))
    require(passed == want, 'missing or failed stock semantic tests')


def check_overlay(raw):
    require(sha(raw) == OVERLAY_SHA, 'wrong original compile overlay')


def dependencies(raw):
    generated = b'github.com/light-speak/luxo/pkg/lux/api.test\t'
    return [line for line in raw.splitlines() if not line.startswith(generated)]


def symbol_locations(raw):
    rows = {}
    for line in raw.decode().splitlines():
        address, size, kind, name = line.split(maxsplit=3)
        start = int(address, 16)
        rows[name] = {'address': start, 'size': int(size), 'kind': kind, 'mod32': start % 32, 'mod64': start % 64}
    return rows


def run_mode(runtime, go, tools, wrapper, work, arms, case, mode, common_trace):
    mode_dir = OUT / mode
    mode_dir.mkdir()
    binaries = {role: compile_arm(runtime, go, tools, wrapper, work, role, source, mode_dir, case, mode, common_trace)
                for role, source in arms.items()}
    require(dependencies((mode_dir / 'A' / f'{STEM}.dependencies.tsv').read_bytes()) ==
            dependencies((mode_dir / 'H' / f'{STEM}.dependencies.tsv').read_bytes()), 'timed dependency closure changed')
    results = {}
    for group, leaves in groups(case).items():
        directory = mode_dir / group
        expected = make_plan(tools, directory, leaves)
        count = runtime['measure'](arms, binaries, PACKAGE, selector(leaves), leaves, directory)
        codes = runtime['gate'](tools, expected, arms['H'], directory, PACKAGE, leaves)
        results[group] = {'processes': count, 'codes': codes}
    return results


def mode_order(slot):
    return MODES if slot % 2 else MODES[::-1]


def bind(scope):
    return {'source': SOURCE, 'formalRun': FORMAL_RUN, 'formalAttempt': FORMAL_ATTEMPT, 'case': CASES[scope],
            'profile': PROFILE, 'compileProfileSHA256': PROFILE_SHA, 'harness': HARNESS}


def execute(runtime, harness, row):
    case = CASES[row['scope']]
    runtime['CONFIG'] = {**runtime['CONFIG'], 'cpu': row['cpu'], 'A': {'commit': SOURCE['A']['sha']}}
    go = shutil.which('go')
    require(go and not os.environ.get('GOMAXPROCS'), 'wrong Go launcher')
    values = json.loads(call(go, 'env', '-json', *GO_ENV))
    require(values == GO_ENV, 'wrong Go/CGO environment')
    check_source(ROOT)
    compiler = call(values['CC'], '--version').decode().strip()
    image = os.environ['ImageVersion']
    require(compiler and image, 'missing hosted compiler or image binding')
    save(OUT / 'binding.json', {**bind(row['scope']), 'goEnv': values, 'image': image, 'cc': compiler,
                               'goSHA256': runtime['digest'](Path(go))})
    (OUT / 'lscpu.json').write_bytes(call('lscpu', '--json'))
    order = mode_order(row['slot'])
    with TemporaryDirectory(prefix=NAME + '-', dir=OUT.parent) as work_name:
        work = Path(work_name)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        arms = {role: work / role for role in SOURCE}
        for role, source in arms.items():
            extract_source(role, source)
        require((arms['A'] / 'go.work').read_bytes() == (arms['H'] / 'go.work').read_bytes(), 'Go workspace changed')
        tools = build_tools(go, work, arms['H'], runtime)
        wrapper = work / 'wrapper/go'
        wrapper.parent.mkdir()
        shutil.copyfile(harness / 'go-capture.py', wrapper)
        wrapper.chmod(0o700)
        common_trace = (arms['A'] / PACKAGE / TRACE_TEST).read_bytes()
        results = {mode: run_mode(runtime, go, tools, wrapper, work, arms, case, mode, common_trace) for mode in order}
        require(boot() == row['boot'], 'host changed during sampling')
    save(OUT / 'result.json', {'route': row, 'privateWorkRemoved': True, 'modeOrder': order, 'modes': results})


def verify_route(row, event, slot):
    require(set(row) == {'diagnostic', 'run', 'attempt', 'slot', 'cpu', 'scope', 'boot'}
            and all(row[name] == value for name, value in event.items()) and row['slot'] == slot
            and row['scope'] == scope_for_cpu(row['cpu']) and row['cpu'] == row['cpu'].strip(' \t')
            and re.fullmatch(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', row['boot']), 'wrong archived native route')


def verify_counts(runtime, read, case, group, result):
    leaves = groups(case)[group]
    codes = result['codes']
    require(result['processes'] == 120 and codes.keys() == runtime['CONTROLS'] | {'AH-1.forward'}
            and all(type(code) is int and code in (0, 1) for code in codes.values()), 'incomplete paired gate result')
    order = ['process\tblock\tpair\tcomparison\tside\tarm']
    for block, pair, comparison, sides in runtime['schedule']():
        for side in sides:
            order.append('\t'.join(map(str, (len(order), block, pair, comparison, ('left', 'right')[side], comparison[side]))))
    require(read(group + '/order.tsv').decode().splitlines() == order
            and read(group + '/batch.tsv').decode() == f'{PACKAGE}\t{PROFILE}\t{selector(leaves)}\n', 'wrong sampling order or filter')
    for comparison in runtime['PAIRS']:
        for block in (1, 2):
            for side in ('left', 'right'):
                runtime['inventory'](read(f'{group}/{comparison}-{block}.{side}.raw'), leaves, case['cpu'], PACKAGE, repeats=10)
    for gate, code in codes.items():
        report = read(f'{group}/{gate}.gate.txt').decode()
        require(report.startswith('performance gate passed:') if code == 0 else runtime['rejected_gate'](report, gate.split('-')[0]),
                'archived gate status disagrees with official evaluator output')
    report = read(group + '/AH-1.forward.gate.txt').decode()
    confirmed = re.findall(r'^confirmed performance regression: (\S+) (\S+) ', report, re.M)
    known = formal_keys({'formal': leaves})
    require(all(name in known and unit in ('sec/op', 'B/op', 'allocs/op') for name, unit in confirmed)
            and len(set(confirmed)) == len(confirmed), 'wrong archived confirmation scope')
    controls_pass = all(codes[key] == 0 for key in runtime['CONTROLS'])
    return {'codes': codes, 'confirmed': confirmed, 'controlsPass': controls_pass}


def verify_elf(runtime, read, case, mode):
    sections = {}
    for role in SOURCE:
        check_overlay(read(f'{role}/{STEM}.overlay.json'))
        require(json.loads(read(f'{role}/fixtures.json')) == trace_test_record(case, mode, role), 'wrong archived fixture')
        runtime['inventory'](read(f'{role}/inventory.raw'), inventories(case), case['cpu'], PACKAGE, one_iteration=True)
        if mode == 'stock':
            check_semantic(read(f'{role}/semantic.txt'), case, role)
        info = read(f'{role}/buildinfo.txt')
        require(info.splitlines()[0].endswith(b': go1.27.1') and all(field in info for field in
                (b'\tbuild\tGOOS=linux\n', b'\tbuild\tGOARCH=amd64\n', b'\tbuild\tGOAMD64=v1\n', b'\tbuild\tCGO_ENABLED=1\n')),
                'wrong linked compiler')
        disassembly, symbols = read(f'{role}/hot.txt'), read(f'{role}/symbols.txt')
        require(all(name.encode() in disassembly and name.encode() in symbols for name in case['symbols'])
                and re.search(rb'\]\s+\.text\s+PROGBITS\s+', read(f'{role}/sections.txt'))
                and re.search(rb'\]\s+\.rodata\s+PROGBITS\s+', read(f'{role}/sections.txt')), 'required ELF capture is incomplete')
        require(json.loads(read(f'{role}/locations.json')) == symbol_locations(symbols), 'inconsistent ELF addresses')
        data = json.loads(read(f'{role}/elf.json'))
        require(data.keys() == {'fileSHA256', 'text', 'rodata'}
                and all(re.fullmatch(r'[0-9a-f]{64}', digest) for digest in data.values()), 'invalid ELF hash record')
        sections[role] = data
    require(dependencies(read(f'A/{STEM}.dependencies.tsv')) == dependencies(read(f'H/{STEM}.dependencies.tsv')),
            'archived dependency closure differs')
    return sections


def verify_sample(archive, row, runtime):
    case = CASES[row['scope']]
    data = json.loads(archive.read('binding.json'))
    require(all(data[key] == value for key, value in bind(row['scope']).items()) and data['goEnv'] == GO_ENV and data['cc']
            and data['image'] and re.fullmatch(r'[0-9a-f]{64}', data['goSHA256']), 'native inputs differ')
    require(sha(archive.read('compile-profile.txt')) == PROFILE_SHA, 'native compiler profile differs')
    result = json.loads(archive.read('result.json'))
    require(result['route'] == row and result['privateWorkRemoved'] is True
            and tuple(result['modeOrder']) == mode_order(row['slot']) and result['modes'].keys() == set(MODES)
            and not any(name.endswith(('.test', '.elf', '.exe')) for name in archive.namelist()), 'incomplete native result')
    modes = {}
    for mode in MODES:
        def read(name):
            return archive.read(f'{mode}/{name}')

        results = result['modes'][mode]
        require(results.keys() == groups(case).keys(), 'incomplete scope evidence')
        modes[mode] = {'elf': verify_elf(runtime, read, case, mode),
                       'groups': {group: verify_counts(runtime, read, case, group, data) for group, data in results.items()}}
    return modes


def get_artifact(meta):
    return call('gh', 'api', f"repos/{REPO}/actions/artifacts/{meta['id']}/zip")


def official(scope):
    meta = json.loads(call('gh', 'api', f"repos/{REPO}/actions/artifacts/{CASES[scope]['artifact']}"))
    return verify_formal(scope, meta, get_artifact(meta))


def summarize(runtime):
    event = activation()
    run_id, attempt = event['run'], event['attempt']
    artifacts = json.loads(call('gh', 'api', f'repos/{REPO}/actions/runs/{run_id}/artifacts?per_page=100'))['artifacts']
    entries = []
    formal = {}
    errors = []
    for scope in CASES:
        try:
            formal[scope] = official(scope)
        except (BadZipFile, KeyError, ValueError, OSError, RuntimeError, subprocess.SubprocessError) as error:
            errors.append({'official': scope, 'error': str(error)})
    for slot in SLOTS:
        try:
            name = f'{NAME}-{run_id}-{attempt}-{slot}'
            matches = [meta for meta in artifacts if not meta['expired'] and meta['name'] == name]
            require(len(matches) == 1, 'missing or repeated native artifact')
            meta, = matches
            with verify_zip(meta, get_artifact(meta), run_id, event['diagnostic']) as archive:
                row = json.loads(archive.read('route.json'))
                verify_route(row, event, slot)
                entry = {'route': row, 'artifact': meta['id'], 'digest': meta['digest']}
                entries.append(entry)
                if row['scope'] is None:
                    require(archive.namelist() == ['route.json'], 'unmatched runner entered timed path')
                elif 'result.json' not in archive.namelist():
                    entry['failure'] = json.loads(archive.read('failure.json')) if 'failure.json' in archive.namelist() \
                        else {'error': 'matched runner ended before producing a result'}
                    errors.append({'slot': slot, 'error': entry['failure']['error']})
                else:
                    entry['modes'] = verify_sample(archive, row, runtime)
        except (BadZipFile, KeyError, ValueError, OSError, RuntimeError, subprocess.SubprocessError) as error:
            errors.append({'slot': slot, 'error': str(error)})
    if len({entry['route']['boot'] for entry in entries}) != len(entries):
        errors.append({'error': 'reused hosted runner boot ID'})
    missing = sorted(set(CASES) - {entry['route']['scope'] for entry in entries if 'modes' in entry})
    failures = {}
    for entry in entries:
        for mode, evidence in entry.get('modes', {}).items():
            for group, details in evidence['groups'].items():
                bad = {name: code for name, code in details['codes'].items() if code}
                if bad:
                    failures.setdefault(entry['route']['slot'], {})[f'{mode}/{group}'] = bad
    save(ROOT / '.tmp' / f'{NAME}-summary.json',
         {'event': event, 'source': SOURCE, 'formal': formal, 'slots': entries, 'missingScope': missing,
          'errors': errors, 'failedGates': failures})
    require(not errors and not missing and not failures, 'missing source evidence, unavailable CPU, failed control, or measured regression')


def offline(args):
    require(len(args) == 9, 'offline verification requires repo, then four ordered metadata and ZIP pairs')
    check_source(Path(args[0]).resolve())
    reports = {}
    for index, scope in enumerate(CASES):
        meta, archive = map(Path, args[1 + 2 * index:3 + 2 * index])
        reports[scope] = verify_formal(scope, json.loads(meta.read_bytes()), archive.read_bytes())
    print(json.dumps(reports, indent=2, sort_keys=True))


def main():
    args = sys.argv[1:]
    if args[:1] == ['--verify-official']:
        offline(args[1:])
        return
    if args == ['--probe']:
        row = route()
        OUT.mkdir(parents=True)
        save(OUT / 'route.json', row)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as stream:
            print(f"matched={str(row['scope'] is not None).lower()}", file=stream)
        return
    runtime, harness = load_harness()
    if args == ['--summarize']:
        summarize(runtime)
        return
    require(not args, 'unknown diagnostic command')
    try:
        row = route()
        require(row['scope'] is not None and json.loads((OUT / 'route.json').read_bytes()) == row, 'changed route')
        execute(runtime, harness, row)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as error:
        save(OUT / 'failure.json', {'error': str(error), 'kind': type(error).__name__})
        if isinstance(error, subprocess.CalledProcessError) and error.output:
            (OUT / 'failed-command.stdout').write_bytes(error.output)
        raise


if __name__ == '__main__':
    main()
