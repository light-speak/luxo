"""Measure the exact PR 205 Decimal candidate using the original EPYC paired protocol."""
from hashlib import sha256
from io import BytesIO
from pathlib import Path
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile
import gzip
import json
import os
import re
import runpy
import shutil
import subprocess
import sys

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr205-decimal-go1274'
REF = f'refs/heads/diagnostics/{NAME}'
REPO = 'light-speak/luxo'
API = f'repos/{REPO}/actions'
WORK = ROOT / '.tmp' / NAME
OUT = WORK / 'evidence'
QUALITY = WORK / 'quality'
CPU = 'AMD EPYC 7763 64-Core Processor'
PACKAGE = 'pkg/lux/api'
GO = 'go1.27.4'
PAIRS = ('AA', 'HH', 'CC', 'AH', 'AC', 'HC')
SLOTS = range(1, 9)
PREVIOUS_DIAGNOSTIC = '9a10d3fe1a144ed04a8b88982b875ab101e23221'
SPEC = json.loads((HERE / 'manifest.json').read_bytes())
FILES = {f'.github/workflows/diagnose-{NAME}.yml', *(f'scripts/diagnose-{NAME}/{name}' for name in
         ('run.py', 'manifest.json', 'stock.patch.gz', 'decimal.patch.gz', 'binary_decimal_probe_test.go.txt'))}
REVISION_FILES = {f'.github/workflows/diagnose-{NAME}.yml', *(f'scripts/diagnose-{NAME}/{name}' for name in
                  ('run.py', 'manifest.json', 'decimal.patch.gz'))}
ERRORS = (BadZipFile, KeyError, ValueError, OSError, RuntimeError, subprocess.SubprocessError)


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def digest(raw):
    return sha256(raw).hexdigest()


def run(*args, cwd=ROOT, env=None, data=None):
    return subprocess.check_output(args, cwd=cwd, env=env, input=data)


def git(*args, cwd=ROOT, env=None, data=None):
    return run('git', '--no-replace-objects', *args, cwd=cwd, env=env, data=data).decode().strip()


def write(path, data):
    with path.open('x') as stream:
        json.dump(data, stream, sort_keys=True, indent=2)
        stream.write('\n')


def event():
    head = git('rev-parse', 'HEAD')
    names = ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'RUNNER_ENVIRONMENT')
    need(tuple(os.environ[key] for key in names) == (head, REPO, 'push', REF, 'github-hosted'),
         'unexpected diagnostic provenance')
    base = SPEC['sources']['A']
    need(git('show', '-s', '--format=%P', head) == PREVIOUS_DIAGNOSTIC
         and git('show', '-s', '--format=%P', PREVIOUS_DIAGNOSTIC) == base['revision']
         and git('rev-parse', base['revision'] + '^{tree}') == base['tree']
         and git('rev-parse', base['revision'] + ':scripts/benchgate') == SPEC['gateTree'],
         'wrong diagnostic parent, source tree or original evaluator')
    need(set(git('diff', '--no-renames', '--name-status', base['revision'], head).splitlines())
         == {'A\t' + path for path in FILES}
         and set(git('diff', '--no-renames', '--name-status', PREVIOUS_DIAGNOSTIC, head).splitlines())
         == {'M\t' + path for path in REVISION_FILES}
         and all((ROOT / path).read_bytes() == run('git', 'show', f'{head}:{path}') for path in FILES),
         'unexpected diagnostic changes')
    return {'head': head, 'run': os.environ['GITHUB_RUN_ID'], 'attempt': os.environ['GITHUB_RUN_ATTEMPT']}


def boot():
    return Path('/proc/sys/kernel/random/boot_id').read_text().strip()


def route():
    models = {line.split(':', 1)[1].strip() for line in Path('/proc/cpuinfo').read_text().splitlines()
              if line.startswith('model name')}
    slot = int(os.environ['SLOT'])
    need(len(models) == 1 and slot in SLOTS, 'bad runner identity')
    cpu = models.pop()
    matched = cpu == CPU
    if matched:
        need(run('uname', '-sm').strip() == b'Linux x86_64'
             and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines()
             and run('getconf', '_NPROCESSORS_ONLN').strip() == b'4', 'runner differs from original platform')
    return {**event(), 'slot': slot, 'cpu': cpu, 'matched': matched, 'bootID': boot()}


