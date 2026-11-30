"""Qualify the combined Decimal and Origin product on the original EPYC runner."""
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
import gzip
import json
import os
import re
import runpy
import shutil
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr205-decimal-network-main83-go1274'
WORK = ROOT / '.tmp' / NAME
OUT = WORK / 'evidence'
QUALITY = WORK / 'quality'
REPO = 'light-speak/luxo'
REF = 'refs/heads/diagnostics/pr205-decimal-network-main6856-go1274'
GO = 'go1.27.4'
SPEC = json.loads((HERE / 'manifest.json').read_bytes())
SUPPLEMENTS = SPEC['supplementalFixtures']
FILES = {f'.github/workflows/diagnose-{NAME}.yml', *(f'scripts/diagnose-{NAME}/{name}' for name in
         ('run.py', 'manifest.json', 'stock.patch.gz', 'combined.patch.gz',
          *(item['name'] + '.txt' for item in SUPPLEMENTS.values())))}


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def digest(raw):
    return sha256(raw).hexdigest()


def run(*args, cwd=ROOT, env=None, data=None):
    return subprocess.check_output(args, cwd=cwd, env=env, input=data)


def git(*args, cwd=ROOT, env=None, data=None):
    return run('git', '--no-replace-objects', *args, cwd=cwd, env=env, data=data).decode().strip()


def event():
    head = git('rev-parse', 'HEAD')
    names = ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'RUNNER_ENVIRONMENT')
    need(tuple(os.environ[key] for key in names) == (head, REPO, 'push', REF, 'github-hosted'),
         'unexpected diagnostic provenance')
    base = SPEC['sources']['A']
    parent = SPEC['diagnosticParent']
    predecessor = SPEC['diagnosticPredecessor']
    need(git('show', '-s', '--format=%P', head) == parent['revision']
         and git('rev-parse', parent['revision'] + '^{tree}') == parent['tree']
         and git('show', '-s', '--format=%P', parent['revision']) == predecessor['revision']
         and git('rev-parse', predecessor['revision'] + '^{tree}') == predecessor['tree']
         and git('show', '-s', '--format=%P', predecessor['revision']) == base['revision']
         and git('rev-parse', base['revision'] + '^{tree}') == base['tree']
         and git('rev-parse', base['revision'] + ':scripts/benchgate') == SPEC['gateTree'],
         'wrong diagnostic parent, source tree or original evaluator')
    updates = {f'.github/workflows/diagnose-{NAME}.yml', *(f'scripts/diagnose-{NAME}/{path}' for path in
               ('run.py', 'manifest.json', 'combined.patch.gz'))}
    need(set(git('diff', '--no-renames', '--name-status', parent['revision'], head).splitlines())
         == {'M\t' + path for path in updates}
         and set(git('diff', '--no-renames', '--name-status', base['revision'], head).splitlines())
         == {'A\t' + path for path in FILES}
         and all((ROOT / path).read_bytes() == run('git', 'show', f'{head}:{path}') for path in FILES),
         'unexpected diagnostic changes')
    return {'head': head, 'run': os.environ['GITHUB_RUN_ID'], 'attempt': os.environ['GITHUB_RUN_ATTEMPT']}


def replay(work):
    env = {**os.environ, 'GIT_INDEX_FILE': str(work / 'product.index')}
    last = SPEC['sources']['A']['revision']
    git('read-tree', last, env=env)
    for role, name in [('H', 'stock'), ('C', 'combined')]:
        file = SPEC['patches'][name]
        patch = gzip.decompress((HERE / (name + '.patch.gz')).read_bytes())
        need(digest(patch) == file['sha256'], 'wrong source patch')
        git('apply', '--cached', '--whitespace=error-all', '-', env=env, data=patch)
        git('diff', '--cached', '--check', last, env=env)
        current = git('write-tree', env=env)
        need(current == SPEC['sources'][role]['tree']
             and git('diff', '--cached', '--name-only', last, env=env).splitlines() == file['paths'],
             'wrong computed combined product tree')
        last = current
    for arm in SPEC['sources'].values():
        revision = arm['revision']
        need(git('rev-parse', revision + '^{tree}') == arm['tree']
             and all(git('rev-parse', f'{revision}:{path}') == blob for path, blob in SPEC['fixtures'].items()),
             'stock fixture or tool changed')
    return SPEC['sources']


