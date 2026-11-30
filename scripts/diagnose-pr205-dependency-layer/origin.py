"""Qualify the PR 205 OriginPolicy change on the original native scope."""
import argparse
from base64 import b64decode
from collections import Counter
from io import BytesIO
from itertools import product
import json
import os
from pathlib import Path
import re
import runpy
import shutil
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
base = runpy.run_path(str(HERE / 'run.py'))['execute'].__globals__
need, git, run, digest, save = (base[name] for name in ('need', 'git', 'run', 'digest', 'save'))
WORK = base['ROOT'] / '.tmp/pr205-origin'
OUT = WORK / 'evidence'
PRIOR_HEAD = '33fc29ea6ed1b1f74ecd3f0ff8aeb0a52e767dd7'
DIAGNOSTIC_PARENT = '28216dbaf38ec30c3bbf895bf89fdf321cceb0c5'
PRIOR_NATIVE = {'run': 46351564482, 'attempt': 1, 'slot': 2, 'artifact': 15346638325,
                'digest': 'sha256:181579991152b0261b3ec57aa7f1c545b5b25db962968fdb7bcece5f1d6f817b'}
CPU = 'AMD EPYC 7763 64-Core Processor'
PROFILE = 'api-non-identity'
SCOPE = base['MANIFEST']['scopes']['03']
PATCH = HERE / 'origin-product.patch.b64'
PATCH_SHA = 'ca24855fd28584bb75ddbdada674833657ec4f5d4b11383623a8e5ec5d968c7f'
FIXTURE = HERE / 'origin_idna_witness_bench_test.go.txt'
FIXTURE_SHA = '9197a39b9e4f00f799ea924fb641bc402bd7eccc34f2091c612331e55ab95008'
PRODUCT_FILES = ('pkg/lux/api/origin.go', 'pkg/lux/api/origin_test.go', 'pkg/lux/luvia/cors_test.go')
E_TREE = '4cdb7c940b53488488c81900f41a6c6007f4fd08'
ORIGINAL_SOURCE = base['SOURCE']
SOURCE = {role: ORIGINAL_SOURCE[role] for role in 'AD'} | {'E': {'revision': E_TREE, 'tree': E_TREE}}
HOT = [r'api[.](ParseOriginPolicy|parseOrigin|normalizeOriginHost|isPlainASCIIOriginHost)$',
       r'x/net/idna[.].*(ToASCII|process|validateAndMap|validateLabel)$']
STOCK = next(case for case in base['MANIFEST']['cases'] if case['id'] == 'epyc7763-api-api-non-identity') | {'hotSymbols': HOT}
FALLBACK = {'id': 'epyc7763-api-origin-idna', 'route': STOCK['route'], 'package': STOCK['package'],
            'profile': PROFILE, 'hotSymbols': HOT,
            'leaves': [f'BenchmarkOriginPolicyIDNAFallback/{name}-2' for name in ('ace', 'hyphen', 'unicode', 'uppercase')]}
CASES = ((STOCK, 'ADE', ('AA', 'DD', 'EE', 'AE', 'DE')), (FALLBACK, 'DE', ('DD', 'EE', 'DE')))
ORIGIN = {name for name in STOCK['leaves'] if name.startswith('BenchmarkOriginPolicyInitialization/')}
ORIGIN_KEYS = {f'github.com/light-speak/luxo/{STOCK["package"]}/{name.removeprefix("Benchmark")}' for name in ORIGIN}
BASE_ENV = base['TOOLS'] | base['C_FLAGS']


