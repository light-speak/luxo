#!/usr/bin/env python3
"""Qualify each retained PR 158 change on the exact current main tree."""

from base64 import b64decode
from collections import Counter
from hashlib import sha256
from io import BytesIO
from math import isfinite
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
NAME = 'pr158-opt-ins'
REF = f'refs/heads/diagnostics/{NAME}'
REPO = 'light-speak/luxo'
REPO_ID = 1199679598
OUT = ROOT / '.tmp' / (NAME + '-native')
PARENT = 'dccb1fcde360b6b0f5d06445517c7fcb0315fb9b'
BASE_REVISION = '223bc3e108c5ae6127e9314a1f0190f22794589e'
BASE_TREE = '9d270f009cf9ea7b99b09185afd5075aa2587d87'
BASE_GO_MOD = '1eb772f9b31adcf766375b67f037c54e78baf38e'
BASE_GO_SUM = '273f01e855e0efeba803684087281f6f097176ff'
COMPILER_TREES = {'scripts/benchrun': '2931ec304f836f12ee38e463c999783457e7d788', 'scripts/benchplan': '4018c43d6109994980837b5f706b9952d68a64ae', 'internal/benchlayout': '936a4aece8e942a523ffad5eb0cb3613c2b02019'}
PRIOR = {'event': {'head': 'dccb1fcde360b6b0f5d06445517c7fcb0315fb9b', 'run': 46408229416, 'attempt': 2}, 'summary': {'artifact': 15376300039, 'digest': 'sha256:fda271ebbd0a75127fc1cae9e63026147cfe1ebfa83cd671f980ac2f9f12b416'},
         'baseTree': 'a2cef0b18cfdba3089f653bbc087b832493f95c0', 'productTrees': {'float': '9f478fe61de37c1f47224c07d3392fe2d462424b', 'h2c': '03dd23a0af7c609b84f77570b8b42a9058abadc0'}}
CASES = json.loads((HERE / 'cases.json').read_bytes())
SLOTS = range(1, 9)
SCRIPT_DIR = f'scripts/diagnose-{NAME}'
MODIFIED = {f'.github/workflows/diagnose-{NAME}.yml', f'{SCRIPT_DIR}/run.py',
            f'{SCRIPT_DIR}/cases.json'}
ADDED = set()
FILES = MODIFIED | ADDED | {f'{SCRIPT_DIR}/{group}.patch.b64' for group in CASES}
HARNESS = '5376367706e217b18a676dfe932004a0f5419a04'
HARNESS_DIGESTS = {
    'run.py': 'c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea',
    'manifest.json': '0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0',
    'go-capture.py': 'b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9',
}
PROFILE_SHA = 'a8aa6a1a2c5e955d0dc2d7369380dd9863719ceb6c77d2a561441bd4ec7a1e36'
BENCHSTAT = 'golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70'
TOOLCHAIN = dict(GOVERSION='go1.27.4', GOHOSTOS='linux', GOHOSTARCH='amd64', GOOS='linux', GOARCH='amd64',
                 GOAMD64='v1', CGO_ENABLED='1', GOFLAGS='', GOTOOLCHAIN='local', CC='gcc', CXX='g++',
                 CGO_CFLAGS='-O2 -g', CGO_CPPFLAGS='', CGO_CXXFLAGS='-O2 -g', CGO_LDFLAGS='-O2 -g')
ROLES = {'A': 'base', 'H': 'candidate'}
NETWORK = {'golang.org/x/net': 'v0.63.0', 'golang.org/x/text': 'v0.44.0'}
MODULES = NETWORK | {'golang.org/x/sys': 'v0.50.0'}
HANDLED = (BadZipFile, KeyError, OSError, RuntimeError, ValueError, subprocess.SubprocessError)


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def digest(data):
    return sha256(data).hexdigest()


def save(path, data):
    with path.open('x') as stream:
        json.dump(data, stream, indent=2, sort_keys=True)
        stream.write('\n')


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT, env=None):
    return call('git', '--no-replace-objects', *args, cwd=cwd, env=env)


def revision(*args, cwd=ROOT, env=None):
    return git(*args, cwd=cwd, env=env).decode().strip()