def load_legacy(file, entry):
    original = SPEC['legacy']
    checkout = WORK / 'legacy'
    folder = checkout / original['path']
    need(git('rev-parse', 'HEAD', cwd=checkout) == original['commit']
         and all(digest((folder / name).read_bytes()) == checksum for name, checksum in original['files'].items()),
         'earlier Decimal witness or sampling engine changed')
    return runpy.run_path(str(folder / file))[entry].__globals__


def engine():
    base = load_legacy('run.py', 'execute')
    base.update(ROOT=ROOT, WORK=WORK, OUT=OUT, SOURCE=SPEC['sources'], PAIRS=PAIRS,
                ROUTES={'epyc7763': CPU}, run=run, git=git,
                MANIFEST={**base['MANIFEST'], 'compileProfileSHA256': SPEC['compileProfileSHA256']})
    return base


def replay(work):
    env = {**os.environ, 'GIT_INDEX_FILE': str(work / 'product.index')}
    last = SPEC['sources']['A']['revision']
    git('read-tree', last, env=env)
    for role, name in [('H', 'stock'), ('C', 'decimal')]:
        payload = gzip.decompress((HERE / (name + '.patch.gz')).read_bytes())
        patch = SPEC['patches'][name]
        need(digest(payload) == patch['sha256'], 'wrong product patch')
        git('apply', '--cached', '--whitespace=error-all', '-', env=env, data=payload)
        git('diff', '--cached', '--check', last, env=env)
        now = git('write-tree', env=env)
        need(now == SPEC['sources'][role]['tree']
             and git('diff', '--cached', '--name-only', last, env=env).splitlines() == patch['paths'],
             'wrong computed timing tree')
        last = now
    for arm in SPEC['sources'].values():
        revision = arm['revision']
        need(git('rev-parse', revision + '^{tree}') == arm['tree']
             and all(git('rev-parse', f'{revision}:{path}') == blob for path, blob in SPEC['fixtures'].items()),
             'wrong benchmark, compiler or wire fixture blob')
    return SPEC['sources']


def verify_quality(read, binding):
    need(json.loads(read('status.json')) == {'event': binding, 'candidate': SPEC['sources']['C'], 'go': GO},
         'candidate quality source differs')
    rows = [json.loads(line) for line in read('race.jsonl').splitlines() if line.startswith(b'{')]
    wanted = {None, *SPEC['tests']}
    got = {row.get('Test') for row in rows
           if row.get('Action') == 'pass' and row.get('Package') == f'github.com/{REPO}/{PACKAGE}'}
    need(wanted <= got and not any(row.get('Action') == 'fail' for row in rows), 'Decimal race tests incomplete')
    read('vet.txt')
    return SPEC['tests']


def quality():
    binding = event()
    QUALITY.mkdir(parents=True)
    base = engine()
    need(run('go', 'env', 'GOVERSION', 'CGO_ENABLED').splitlines() == [GO.encode(), b'1'], 'wrong Go or cgo')
    with TemporaryDirectory(prefix='quality-', dir=WORK) as name:
        work = Path(name)
        replay(work)
        source = base['materialize'](work)['C']
        env = {**os.environ, 'GOWORK': str(source / 'go.work'), 'TMPDIR': name, 'GOTMPDIR': name}
        selector = '^(' + '|'.join(SPEC['tests']) + ')$'
        with (QUALITY / 'race.jsonl').open('xb') as log:
            subprocess.run(['go', 'test', '-race', '-json', '-count=1', '-timeout=5m',
                            '-run', selector, './' + PACKAGE], cwd=source, env=env, stdout=log,
                           stderr=subprocess.STDOUT, check=True)
        (QUALITY / 'vet.txt').write_bytes(run('go', 'vet', './' + PACKAGE, cwd=source, env=env))
        need(not run('gofmt', '-s', '-l', *SPEC['patches']['decimal']['paths'], cwd=source, env=env),
             'candidate files need formatting')
    write(QUALITY / 'status.json', {'event': binding, 'candidate': SPEC['sources']['C'], 'go': GO})
    verify_quality(lambda name: (QUALITY / name).read_bytes(), binding)