def event():
    head = git('rev-parse', 'HEAD')
    fields = ('GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'GITHUB_SHA', 'RUNNER_ENVIRONMENT')
    need(tuple(os.environ.get(key) for key in fields) == (base['REPO'], 'push', base['REF'], head, 'github-hosted'),
         'wrong Origin diagnostic event')
    need(git('show', '-s', '--format=%P', head) == DIAGNOSTIC_PARENT, 'wrong previous Origin diagnostic head')
    return {'head': head, 'run': os.environ['GITHUB_RUN_ID'], 'attempt': os.environ['GITHUB_RUN_ATTEMPT']}


base.update(WORK=WORK, OUT=OUT, ROUTES={STOCK['route']: CPU}, bind_event=event)


def configure(roles, pairs):
    base['SOURCE'] = {role: SOURCE[role] for role in roles}
    base['PAIRS'] = pairs


def bind_inputs(index):
    base['SOURCE'] = ORIGINAL_SOURCE
    base['bind_source']()
    need(git('show', '-s', '--format=%P', PRIOR_HEAD) == SOURCE['D']['revision'], 'wrong pinned earlier diagnostic parent')
    patch = b64decode(b''.join(PATCH.read_bytes().splitlines()), validate=True)
    need(digest(patch) == PATCH_SHA and digest(FIXTURE.read_bytes()) == FIXTURE_SHA, 'Origin witness input changed')
    applied = index.with_suffix('.patch')
    applied.write_bytes(patch)
    env = os.environ | {'GIT_INDEX_FILE': str(index)}
    d = SOURCE['D']['revision']
    run('git', '--no-replace-objects', 'read-tree', d, env=env)
    run('git', '--no-replace-objects', 'apply', '--cached', '--check', applied, env=env)
    run('git', '--no-replace-objects', 'apply', '--cached', applied, env=env)
    need(run('git', '--no-replace-objects', 'write-tree', env=env).decode().strip() == E_TREE, 'wrong Origin product tree')
    need(tuple(git('diff', '--no-renames', '--name-only', d, E_TREE).splitlines()) == PRODUCT_FILES,
         'Origin product changed outside the three reviewed files')
    need(git('diff', '--check', d, E_TREE) == '', 'Origin product whitespace check failed')
    need(all(digest(run('git', '--no-replace-objects', 'show', f'{E_TREE}:{p}')) == expected
             for p, expected in base['MANIFEST']['fixtureSHA256'].items()), 'Origin product changed a stock fixture')
    need(SCOPE['cpu'] == CPU and STOCK['profile'] == PROFILE
         and SCOPE['batch'][0].split('\t') == [STOCK['package'], PROFILE, STOCK['selector']]
         and set(STOCK['leaves']) == {c['leaf'] for c in SCOPE['confirmed'] if c['profile'] == PROFILE}
         and len(ORIGIN) == 2 and len(STOCK['leaves']) == 4, 'wrong original stock scope')
    for _, roles, pairs in CASES:
        configure(roles, pairs)
        counts = Counter((block, pair, side) for block, _, pair, side, _ in base['schedule']())
        need(set(counts) == set(product((1, 2), pairs, ('left', 'right'))) and set(counts.values()) == {10},
             'wrong fixed pair schedule')
    base['SOURCE'] = SOURCE


def normalize_test_main(raw, package):
    rows = raw.splitlines(keepends=True)
    test_main = f'github.com/light-speak/luxo/{package}.test'.encode()
    prefix = test_main + b'\tgithub.com/light-speak/luxo\t\t'
    need(rows and rows[-1].startswith(prefix) and
         sum(row.partition(b'\t')[0] == test_main for row in rows) == 1, 'wrong generated Go test-main row')
    path = rows[-1][len(prefix):]
    match = re.fullmatch(
        rb'(/home/runner/work/luxo/luxo/\.tmp/pr205-origin/origin-[a-z0-9_]{8}/go-cache)/'
        rb'([0-9a-f]{2})/([0-9a-f]{64})-d\n', path)
    need(match is not None and match[2] == match[3][:2], 'wrong generated Go test-main cache path')
    return b''.join(rows[:-1]) + prefix + b'<generated-test-main>\n', match[1], path.decode().rstrip('\n')


def check_dependency_graph(read, case):
    stem = base['stem'](case)
    left, right = (normalize_test_main(read(f'{role}/{stem}.dependencies.tsv'), case['package']) for role in 'DE')
    d, d_cache, d_main = left
    e, e_cache, e_main = right
    need(d == e and d_cache == e_cache, 'Origin changed the selected Go package graph')
    dep_rows = [[line for line in read(f'{r}/buildinfo.txt').splitlines() if line.startswith(b'\tdep\t')] for r in 'DE']
    need(dep_rows[0] and dep_rows[0] == dep_rows[1], 'Origin changed linked module versions or checksums')
    for arm, net, text in (('A', b'v0.58.0', b'v0.41.0'), ('D', b'v0.63.0', b'v0.44.0'), ('E', b'v0.63.0', b'v0.44.0')):
        if case is FALLBACK and arm == 'A':
            continue
        selected = read(f'{arm}/{stem}.dependencies.tsv').splitlines()
        need(any(line.startswith(b'golang.org/x/net/idna\tgolang.org/x/net\t'+net+b'\t') for line in selected)
             and any(line.startswith(b'golang.org/x/text/unicode/norm\tgolang.org/x/text\t'+text+b'\t') for line in selected),
             'wrong linked IDNA normalization dependencies')
    return {'selectedGraphSHA256': digest(d), 'linkedModulesSHA256': digest(b'\n'.join(dep_rows[0])),
            'generatedTestMain': {'D': d_main, 'E': e_main}}


def original_scope():
    base['SOURCE'] = ORIGINAL_SOURCE
    result = base['original']('03', SCOPE)
    base['SOURCE'] = SOURCE
    return result


def execute(binding):
    go = shutil.which('go')
    need(go is not None and not os.environ.get('GOMAXPROCS'), 'wrong native Go configuration')
    toolchain = json.loads(run(go, 'env', '-json', *BASE_ENV, 'GOGCCFLAGS'))
    need(all(toolchain[key] == value for key, value in BASE_ENV.items()), 'wrong governed compiler input')
    save(OUT/'compiler.json', {'env': toolchain, 'goSHA256': digest(Path(go).read_bytes()),
                               'ccVersion': run(toolchain['CC'], '--version').decode(), 'image': os.environ.get('ImageVersion')})
    results = {}
    with TemporaryDirectory(prefix='origin-', dir=WORK) as temp:
        work = Path(temp)
        bind_inputs(work/'product.index')
        save(OUT/'original-03.json', original_scope())
        gate, native = base['harness'](CPU)
        arms = base['materialize'](work)
        tools = gate['setup_tools'](go, arms['D'], work, OUT)
        for case, roles, pairs in CASES:
            configure(roles, pairs)
            subset = {role: arms[role] for role in roles}
            out = OUT/case['id']
            out.mkdir()
            if case is FALLBACK:
                for root in subset.values():
                    target = root/case['package']/FIXTURE.name.removesuffix('.txt')
                    with target.open('xb') as stream:
                        stream.write(FIXTURE.read_bytes())
            expected, selector = gate['expected'](tools, out, case | {'timed': case['leaves']})
            need(case is FALLBACK or selector == STOCK['selector'], 'changed original selector')
            selected = case | {'selector': selector}
            bins = base['compile_case'](gate, native, tools, go, work, subset, selected, out)
            read = lambda name: (out/name).read_bytes()
            linkage = base['verify_compilation'](read, case)
            graph = check_dependency_graph(read, case)
            base['sample'](native, bins, subset, selected, out)
            results[case['id']] = {'linkage': linkage, 'pairs': {
                pair: base['comparison'](gate, native, subset, tools, expected, case, out, pair)
                for pair in pairs if pair[0] != pair[1]}}
            save(out/'comparison.json', results[case['id']])
            save(out/'dependencies.json', graph)
    need(binding == base['route'](), 'runner changed during qualification')
    save(OUT/'summary.json', {'route': binding, 'source': SOURCE, 'results': results, 'originalNative': PRIOR_NATIVE,
                             'productPatchSHA256': PATCH_SHA, 'fallbackFixtureSHA256': FIXTURE_SHA,
                             'scratchRemoved': True, 'formalGateWaived': False})


def verify_slot(archive, route):
    summary = json.loads(archive.read('summary.json'))
    compiler = json.loads(archive.read('compiler.json'))
    need(summary['route'] == route and summary['source'] == SOURCE and summary['originalNative'] == PRIOR_NATIVE
         and summary['scratchRemoved'] and summary['formalGateWaived'] is False and summary['productPatchSHA256'] == PATCH_SHA
         and summary['fallbackFixtureSHA256'] == FIXTURE_SHA and summary['results'].keys() == {c['id'] for c, _, _ in CASES}
         and digest(archive.read('compile-profile.txt')) == base['MANIFEST']['compileProfileSHA256'], 'incomplete Origin native evidence')
    need(compiler['ccVersion'] and compiler['image'] and all(compiler['env'][key] == value for key, value in BASE_ENV.items()),
         'wrong archived compiler environment')
    original = json.loads(archive.read('original-03.json'))
    need(original['artifact'] == SCOPE['artifact'] and original['digest'] == SCOPE['digest'] and original['cpu'] == CPU
         and original['profiles'] == SCOPE['batch'] and len(original['failures']) == len(SCOPE['confirmed']), 'wrong archived original gate')
    need(not any(path.endswith(('.test', '.exe', '.elf')) for path in archive.namelist()), 'unexpected test binary in artifact')
    base['SOURCE'] = SOURCE
    gate, native = base['harness'](CPU)
    result = {}
    for case, roles, pairs in CASES:
        configure(roles, pairs)
        prefix = case['id']
        evidence = base['verify_scope'](archive, case, summary['results'][prefix], gate, native, compare_module_sections=False)
        graph = check_dependency_graph(lambda name: archive.read(f'{prefix}/{name}'), case)
        need(json.loads(archive.read(f'{prefix}/dependencies.json')) == graph, 'changed dependency-graph proof')
        result[prefix] = evidence | {'dependencies': graph}
    return result


def classify(result):
    stock, fallback = (result[case['id']] for case in (STOCK, FALLBACK))
    blockers = {'controls': stock['controlFailures'] + fallback['controlFailures'],
                'originalOrigin': [row for row in stock['confirmed'].get('AE', ()) if row[0] in ORIGIN_KEYS],
                'stockCandidateAgainstD': stock['confirmed'].get('DE', []),
                'idnaFallbackAgainstD': fallback['confirmed'].get('DE', [])}
    float_rows = [row for row in stock['confirmed'].get('AE', ()) if row[0] not in ORIGIN_KEYS]
    need(all('/BinaryListPayload/Float/' in row[0] for row in float_rows), 'wrong independent formal failure')
    return {'blockers': blockers, 'independentStockAtoEConfirmed': float_rows, 'qualified': not any(blockers.values())}


def summarize():
    binding = event()
    run_id, attempt = binding['run'], binding['attempt']
    api = base['API']
    items = json.loads(run('gh', 'api', f'{api}/runs/{run_id}/artifacts?per_page=100'))['artifacts']
    slots = []
    for slot in base['SLOTS']:
        name = f'pr205-origin-{run_id}-{attempt}-slot-{slot}'
        metas = [meta for meta in items if meta['name'] == name and not meta['expired']]
        need(len(metas) == 1, f'no unique native slot {slot}')
        meta, = metas
        raw = run('gh', 'api', f"{api}/artifacts/{meta['id']}/zip")
        identity = meta['workflow_run']
        need((identity['id'], identity['head_sha'], identity['repository_id'], meta['size_in_bytes'], meta['digest']) ==
             (int(run_id), binding['head'], 1199679598, len(raw), 'sha256:'+digest(raw)), 'wrong native archive')
        with ZipFile(BytesIO(raw)) as archive:
            names = archive.namelist()
            need(len(names) == len(set(names)) and archive.testzip() is None, 'damaged native artifact')
            route = json.loads(archive.read('route.json'))
            target = base['route_for_cpu'](route['cpu'])
            need(all(route[key] == value for key, value in binding.items()) and route['slot'] == slot
                 and route['target'] == target and route['matched'] is (target is not None), 'native route differs')
            entry = {'route': route, 'artifact': meta['id'], 'digest': meta['digest']}
            if route['matched'] and 'summary.json' in names:
                entry['results'] = verify_slot(archive, route)
                entry['disposition'] = classify(entry['results'])
            if not route['matched']:
                need(names == ['route.json'], 'wrong physical CPU entered the timed path')
            slots.append(entry)
    need(len({entry['route']['bootID'] for entry in slots}) == len(slots), 'reused benchmark host boot')
    matched = [entry for entry in slots if entry['route']['matched']]
    qualified = bool(matched) and all(entry.get('disposition', {}).get('qualified') for entry in matched)
    save(WORK/'summary.json', {'event': binding, 'source': SOURCE, 'slots': slots, 'originQualified': qualified,
                              'formalGateWaived': False})
    need(qualified, 'Origin native qualification missing, incomplete or rejected')


def main():
    parser = argparse.ArgumentParser()
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--probe', action='store_true')
    modes.add_argument('--summarize', action='store_true')
    modes.add_argument('--preflight', action='store_true')
    args = parser.parse_args()
    WORK.mkdir(parents=True, exist_ok=True)
    if args.preflight:
        with TemporaryDirectory(prefix='origin-index-', dir=WORK) as temp:
            bind_inputs(Path(temp)/'index')
        return
    if args.summarize:
        summarize()
        return
    binding = base['route']()
    OUT.mkdir(parents=True, exist_ok=True)
    if args.probe:
        save(OUT/'route.json', binding)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as stream:
            stream.write(f"matched={str(binding['matched']).lower()}\n")
        return
    need(binding['matched'] and binding == json.loads((OUT/'route.json').read_bytes()), 'unmatched or changed route')
    execute(binding)


if __name__ == '__main__':
    main()