def materialize_tools(base, work):
    # Keep the exact compiler tools used by the accepted control protocol. The
    # current main adds a new HTTP/2 fingerprint outside these four profiles.
    tooling = SPEC['compilerToolSource']
    need(git('rev-parse', tooling['base'] + '^{tree}') == tooling['baseTree'],
         'wrong compiler-tool baseline')
    env = {**os.environ, 'GIT_INDEX_FILE': str(work / 'compiler-tools.index')}
    payload = gzip.decompress((HERE / 'stock.patch.gz').read_bytes())
    need(digest(payload) == SPEC['patches']['stock']['sha256'], 'wrong compiler-tool source patch')
    git('read-tree', tooling['base'], env=env)
    git('apply', '--cached', '--whitespace=error-all', '-', env=env, data=payload)
    need(git('write-tree', env=env) == tooling['stockTree'], 'wrong exact compiler-tool tree')
    sources = base['SOURCE']
    base['SOURCE'] = {'compiler-tool-source': {'revision': tooling['stockTree']}}
    try:
        return base['materialize'](work)['compiler-tool-source']
    finally:
        base['SOURCE'] = sources


def verify_quality(read, event):
    need(json.loads(read('status.json')) == {'event': event, 'candidate': SPEC['sources']['C'], 'go': GO},
         'wrong exact combined quality source')
    rows = [json.loads(line) for line in read('race.jsonl').splitlines() if line.startswith(b'{')]
    expected = {(f'github.com/{REPO}/{pkg}', method)
                for pkg, tests in SPEC['tests'].items() for method in [None, *tests]}
    passed = {(row.get('Package'), row.get('Test')) for row in rows if row.get('Action') == 'pass'}
    need(expected <= passed and not any(row.get('Action') == 'fail' for row in rows),
         'Decimal, Origin or real CORS tests did not pass')
    read('vet.txt')
    return SPEC['tests']


def valid_dependencies(read, base, case):
    stem = base['stem'](case)
    package = f"github.com/{REPO}/{case['package']}"
    graphs, modules = {}, {}
    for role in SPEC['sources']:
        info = read(f'{role}/buildinfo.txt').splitlines()
        modules[role] = [line.decode() for line in info if line.startswith((b'\tdep\t', b'\t=>\t'))]
        deps = read(f'{role}/{stem}.dependencies.tsv').splitlines()
        prefix = (package + '.test\t').encode()
        names = [row for row in deps if row.startswith(prefix)]
        need(len(names) == 1, 'unrecognized generated Go test main')
        graphs[role] = [entry for entry in deps if not entry.startswith(prefix)]
        net, text = SPEC['idnaModules'][role]
        need(any(line.startswith(f'golang.org/x/net/idna\tgolang.org/x/net\t{net}\t'.encode()) for line in deps)
             and any(line.startswith(f'golang.org/x/text/unicode/norm\tgolang.org/x/text\t{text}\t'.encode()) for line in deps),
             'different IDNA or normalization dependencies')
        files = {path.rsplit(b'/', 1)[-1] for row in deps for path in row.rsplit(b'\t', 1)[-1].split(b',')}
        overlay = json.loads(read(f'{role}/{stem}.overlay.json'))
        for scope, fixture in SUPPLEMENTS.items():
            probe = fixture['name']
            need((probe.encode() in files) == (case['id'] == scope)
                 and f"{case['package']}/{probe}" not in overlay,
                 'supplemental fixture entered a different binary, was overlaid, or was dropped')
        if case['id'] in ('stock', 'syntax'):
            need(all(b'readBinaryDecimalArray' in read(f'{role}/{name}') for name in ('symbols.txt', 'hot.txt')),
                 'linked Decimal reader is missing')
        need(not re.search(rb'(?m)^\s*LUXO_ORIGIN_BASELINE=', read(f'{role}/buildinfo.txt')),
             'unexpected native Origin override')
        symbols = read(f'{role}/symbols.txt')
        need(all(root.split('/')[0].encode() in symbols for root in case['leaves']),
             'missing linked benchmark roots')
    need(bool(modules['H']) and modules['H'] == modules['C'] and graphs['H'] == graphs['C'],
         'combined change altered the H/C linked module or package inventory')
    return modules