def scope(name):
    return SPEC['scopes'][name]


def valid_dependencies(read, base, case):
    name = base['stem'](case)
    builds = {role: read(f'{role}/buildinfo.txt').decode().splitlines() for role in SPEC['sources']}
    modules = {role: [line for line in rows if line.startswith(('\tdep\t', '\t=>\t'))]
               for role, rows in builds.items()}
    need(bool(modules['H']) and modules['H'] == modules['C'], 'candidate changed linked dependency versions')
    for role in SPEC['sources']:
        deps = read(f'{role}/{name}.dependencies.tsv')
        overlay = json.loads(read(f'{role}/{name}.overlay.json'))
        probe = SPEC['syntaxFixture']['name'].encode()
        files = (path for row in deps.splitlines() for path in row.rsplit(b'\t', 1)[-1].split(b','))
        listed = any(path.rsplit(b'/', 1)[-1] == probe for path in files)
        need(listed == (case['id'] == 'syntax'), 'supplemental fixture contaminated the original binary or was dropped')
        need(f'{PACKAGE}/{probe.decode()}' not in overlay, 'supplemental fixture unexpectedly overlaid')
        need(all(b'readBinaryDecimalArray' in read(f'{role}/{name}') for name in ('symbols.txt', 'hot.txt')),
             'linked Decimal reader is missing')
    return modules


def native():
    binding = route()
    need(binding['matched'] and json.loads((OUT / 'route.json').read_bytes()) == binding, 'wrong native route')
    base = engine()
    go = shutil.which('go')
    wanted = base['TOOLS'] | base['C_FLAGS']
    need(go and not os.environ.get('GOMAXPROCS'), 'missing original Go settings')
    settings = json.loads(run(go, 'env', '-json', *wanted, 'GOGCCFLAGS'))
    need(all(settings.get(name) == value for name, value in wanted.items()), 'native compiler inputs differ')
    write(OUT / 'compiler.json', {'env': settings, 'goSHA256': digest(Path(go).read_bytes()),
                                  'ccVersion': run(settings['CC'], '--version').decode(), 'image': os.environ['ImageVersion']})
    write(OUT / 'binding.json', SPEC)
    (OUT / 'lscpu.json').write_bytes(run('lscpu', '--json'))
    with TemporaryDirectory(prefix='native-', dir=WORK) as name:
        work = Path(name)
        os.environ.update(TMPDIR=name, GOTMPDIR=name)
        replay(work)
        gate, runtime = base['harness'](CPU)
        arms = base['materialize'](work)
        need((arms['H'] / 'go.work').read_bytes() == (arms['C'] / 'go.work').read_bytes(),
             'candidate changed Go module workspace')
        tools = gate['setup_tools'](go, arms['C'], work, OUT)
        reports = {'stock': measure(base, gate, runtime, tools, go, work, arms, scope('stock'))}
        supplement = work / 'syntax-source'
        supplement.mkdir()
        syntax = base['materialize'](supplement)
        fixture = SPEC['syntaxFixture']
        payload = (HERE / (fixture['name'] + '.txt')).read_bytes()
        need(digest(payload) == fixture['sha256'], 'supplemental fixture changed')
        for source in syntax.values():
            path = source / PACKAGE / fixture['name']
            with path.open('xb') as stream:
                stream.write(payload)
        reports['syntax'] = measure(base, gate, runtime, tools, go, work, syntax, scope('syntax'))
    need(route() == binding, 'physical runner changed during sampling')
    write(OUT / 'result.json', {'route': binding, 'scopes': reports, 'workRemoved': True})