def event():
    active = revision('rev-parse', 'HEAD')
    require(tuple(os.environ[key] for key in ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF')) ==
            (active, REPO, 'push', REF) and revision('show', '-s', '--format=%P', active) == PARENT,
            'wrong diagnostic commit, parent, or event')
    require(set(revision('diff', '--no-renames', '--name-status', PARENT, active).splitlines()) ==
            ({'M\t' + name for name in MODIFIED} | {'A\t' + name for name in ADDED})
            and all((ROOT / name).read_bytes() == git('show', f'{active}:{name}') for name in FILES),
            'wrong diagnostic paths or checkout')
    return {'head': active, 'run': int(os.environ['GITHUB_RUN_ID']), 'attempt': int(os.environ['GITHUB_RUN_ATTEMPT'])}


def routed_groups(cpu, slot):
    groups = [name for name, case in CASES.items() if case['cpu'] == cpu]
    return groups if slot % 2 else groups[::-1]


def boot():
    return Path('/proc/sys/kernel/random/boot_id').read_text().strip()


def route():
    active = event()
    models = {row.split(':', 1)[1].strip(' \t') for row in Path('/proc/cpuinfo').read_text().splitlines()
              if row.startswith('model name')}
    slot = int(os.environ['SLOT'])
    require(len(models) == 1 and slot in SLOTS and os.environ['RUNNER_ENVIRONMENT'] == 'github-hosted', 'wrong hosted runner')
    cpu = models.pop()
    groups = routed_groups(cpu, slot)
    if groups:
        require(call('uname', '-sm').strip() == b'Linux x86_64'
                and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines()
                and call('getconf', '_NPROCESSORS_ONLN').strip() == b'4', 'wrong original runner platform')
    return {**active, 'slot': slot, 'cpu': cpu, 'groups': groups, 'boot': boot()}


def harness():
    checkout = ROOT / '.tmp/pr204-native-harness'
    path = checkout / 'scripts/diagnose-pr83-amd'
    require(revision('rev-parse', 'HEAD', cwd=checkout) == HARNESS
            and all(digest((path / name).read_bytes()) == value for name, value in HARNESS_DIGESTS.items()),
            'wrong paired harness checkout or file digest')
    return runpy.run_path(str(path / 'run.py'))['measure'].__globals__, path / 'go-capture.py'


def apply_tree(start, patch_name, patch_sha, index, repo, object_env):
    encoded = (HERE / patch_name).read_bytes()
    patch = b64decode(b''.join(encoded.splitlines()), validate=True)
    require(digest(patch) == patch_sha, 'wrong source patch')
    env = {**(object_env if object_env is not None else os.environ), 'GIT_INDEX_FILE': str(index.resolve())}
    git('read-tree', start, cwd=repo, env=env)
    subprocess.run(['git', '--no-replace-objects', 'apply', '--cached', '--whitespace=error-all', '-'], input=patch,
                   check=True, cwd=repo, env=env)
    tree = revision('write-tree', cwd=repo, env=env)
    git('diff', '--cached', '--check', start, cwd=repo, env=env)
    return tree, env


def baseline_tree(_index, repo=ROOT, object_env=None):
    require(revision('rev-parse', BASE_REVISION + '^{tree}', cwd=repo, env=object_env) == BASE_TREE,
            'wrong exact main tree')
    bindings = {'go.mod': BASE_GO_MOD, 'go.sum': BASE_GO_SUM} | COMPILER_TREES
    require(all(revision('rev-parse', f'{BASE_TREE}:{name}', cwd=repo, env=object_env) == blob
                for name, blob in bindings.items()), 'wrong exact main lock or compiler source')
    return BASE_TREE


def baseline_binding():
    return {'baseRevision': BASE_REVISION, 'baseRevisionTree': BASE_TREE, 'baseTree': BASE_TREE,
            'baseGoMod': BASE_GO_MOD, 'baseGoSum': BASE_GO_SUM, 'compilerTrees': COMPILER_TREES,
            'mergedNetworkRevision': BASE_REVISION, 'priorScopedEvidence': PRIOR}


def product_tree(group, index, repo=ROOT, object_env=None):
    case = CASES[group]
    tree, env = apply_tree(BASE_TREE, f'{group}.patch.b64', case['patchSHA256'], index, repo, object_env)
    paths = revision('diff', '--cached', '--no-renames', '--name-only', BASE_TREE, cwd=repo, env=env).splitlines()
    require(tree == case['tree'] and paths == case['paths'], 'wrong isolated product tree or paths')
    for ref in (BASE_TREE, tree):
        require(revision('rev-parse', f'{ref}:{case["fixture"]}', cwd=repo, env=env) == case['fixtureBlob'],
                'wrong benchmark fixture')
    for name in ('go.mod', 'go.sum'):
        require(git('show', f'{BASE_TREE}:{name}', cwd=repo, env=env) == git('show', f'{tree}:{name}', cwd=repo, env=env),
                'candidate dependency lock differs')
    return tree


def materialize(tree, dest):
    dest.mkdir()
    with tarfile.open(fileobj=BytesIO(git('archive', tree))) as archive:
        entries = archive.getmembers()
        require(all((entry.isfile() or entry.isdir()) and not Path(entry.name).is_absolute()
                    and '..' not in Path(entry.name).parts and Path(entry.name).name != '.gitattributes'
                    for entry in entries), 'invalid source archive member')
        archive.extractall(dest, members=entries, filter='data')
    (dest / '.tmp').mkdir()
    call('sh', dest / 'scripts/setup-modules.sh', dest, cwd=dest)


def selector(leaves):
    require(len(leaves) == len(set(leaves))
            and all(re.fullmatch(r'Benchmark[A-Za-z0-9]+(?:/[A-Za-z0-9.=-]+)*-2', name) for name in leaves),
            'bad measured leaf inventory')
    return '|'.join('/'.join('^' + component.replace('.', r'\.') + '$' for component in leaf[:-2].split('/'))
                    for leaf in sorted(leaves))


def prepare_plan(tool, case, dest):
    package, leaves = case['package'], sorted(case['leaves'])
    tests = [{'Package': package, 'Name': name} for name in leaves]
    expected = dest / 'expected.json'
    targets, batch, selected = (dest / name for name in ('targets.tsv', 'batch.tsv', 'confirmation.json'))
    save(expected, {'Base': tests, 'Head': tests})
    targets.write_text(''.join(f'{package}\t{name}\n' for name in leaves))
    call(tool, '--confirmation-plan', expected, targets, batch, selected)
    call(tool, '--verify-profile-batch', 'confirmation', selected, batch)
    require(batch.read_text() == f'{package}\t{case["profile"]}\t{selector(leaves)}\n', 'wrong original timed filter')
    return selected


def required_tests(case, role):
    selected = {pkg: set(names) for pkg, names in case['quality'].items()}
    if role == 'candidate' and 'candidateTests' in case:
        selected[case.get('candidatePackage', case['package'])].update(case['candidateTests'])
    return selected


def verify_quality(read, case, role):
    expected = {('github.com/light-speak/luxo/' + pkg, test) for pkg, tests in required_tests(case, role).items() for test in tests}
    rows = [json.loads(line) for line in read(f'{role}.race.jsonl').splitlines()]
    passed = Counter((row['Package'], row['Test']) for row in rows if row.get('Action') == 'pass' and 'Test' in row)
    require(all(passed[test] == 1 for test in expected), 'missing or repeated required correctness test')
    require(not any(row.get('Action') == 'fail' for row in rows), 'failed correctness test')
    read(f'{role}.vet.log')
    if 'fuzz' in case:
        require(b'PASS' in read(f'{role}.fuzz.log').splitlines(), 'Float fuzz did not pass')


def quality(go, case, source, role, dest):
    selected = required_tests(case, role)
    packages = ['./' + pkg for pkg in selected]
    args = ['test', '-race', '-cover', '-json', '-count=1']
    commands = [('race.jsonl', args + packages), ('vet.log', ['vet', *packages])]
    if 'fuzz' in case:
        commands.append(('fuzz.log', ['test', '-run=^$', '-fuzz=^' + case['fuzz'] + '$', '-fuzztime=25s', '-parallel=2',
                                      './' + case['package']]))
    env = dict(os.environ, GOWORK=str(source / 'go.work'))
    for label, args in commands:
        with (dest / f'{role}.{label}').open('xb') as log:
            if label == 'race.jsonl':
                with (dest / f'{role}.race.stderr.log').open('xb') as err:
                    subprocess.run([go, *args], cwd=source, env=env, stdout=log, stderr=err, timeout=360, check=True)
            else:
                subprocess.run([go, *args], cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT, timeout=180, check=True)
    verify_quality(lambda filename: (dest / filename).read_bytes(), case, role)


def check_build(read, case, runtime):
    name = 'pkg-' + case['package'].removeprefix('pkg/').replace('/', '-')
    stem = name if case['profile'] == 'default' else name + '-' + case['profile']
    overlays = {role: read(f'{role}/{stem}.overlay.json') for role in ROLES.values()}
    require(len(set(overlays.values())) == 1, 'benchmark compiler overlay changed')
    overlay = json.loads(overlays['base'])
    require(not overlay if case['profile'] == 'default' else bool(overlay), 'wrong compiler profile overlay')
    require(all(key.endswith('_test.go') for key in overlay), 'unexpected production compile overlay')
    closure = []
    for role in ROLES.values():
        info = read(f'{role}/buildinfo.txt')
        require(info.splitlines()[0].endswith(b': go1.27.4') and all(field in info for field in
                (b'\tbuild\tGOOS=linux\n', b'\tbuild\tGOARCH=amd64\n', b'\tbuild\tGOAMD64=v1\n', b'\tbuild\tCGO_ENABLED=1\n')),
                'wrong linked Go compiler')
        resolved = dict(re.findall(rb'^\s*dep\s+(\S+)\s+(\S+)', info, re.M))
        if case['package'] != 'pkg/lux/jsonutil':
            require(all(resolved.get(dep.encode()) == ver.encode() for dep, ver in NETWORK.items()), 'wrong linked network dependencies')
        require(read(f'{role}/hot.txt') and read(f'{role}/symbols.txt')
                and b'.text' in read(f'{role}/sections.txt') and b'.rodata' in read(f'{role}/sections.txt'), 'incomplete linked evidence')
        generated = ('github.com/light-speak/luxo/' + case['package'] + '.test\t').encode()
        closure.append([row for row in read(f'{role}/{stem}.dependencies.tsv').splitlines() if not row.startswith(generated)])
        runtime['inventory'](read(f'{role}/discovery.raw'), case['leaves'], case['cpu'], case['package'], one_iteration=True)
    require(all(closure), 'missing linked dependency closure')
    require(closure[0] == closure[1], 'isolated patch changed dependency closure')
    return digest(overlays['base'])


def compile_arm(go, runtime, tools, wrapper, case, work, dest, source, arm):
    role = ROLES[arm]
    evidence = dest / role
    evidence.mkdir()
    target = work / ('binary-' + role)
    command = 'compile-performance-baseline' if arm == 'A' else 'compile-performance'
    env = {**os.environ, 'PATH': str(wrapper.parent) + os.pathsep + os.environ['PATH'],
           'LUXO_WITNESS_REAL_GO': go, 'LUXO_WITNESS_PROFILE_LOG': str(evidence)}
    call(tools / 'benchrun', command, source, target, case['package'], case['profile'], env=env)
    files = list(target.glob('*.test'))
    require(len(files) == 1, 'wrong benchmark executable set')
    binary, = files
    runtime['inspect_binary'](go, binary, evidence, case['hot'], work)
    raw = runtime['sample'](binary, source, case['package'], selector(case['leaves']), '1x')
    runtime['inventory'](raw, case['leaves'], case['cpu'], case['package'], one_iteration=True)
    (evidence / 'discovery.raw').write_bytes(raw)
    return binary


def group_binding(case):
    return {**baseline_binding(), 'candidateTree': case['tree'], 'case': case,
            'roles': ROLES, 'compileProfileSHA256': PROFILE_SHA}


def compare(go, runtime, tools, wrapper, case, base, candidate, dest, work):
    runtime['CONFIG'] = {**runtime['CONFIG'], 'cpu': case['cpu'], 'A': {'commit': BASE_TREE}}
    arms = {'A': base, 'H': candidate}
    save(dest / 'binding.json', group_binding(case))
    guard = dest / 'quality'
    guard.mkdir()
    for arm, source in arms.items():
        quality(go, case, source, ROLES[arm], guard)
    require((base / 'go.work').read_bytes() == (candidate / 'go.work').read_bytes(), 'candidate module workspace changed')
    selected = prepare_plan(tools / 'benchplan', case, dest)
    binaries = {arm: compile_arm(go, runtime, tools, wrapper, case, work, dest, source, arm) for arm, source in arms.items()}
    overlay = check_build(lambda path: (dest / path).read_bytes(), case, runtime)
    samples = dest / 'samples'
    samples.mkdir()
    package, leaves = case['package'], case['leaves']
    processes = runtime['measure'](arms, binaries, package, selector(leaves), leaves, samples)
    codes = runtime['gate'](tools, selected, candidate, samples, package, leaves)
    return {'processes': processes, 'codes': codes, 'overlaySHA256': overlay}


def execute(row):
    runtime, helper = harness()
    go = shutil.which('go')
    require(go and not os.environ.get('GOMAXPROCS') and json.loads(call(go, 'env', '-json', *TOOLCHAIN)) == TOOLCHAIN,
            'wrong Go or CGO environment')
    compiler = call(TOOLCHAIN['CC'], '--version').decode().strip()
    image = os.environ['ImageVersion']
    require(compiler and image, 'missing hosted compiler or image binding')
    save(OUT / 'compiler.json', {'go': TOOLCHAIN, 'goSHA256': runtime['digest'](Path(go)), 'cc': compiler, 'image': image})
    (OUT / 'lscpu.json').write_bytes(call('lscpu', '--json'))
    results = {}
    with TemporaryDirectory(prefix=NAME + '-', dir=OUT.parent) as folder:
        work = Path(folder)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        base = work / 'baseline'
        materialize(baseline_tree(work / 'baseline.index'), base)
        module_env = dict(os.environ, GOWORK=str(base / 'go.work'))
        selected = dict(line.split() for line in call(go, 'list', '-m', '-f', '{{.Path}} {{.Version}}',
                        *MODULES, cwd=base, env=module_env).decode().splitlines())
        require(selected == MODULES, 'wrong selected modules on reconciled baseline')
        save(OUT / 'module-selection.json', selected)
        tools = work / 'tools'
        tools.mkdir()
        for name in ('benchplan', 'benchrun', 'benchgate'):
            call(go, 'build', '-p', '1', '-o', tools / name, './scripts/' + name, cwd=base)
        call(go, 'install', BENCHSTAT, cwd=base, env={**os.environ, 'GOBIN': str(tools)})
        profile = call(tools / 'benchrun', 'performance-profile')
        require(digest(profile) == PROFILE_SHA, 'wrong current compiler profile')
        (OUT / 'compile-profile.txt').write_bytes(profile)
        save(OUT / 'tools.json', {p.name: runtime['digest'](p) for p in tools.iterdir()})
        wrapper = work / 'wrapper/go'
        wrapper.parent.mkdir()
        shutil.copyfile(helper, wrapper)
        wrapper.chmod(0o700)
        for group in row['groups']:
            dest = OUT / group
            dest.mkdir()
            with TemporaryDirectory(prefix=group + '-', dir=work) as subfolder:
                try:
                    stage = Path(subfolder)
                    tree = product_tree(group, stage / 'candidate.index')
                    candidate = stage / 'candidate'
                    materialize(tree, candidate)
                    results[group] = compare(go, runtime, tools, wrapper, CASES[group], base, candidate, dest, stage)
                except HANDLED as error:
                    results[group] = {'failure': str(error), 'type': type(error).__name__}
                    if isinstance(error, subprocess.CalledProcessError) and error.output:
                        (dest / 'failed-command.stdout').write_bytes(error.output)
        require(boot() == row['boot'], 'runner changed during testing')
    save(OUT / 'result.json', {'route': row, 'groups': results, 'scratchRemoved': True})
    require(all('codes' in result and not any(result['codes'].values()) for result in results.values()),
            'isolated quality, paired control or performance check failed')


def verify_route(row, active, slot):
    require(set(row) == {'head', 'run', 'attempt', 'slot', 'cpu', 'groups', 'boot'}
            and all(row[key] == value for key, value in active.items()) and row['slot'] == slot
            and row['cpu'] == row['cpu'].strip(' \t') and row['groups'] == routed_groups(row['cpu'], slot)
            and re.fullmatch(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', row['boot']), 'wrong stored runner route')


NUMBER = r'-?[0-9]+(?:\.[0-9]+)?(?:e[+-][0-9]+)?'
WARNING = re.compile(
    r'unconfirmed performance variation: (\S+) (sec/op|B/op|allocs/op) (\+[0-9]+(?:\.[0-9]+)?%|\?) '
    rf'\(base=({NUMBER}) head=({NUMBER}) delta=\+({NUMBER})\)'
)


def successful_gate_report(transcript, gate, case):
    lines = transcript.splitlines()
    grouped = gate == 'AH-1.forward'
    suffix = (' confirmed across two sample groups' if grouped
              else '; primary sample group clean without confirmation')
    count = len(case['leaves'])
    footer = f'performance gate passed: {count} time and {count*2} allocation comparisons{suffix}'
    if not transcript.endswith('\n') or not lines or lines[-1] != footer:
        return False
    warnings = lines[:-1]
    if not grouped:
        return not warnings
    if warnings != sorted(warnings):
        return False
    prefix = f"github.com/light-speak/luxo/{case['package']}/"
    leaves = {prefix + name.removeprefix('Benchmark') for name in case['leaves']}
    seen = set()
    for line in warnings:
        match = WARNING.fullmatch(line)
        if not match:
            return False
        leaf, unit, change, before, after, delta = match.groups()
        base, head, amount = map(float, (before, after, delta))
        if (leaf not in leaves or (leaf, unit) in seen
                or not all(map(isfinite, (base, head, amount)))
                or not 0 <= base < head or head - base != amount
                or (change == '?' and base != 0)):
            return False
        seen.add((leaf, unit))
    return True


def verify_samples(read, case, runtime, result):
    codes = result['codes']
    require(result['processes'] == 120 and codes.keys() == runtime['CONTROLS'] | {'AH-1.forward'}
            and all(type(code) is int and code in (0, 1) for code in codes.values()), 'wrong paired gate result')
    order = ['process\tblock\tpair\tcomparison\tside\tarm']
    for block, pair, comparison, sides in runtime['schedule']():
        for side in sides:
            order.append('\t'.join(map(str, (len(order), block, pair, comparison, ('left', 'right')[side], comparison[side]))))
    require(read('samples/order.tsv').decode().splitlines() == order
            and read('batch.tsv').decode() == f'{case["package"]}\t{case["profile"]}\t{selector(case["leaves"])}\n',
            'wrong sampling order or leaf selector')
    for comparison in runtime['PAIRS']:
        for block in (1, 2):
            for side in ('left', 'right'):
                runtime['inventory'](read(f'samples/{comparison}-{block}.{side}.raw'), case['leaves'],
                                     case['cpu'], case['package'], repeats=10)
    for gate, code in codes.items():
        transcript = read(f'samples/{gate}.gate.txt').decode()
        require(successful_gate_report(transcript, gate, case) if code == 0
                else runtime['rejected_gate'](transcript, gate.split('-')[0]), 'gate result does not match original evaluator')
    allowed = {f'github.com/light-speak/luxo/{case["package"]}/{leaf.removeprefix("Benchmark")}' for leaf in case['leaves']}
    confirmed = re.findall(r'^confirmed performance regression: (\S+) (\S+) ',
                           read('samples/AH-1.forward.gate.txt').decode(), re.M)
    require(all(leaf in allowed and metric in ('sec/op', 'B/op', 'allocs/op') for leaf, metric in confirmed)
            and len(set(confirmed)) == len(confirmed), 'unexpected archived regression leaf')
    return {'codes': codes, 'controlsPass': all(codes[key] == 0 for key in runtime['CONTROLS']), 'confirmed': confirmed}


def verify_group(archive, group, result, runtime):
    case = CASES[group]

    def read(path):
        return archive.read(f'{group}/{path}')

    require(json.loads(read('binding.json')) == group_binding(case), 'wrong group source binding')
    for role in ROLES.values():
        verify_quality(lambda name: read('quality/' + name), case, role)
    require(result['overlaySHA256'] == check_build(read, case, runtime), 'wrong recorded overlay hash')
    return verify_samples(read, case, runtime, result)


def artifact(meta, raw, active):
    run = meta['workflow_run']
    require((run['repository_id'], run['head_repository_id'], run['id'], run['head_sha'], meta['expired']) ==
            (REPO_ID, REPO_ID, active['run'], active['head'], False) and meta['size_in_bytes'] == len(raw)
            and meta['digest'] == 'sha256:' + digest(raw), 'wrong artifact identity or digest')
    result = ZipFile(BytesIO(raw))
    require(result.testzip() is None and len(set(result.namelist())) == len(result.namelist()), 'damaged archive')
    return result


def verify_slot(archive, route_record, runtime):
    if not route_record['groups']:
        require(archive.namelist() == ['route.json'], 'unmatched runner reached sampling')
        return {}
    if 'result.json' not in archive.namelist():
        return {'failure': (json.loads(archive.read('failure.json')) if 'failure.json' in archive.namelist()
                            else {'error': 'matched runner stopped before emitting a result'})}
    result = json.loads(archive.read('result.json'))
    compiler = json.loads(archive.read('compiler.json'))
    require(result['route'] == route_record and result['scratchRemoved'] is True
            and result['groups'].keys() == set(route_record['groups']) and compiler['go'] == TOOLCHAIN and compiler['image']
            and compiler['cc'] and re.fullmatch(r'[0-9a-f]{64}', compiler['goSHA256'])
            and digest(archive.read('compile-profile.txt')) == PROFILE_SHA
            and json.loads(archive.read('module-selection.json')) == MODULES
            and not any(path.endswith(('.test', '.elf', '.exe')) for path in archive.namelist()), 'incomplete runner result')
    return {group: (data if 'failure' in data else verify_group(archive, group, data, runtime))
            for group, data in result['groups'].items()}


def summarize():
    active = event()
    runtime, _ = harness()
    run, attempt = active['run'], active['attempt']
    with TemporaryDirectory(prefix=NAME + '-verify-', dir=OUT.parent) as folder:
        stage = Path(folder)
        baseline_tree(stage / 'baseline.index')
        for group in CASES:
            product_tree(group, stage / f'{group}.index')
    assets = json.loads(call('gh', 'api', f'repos/{REPO}/actions/runs/{run}/artifacts?per_page=100'))['artifacts']
    entries, errors, passed = [], [], set()
    for slot in SLOTS:
        try:
            matches = [item for item in assets if item['name'] == f'{NAME}-{run}-{attempt}-{slot}' and not item['expired']]
            require(len(matches) == 1, 'missing or repeated diagnostic artifact')
            meta, = matches
            raw = call('gh', 'api', f"repos/{REPO}/actions/artifacts/{meta['id']}/zip")
            with artifact(meta, raw, active) as archive:
                route_record = json.loads(archive.read('route.json'))
                verify_route(route_record, active, slot)
                entry = {'route': route_record, 'artifact': meta['id'], 'digest': meta['digest']}
                entries.append(entry)
                entry['groups'] = verify_slot(archive, route_record, runtime)
                for group, result in entry['groups'].items():
                    if group == 'failure' or 'failure' in result or any(result['codes'].values()):
                        errors.append({'slot': slot, 'group': group, 'result': result})
                    else:
                        passed.add(group)
        except HANDLED as error:
            errors.append({'slot': slot, 'error': str(error)})
    require(len({entry['route']['boot'] for entry in entries}) == len(entries), 'repeated boot IDs')
    missing = sorted(set(CASES) - passed)
    save(ROOT / '.tmp' / f'{NAME}-summary.json',
         {'event': active, **baseline_binding(), 'cases': CASES, 'slots': entries,
          'missingOrFailedGroups': missing, 'errors': errors})
    require(not missing and not errors, 'isolated group, control, hosted route or evidence failed')


def main():
    args = sys.argv[1:]
    if args == ['--summarize']:
        summarize()
        return
    row = route()
    if args == ['--probe']:
        OUT.mkdir(parents=True)
        save(OUT / 'route.json', row)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as stream:
            print('matched=' + str(bool(row['groups'])).lower(), file=stream)
        return
    require(not args and row['groups'] and json.loads((OUT / 'route.json').read_bytes()) == row, 'invalid sample route or command')
    try:
        execute(row)
    except HANDLED as error:
        if not (OUT / 'result.json').is_file():
            save(OUT / 'failure.json', {'error': str(error), 'type': type(error).__name__})
            if isinstance(error, subprocess.CalledProcessError) and error.output:
                (OUT / 'failed-command.stdout').write_bytes(error.output)
        raise


if __name__ == '__main__':
    main()