def classify(case, evidence):
    prefix = f"github.com/{REPO}/{case['package']}/"
    focus = {prefix + leaf.removeprefix('Benchmark') for leaf in case['focus']}
    confirmed = {pair: evidence['confirmed'].get(pair, []) for pair in ('AC', 'HC')}
    targeted = {pair: [row for row in confirmed[pair] if row[0] in focus] for pair in case['focusPairs']}
    valid = not evidence['controlFailures']
    return {'valid': valid, 'focusedPassed': valid and not any(targeted.values()),
            'allMeasuredPassed': valid and not any(confirmed.values()), 'targetedConfirmed': targeted,
            'allCandidateConfirmed': confirmed, 'raw': evidence}


def published_lookup_assembly(read):
    compiler = json.loads(read('compiler.json'))['env']
    symbol = f'github.com/{REPO}/pkg/lux/api.BenchmarkOriginPolicyLookup.func1(SB)'
    header = f'TEXT {symbol} '.encode()
    arms = {}
    for role in SPEC['sources']:
        raw = read(f'stock/{role}/hot.txt')
        _, found, rest = raw.partition(header)
        if not found:
            arms[role] = {'observed': None, 'hotSHA256': digest(raw)}
            continue
        body = rest.partition(b'\n\n')[0]
        rows = body.decode().splitlines()
        lookup = [row.strip() for row in rows if re.search(r'\bCALL\s+.*\.configuredOriginPolicy\(SB\)', row)]
        fallback = [row.strip() for row in rows if re.search(r'\bCALL\s+.*\.legacyOriginPolicy\(SB\)', row)]
        loads = [row.strip() for row in rows if re.search(r'\bMOVQ\s+0x118\([A-Z0-9]+\),', row)]
        arms[role] = {'observed': not lookup and len(fallback) == len(loads) == 1,
                      'hotSHA256': digest(raw), 'symbolSHA256': digest(header + body),
                      'lookupCalls': lookup, 'fallbackCalls': fallback, 'snapshotLoads': loads}
    return {'symbol': symbol, 'CGO_ENABLED': compiler['CGO_ENABLED'], 'arms': arms}