def measure(base, gate, runtime, tools, go, work, arms, current):
    target = OUT / current['id']
    target.mkdir()
    expected, selector = gate['expected'](tools, target, current | {'timed': current['leaves']})
    case = current | {'selector': selector}
    binaries = base['compile_case'](gate, runtime, tools, go, work, arms, case, target)
    read = lambda name: (target / name).read_bytes()
    linkage = base['verify_compilation'](read, case)
    modules = valid_dependencies(read, base, case)
    write(target / 'modules.json', modules)
    base['sample'](runtime, binaries, arms, case, target)
    need({role: digest(path.read_bytes()) for role, path in binaries.items()} ==
         {role: data['elf']['fileSHA256'] for role, data in linkage.items()}, 'timed binary changed')
    result = {'linkage': linkage, 'pairs': {pair: base['comparison'](
              gate, runtime, arms, tools, expected, case, target, pair) for pair in PAIRS[3:]}}
    write(target / 'comparison.json', result)
    return result


def verified_prior():
    old = load_legacy('binary-float.py', 'original')
    prior_scope, old_case, _, _ = old['load_scope']('205')
    need(SPEC['scopes']['stock']['leaves'] == old_case['leaves'], 'original measured leaf inventory differs')
    original = old['original'](prior_scope)
    expected = SPEC['previousWitness']
    endpoint = f"{API}/artifacts/{expected['artifact']}"
    meta = json.loads(run('gh', 'api', endpoint))
    raw = run('gh', 'api', endpoint + '/zip')
    with archive_zip(meta, raw, expected['event']) as archive:
        need(archive.namelist() == ['summary.json'] and meta['digest'] == expected['digest'],
             'earlier raw failure summary changed')
        receipt = json.loads(archive.read('summary.json'))
    need(receipt['event'] == expected['event'] and receipt['formalGateWaived'] is False
         and receipt['uniqueBoots'] and not receipt['artifactErrors']
         and receipt['scopes']['205']['valid'] and receipt['scopes']['205']['floatQualified']
         and not receipt['scopes']['205']['allMeasuredQualified'], 'archived qualification or failures differ')
    return {'originalStrict': original, 'previousNative': expected, 'earlierStockScope': receipt['scopes']['205']}


def archive_zip(meta, raw, binding):
    identity = meta['workflow_run']
    need((identity['id'], identity['repository_id'], identity['head_repository_id'], identity['head_sha'])
         == (int(binding['run']), 1199679598, 1199679598, binding['head'])
         and meta['expired'] is False and len(raw) == meta['size_in_bytes']
         and meta['digest'] == 'sha256:' + digest(raw), 'wrong authenticated artifact')
    archive = ZipFile(BytesIO(raw))
    need(archive.testzip() is None and len(set(archive.namelist())) == len(archive.namelist())
         and not any(name.endswith(('.test', '.elf', '.exe')) for name in archive.namelist()), 'damaged artifact')
    return archive


def verify_native(base, gate, runtime, archive, binding):
    need(json.loads(archive.read('binding.json')) == SPEC
         and digest(archive.read('compile-profile.txt')) == SPEC['compileProfileSHA256'], 'wrong archived source')
    compiler = json.loads(archive.read('compiler.json'))
    need(compiler['image'] and compiler['ccVersion'] and re.fullmatch('[0-9a-f]{64}', compiler['goSHA256'])
         and all(compiler['env'].get(name) == value for name, value in (base['TOOLS'] | base['C_FLAGS']).items()),
         'wrong archived compiler')
    result = json.loads(archive.read('result.json'))
    need(result['route'] == binding and result['workRemoved'] is True
         and result['scopes'].keys() == SPEC['scopes'].keys(), 'incomplete archived scope')
    report = {}
    for name, case in SPEC['scopes'].items():
        evidence = base['verify_scope'](archive, case, result['scopes'][name], gate, runtime,
                                        compare_module_sections=False)
        read = lambda key: archive.read(f'{name}/{key}')
        need(json.loads(read('modules.json')) == valid_dependencies(read, base, case), 'wrong linked modules')
        report[name] = classify(case, evidence)
    return report


def classify(case, evidence):
    focus = {f"github.com/{REPO}/{PACKAGE}/{name.removeprefix('Benchmark')}" for name in case['focus']}
    confirmed = {pair: evidence['confirmed'].get(pair, []) for pair in ('AC', 'HC')}
    targeted = {pair: [row for row in rows if row[0] in focus] for pair, rows in confirmed.items()}
    valid = not evidence['controlFailures']
    return {'valid': valid, 'focusedPassed': valid and not any(targeted.values()),
            'allMeasuredPassed': valid and not any(confirmed.values()), 'targetedConfirmed': targeted,
            'allCandidateConfirmed': confirmed, 'raw': evidence}