def configure(checkout=WORK / 'engine'):
    receipt = SPEC['engine']
    directory = checkout / receipt['path']
    need(git('rev-parse', 'HEAD', cwd=checkout) == receipt['commit']
         and all(digest((directory / name).read_bytes()) == checksum for name, checksum in receipt['files'].items()),
         'wrong published Decimal diagnostic engine')
    impl = runpy.run_path(str(directory / 'run.py'))['main'].__globals__
    verify_native = impl['verify_native']

    def verify_with_assembly(base, gate, runtime, archive, binding):
        report = verify_native(base, gate, runtime, archive, binding)
        report['stock']['publishedLookupAssembly'] = published_lookup_assembly(archive.read)
        return report

    def quality():
        event = impl['event']()
        QUALITY.mkdir(parents=True)
        need(run('go', 'env', 'GOVERSION', 'CGO_ENABLED').splitlines() == [GO.encode(), b'1'], 'wrong Go or cgo')
        base = impl['engine']()
        with TemporaryDirectory(prefix='combined-quality-', dir=WORK) as name:
            work = Path(name)
            replay(work)
            candidate = base['materialize'](work)['C']
            env = {**os.environ, 'GOWORK': str(candidate / 'go.work'), 'TMPDIR': name, 'GOTMPDIR': name}
            packages = ['./' + package for package in SPEC['tests']]
            selector = '^(' + '|'.join(test for tests in SPEC['tests'].values() for test in tests) + ')$'
            with (QUALITY / 'race.jsonl').open('xb') as log:
                subprocess.run(['go', 'test', '-race', '-json', '-count=1', '-timeout=5m',
                                '-run', selector, *packages], cwd=candidate, env=env, stdout=log,
                               stderr=subprocess.STDOUT, check=True)
            (QUALITY / 'vet.txt').write_bytes(run('go', 'vet', *packages, cwd=candidate, env=env))
            need(not run('gofmt', '-s', '-l', *SPEC['patches']['combined']['paths'], cwd=candidate, env=env),
                 'combined candidate files need formatting')
        impl['write'](QUALITY / 'status.json', {'event': event, 'candidate': SPEC['sources']['C'], 'go': GO})
        verify_quality(lambda name: (QUALITY / name).read_bytes(), event)

    def native():
        route = impl['route']()
        need(route['matched'] and json.loads((OUT / 'route.json').read_bytes()) == route, 'wrong routed physical host')
        base = impl['engine']()
        go = shutil.which('go')
        wanted = base['TOOLS'] | base['C_FLAGS']
        need(go and not os.environ.get('GOMAXPROCS') and 'LUXO_ORIGIN_BASELINE' not in os.environ,
             'missing Go or unexpected CPU or Origin override')
        settings = json.loads(run(go, 'env', '-json', *wanted, 'GOGCCFLAGS'))
        need(all(settings.get(name) == value for name, value in wanted.items()), 'native compiler inputs differ')
        impl['write'](OUT / 'compiler.json', {'env': settings, 'goSHA256': digest(Path(go).read_bytes()),
                       'ccVersion': run(settings['CC'], '--version').decode(), 'image': os.environ['ImageVersion']})
        impl['write'](OUT / 'binding.json', SPEC)
        (OUT / 'lscpu.json').write_bytes(run('lscpu', '--json'))
        with TemporaryDirectory(prefix='combined-native-', dir=WORK) as name:
            work = Path(name)
            os.environ.update(TMPDIR=name, GOTMPDIR=name)
            replay(work)
            gate, runtime = base['harness'](impl['CPU'])
            arms = base['materialize'](work)
            need((arms['H'] / 'go.work').read_bytes() == (arms['C'] / 'go.work').read_bytes(),
                 'candidate changed Go module workspace')
            tools = gate['setup_tools'](go, materialize_tools(base, work), work, OUT)
            reports = {name: impl['measure'](base, gate, runtime, tools, go, work, arms, SPEC['scopes'][name])
                       for name in ('stock', 'cors')}
            for scope, fixture in SUPPLEMENTS.items():
                supplement = work / (scope + '-source')
                supplement.mkdir()
                supplemental_arms = base['materialize'](supplement)
                payload = (HERE / (fixture['name'] + '.txt')).read_bytes()
                need(digest(payload) == fixture['sha256'], f'{scope} witness fixture changed')
                for arm in supplemental_arms.values():
                    with (arm / 'pkg/lux/api' / fixture['name']).open('xb') as stream:
                        stream.write(payload)
                reports[scope] = impl['measure'](base, gate, runtime, tools, go, work, supplemental_arms,
                                                 SPEC['scopes'][scope])
        need(impl['route']() == route, 'physical runner changed during sampling')
        impl['write'](OUT / 'result.json', {'route': route, 'scopes': reports, 'workRemoved': True})

    impl.update(ROOT=ROOT, NAME=NAME, REF=REF, WORK=WORK, OUT=OUT, QUALITY=QUALITY,
                HERE=HERE, SPEC=SPEC, FILES=FILES, run=run, git=git, event=event, replay=replay, classify=classify,
                quality=quality, verify_quality=verify_quality, native=native, valid_dependencies=valid_dependencies,
                verify_native=verify_with_assembly, verified_prior=lambda: SPEC['previousEvidence'])
    return impl


if __name__ == '__main__':
    configure()['main']()