def summarize():
    binding = event()
    base = engine()
    gate, runtime = base['harness'](CPU)
    run_id, attempt = binding['run'], binding['attempt']
    artifacts = json.loads(run('gh', 'api', f'{API}/runs/{run_id}/artifacts?per_page=100'))['artifacts']

    def receive(name):
        items = [item for item in artifacts if item['name'] == name and not item['expired']]
        need(len(items) == 1, 'missing or duplicated artifact ' + name)
        item, = items
        endpoint = f"{API}/artifacts/{item['id']}/zip"
        return item, archive_zip(item, run('gh', 'api', endpoint), binding)

    errors, prior, quality_proof, slots = [], {}, {}, []
    try:
        prior = verified_prior()
    except ERRORS as error:
        errors.append({'previousRun': str(error)})
    try:
        item, quality_archive = receive(f'{NAME}-quality-{run_id}-{attempt}')
        with quality_archive:
            quality_proof = {'artifact': item['id'], 'tests': verify_quality(quality_archive.read, binding)}
        need(os.environ['CORRECTNESS_JOB_RESULT'] == 'success', 'independent race or vet failed')
    except ERRORS as error:
        errors.append({'quality': str(error)})
    for slot in SLOTS:
        try:
            item, archive = receive(f'{NAME}-{run_id}-{attempt}-slot-{slot}')
            with archive:
                row = json.loads(archive.read('route.json'))
                need(all(row[key] == value for key, value in binding.items()) and row['slot'] == slot
                     and row['matched'] is (row['cpu'] == CPU)
                     and re.fullmatch(r'[0-9a-f-]{36}', row['bootID']), 'wrong native route')
                entry = {'route': row, 'id': item['id'], 'digest': item['digest']}
                slots.append(entry)
                if row['matched']:
                    if 'failure.json' in archive.namelist():
                        raise RuntimeError(json.loads(archive.read('failure.json'))['error'])
                    entry['scopes'] = verify_native(base, gate, runtime, archive, row)
                else:
                    need(archive.namelist() == ['route.json'], 'unmatched hardware entered timing')
        except ERRORS as error:
            errors.append({'slot': slot, 'error': str(error)})
    unique = len({item['route']['bootID'] for item in slots}) == len(slots)
    matches = [item['scopes'] for item in slots if 'scopes' in item]
    reports = {name: {'focusedPassed': unique and bool(matches) and all(m[name]['focusedPassed'] for m in matches),
                      'allMeasuredPassed': unique and bool(matches) and all(m[name]['allMeasuredPassed'] for m in matches)}
               for name in SPEC['scopes']}
    write(WORK / 'summary.json', {'event': binding, 'prior': prior, 'quality': quality_proof,
          'validMatchedSlots': len(matches), 'uniqueBoots': unique, 'errors': errors, 'scopeResults': reports,
          'slots': slots, 'formalGateWaived': False, 'binding': SPEC})
    need(not errors and all(report['allMeasuredPassed'] for report in reports.values()),
         'native evidence is incomplete or a candidate, neighbor, supplemental or control gate failed')


def main():
    flags = sys.argv[1:]
    if flags == ['--probe']:
        OUT.mkdir(parents=True)
        binding = route()
        write(OUT / 'route.json', binding)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as stream:
            print(f"matched={str(binding['matched']).lower()}", file=stream)
    elif flags == ['--correctness']:
        quality()
    elif flags == ['--summarize']:
        summarize()
    else:
        need(not flags, 'unknown diagnostic action')
        try:
            native()
        except ERRORS as error:
            write(OUT / 'failure.json', {'error': str(error), 'kind': type(error).__name__})
            if isinstance(error, subprocess.CalledProcessError) and error.output:
                (OUT / 'failed-command.stdout').write_bytes(error.output)
            raise


if __name__ == '__main__':
    main()
