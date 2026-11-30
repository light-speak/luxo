"""Attribute PR 205's exact failed leaves to its dependency or HTTP/2 layer."""
from collections import Counter
from hashlib import sha256
from io import BytesIO
from itertools import product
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
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
WORK = ROOT / '.tmp/pr205-dependency-layer'
OUT = WORK / 'evidence'
MANIFEST = json.loads((HERE / 'manifest.json').read_bytes())
SOURCE = MANIFEST['source']
ROUTES = MANIFEST['routes']
REF = 'refs/heads/diagnostics/pr205-dependency-layer'
REPO = 'light-speak/luxo'
API = f'repos/{REPO}/actions'
PAIRS = ('AA', 'MM', 'DD', 'AM', 'AD', 'MD')
SLOTS = tuple(range(1, 7))
GATE_COMMIT = 'b0e512516a919f7736b5e9b07972405c78a43eb2'
GATE_SHA = 'c611cb8fda2b40a770fbc8da6bc58c2a0400db34dc7e6a23b18b95ad6f38c91d'
CAPTURE_SHA = 'b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9'
HARNESS_COMMIT = '5376367706e217b18a676dfe932004a0f5419a04'
H2 = 'github.com/light-speak/luxo/pkg/lux/h2transport'
TOOLS = {'GOVERSION': 'go1.27.4', 'GOHOSTOS': 'linux', 'GOHOSTARCH': 'amd64', 'GOOS': 'linux',
         'GOARCH': 'amd64', 'GOAMD64': 'v1', 'CGO_ENABLED': '1', 'GOFLAGS': '', 'GOTOOLCHAIN': 'local'}
C_FLAGS = {'CC': 'gcc', 'CXX': 'g++', 'GOEXPERIMENT': '', 'CGO_CFLAGS': '-O2 -g', 'CGO_CPPFLAGS': '',
           'CGO_CXXFLAGS': '-O2 -g', 'CGO_FFLAGS': '-O2 -g', 'CGO_LDFLAGS': '-O2 -g'}


def need(ok, error):
    if not ok:
        raise ValueError(error)


def run(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT):
    return run('git', '--no-replace-objects', *args, cwd=cwd).decode().strip()


def digest(data):
    return sha256(data).hexdigest()


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def bind_source():
    for role, arm in SOURCE.items():
        rev = arm['revision']
        need(git('rev-parse', rev + '^{tree}') == arm['tree'], f'wrong source tree {role}')
        files = git('ls-tree', '-r', '--name-only', rev).splitlines()
        need(not any(Path(path).name == '.gitattributes' for path in files), 'source archive may omit tracked code')
        for path, value in MANIFEST['fixtureSHA256'].items():
            need(digest(run('git', 'show', f'{rev}:{path}')) == value, f'changed benchmark source {role}:{path}')
    a, m, d = [SOURCE[role]['revision'] for role in 'AMD']
    need(git('show', '-s', '--format=%P', m) == a and git('rev-parse', d + '~2') == m, 'unexpected product ancestry')
    for left, right, paths in ((a, m, 'modulePaths'), (m, d, 'http2Paths')):
        need(git('diff', '--no-renames', '--name-only', left, right).splitlines() == MANIFEST[paths],
             'unexpected layer scope')
    need(all(re.search(r'(^|/)go\.(mod|sum)$', path) for path in MANIFEST['modulePaths'])
         and all(path.startswith('pkg/lux/h2transport/') for path in MANIFEST['http2Paths']), 'non-isolated layer')


def bind_event():
    active = git('rev-parse', 'HEAD')
    fields = ('GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'GITHUB_SHA', 'RUNNER_ENVIRONMENT')
    need(tuple(os.environ.get(key) for key in fields) == (REPO, 'push', REF, active, 'github-hosted'), 'wrong diagnostic event')
    need(git('show', '-s', '--format=%P', active) == SOURCE['D']['revision'], 'wrong diagnostic parent')
    return {'head': active, 'run': os.environ['GITHUB_RUN_ID'], 'attempt': os.environ['GITHUB_RUN_ATTEMPT']}


def route_for_cpu(cpu):
    return next((name for name, model in ROUTES.items() if model == cpu), None)


def route():
    event = bind_event()
    cpus = {line.split(':', 1)[1].strip() for line in Path('/proc/cpuinfo').read_text().splitlines()
            if line.startswith('model name')}
    slot = int(os.environ['SLOT'])
    need(len(cpus) == 1 and slot in SLOTS, 'unknown physical runner or slot')
    cpu = cpus.pop()
    target = route_for_cpu(cpu)
    if target is not None:
        need(run('uname', '-sm').strip() == b'Linux x86_64' and run('getconf', '_NPROCESSORS_ONLN').strip() == b'4'
             and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines(), 'wrong runner image')
    return event | {'slot': slot, 'cpu': cpu, 'target': target, 'matched': target is not None,
                    'bootID': Path('/proc/sys/kernel/random/boot_id').read_text().strip()}


def golden_line(package, leaf):
    return f'confirmed performance regression: github.com/light-speak/luxo/{package}/{leaf.removeprefix("Benchmark")} sec/op '


def raw_inventory(raw, leaves, cpu):
    package = ''
    result, models = Counter(), set()
    for line in raw.decode().splitlines():
        if line.startswith('pkg: '):
            package = line[5:].strip().removeprefix('github.com/light-speak/luxo/')
        elif line.startswith('cpu: '):
            models.add(line[5:].strip())
        elif line.startswith('Benchmark'):
            result[package, line.split()[0]] += 1
    need(models == {cpu} and result == Counter({(x['Package'], x['Name']): 10 for x in leaves}),
         'original leaf, count or physical CPU changed')


def verify_original(meta, raw, scope, record, module_only=False):
    run_id, attempt, arm = (record['run'], record['attempt'], 'M') if module_only else (
        MANIFEST['officialRun'], MANIFEST['officialAttempt'], 'D')
    identity = meta['workflow_run']
    need((meta['id'], meta['name'], meta['expired'], meta['size_in_bytes'], meta['digest'], identity['id'],
          identity['head_sha'], identity['repository_id']) ==
         (record['artifact'], f'performance-evidence-{scope}-{attempt}', False, len(raw), record['digest'], run_id,
          SOURCE[arm]['revision'], 1199679598) and 'sha256:' + digest(raw) == record['digest'], 'wrong official archive')
    with ZipFile(BytesIO(raw)) as archive:
        names = archive.namelist()
        need(len(names) == len(set(names)) and archive.testzip() is None, 'damaged official archive')
        read = archive.read
        need(read('benchmark-revisions.txt').decode().splitlines() ==
             [f"base_sha={SOURCE['A']['revision']}", f"tested_sha={SOURCE[arm]['revision']}"]
             and digest(read('benchmark-compile-profile.txt')) == MANIFEST['compileProfileSHA256'], 'wrong original inputs')
        env = read('benchmark-environment.txt').decode()
        need(all(f'"{field}": "{TOOLS[field]}"' in env
                 for field in ('GOVERSION', 'GOOS', 'GOARCH', 'GOAMD64', 'CGO_ENABLED')), 'wrong original toolchain')
        plan = json.loads(read('benchmark-confirmation-expected.json'))
        need(plan['Base'] == plan['Head'] and all(read(f'benchmark-{label}-gate.txt').startswith(b'performance gate passed:')
            for label in ('control','control-reversed')), 'invalid original same-binary controls')
        for phase, side in product(('confirmation', 'control'), ('base', 'head')):
            raw_inventory(read(f'benchmark-raw-{phase}-{side}.txt'), plan['Base'], record['cpu'])
        batch = read('benchmark-confirmation-batch.tsv').decode().splitlines()
        if module_only:
            need(any(row.startswith(f"pkg/lux/api\t{record['profile']}\t") for row in batch), 'wrong prior module-only profile')
            selected = [('pkg/lux/api', leaf) for leaf in record['confirmedLeaves']]
        else:
            need(batch == record['batch'], 'wrong original profile selector')
            selected = [(row['package'], row['leaf']) for row in record['confirmed']]
        lines = read('benchmark-gate.txt').decode().splitlines()
        findings = [line for line in lines if any(line.startswith(golden_line(pkg, name)) for pkg, name in selected)]
        need(len(findings) == len(selected), 'wrong selected original failures')
        if not module_only:
            need(sum(line.startswith('confirmed performance regression:') for line in lines) == len(findings),
                 'a current confirmed failure was omitted')
        return {'artifact': meta['id'], 'digest': meta['digest'], 'run': run_id, 'scope': scope,
                'cpu': record['cpu'], 'failures': findings, 'profiles': batch}


def original(scope, record, module_only=False):
    endpoint = f"{API}/artifacts/{record['artifact']}"
    return verify_original(json.loads(run('gh', 'api', endpoint)), run('gh', 'api', endpoint + '/zip'),
                           scope, record, module_only)


def harness(cpu):
    ref, capture = WORK / 'reference', WORK / 'harness'
    path = ref / 'scripts/diagnose-pr158-terminal/run.py'
    need(git('rev-parse', 'HEAD', cwd=ref) == GATE_COMMIT and digest(path.read_bytes()) == GATE_SHA
         and git('rev-parse', 'HEAD', cwd=capture) == HARNESS_COMMIT, 'wrong paired gate or native harness')
    gate = runpy.run_path(str(path))['qualification'].__globals__
    need(digest(gate['CAPTURE'].read_bytes()) == CAPTURE_SHA, 'wrong dependency capture tool')
    gate['CONFIG'] = {'profileSHA256': MANIFEST['compileProfileSHA256'], 'A': {'commit': SOURCE['A']['revision']}}
    return gate, gate['runtime'](cpu, capture / 'scripts/diagnose-pr83-amd')


def schedule():
    for block, index in product((1, 2), range(10)):
        offset = index % len(PAIRS)
        order = PAIRS[offset:] + PAIRS[:offset]
        if block == 2:
            order = order[::-1]
        sides = range(2) if (block + index) % 2 else (1, 0)
        for pair, side in product(order, sides):
            yield block, index + 1, pair, ('left', 'right')[side], pair[side]


def order_lines():
    fields = ['process\tblock\tpair\tcomparison\tside\tarm']
    return fields + ['\t'.join(map(str,(index,*row))) for index,row in enumerate(schedule(), 1)]


def materialize(work):
    arms = {}
    for role, source in SOURCE.items():
        path = work / role
        path.mkdir()
        with tarfile.open(fileobj=BytesIO(run('git', 'archive', source['revision']))) as tar:
            need(all((entry.isdir() or entry.isfile()) and not Path(entry.name).is_absolute()
                     and '..' not in Path(entry.name).parts for entry in tar.getmembers()), 'invalid source extraction path')
            tar.extractall(path, filter='data')
        (path / '.tmp').mkdir()
        run('sh', path / 'scripts/setup-modules.sh', path, cwd=path)
        arms[role] = path
    return arms


def stem(case):
    profile = case['profile']
    return case['package'].replace('/', '-') + ('' if profile == 'default' else '-' + profile)


def compile_case(gate, native, tools, go, work, arms, case, out):
    package, profile = case['package'], case['profile']
    roots = {leaf.split('/')[0].removesuffix('-2') for leaf in case['leaves']}
    pattern = '|'.join(sorted(roots | set(case.get('hotSymbols', ())) |
                              {r'h2transport[.].*(encodeResponseHead|lowerResponseHeaderName|execute|WriteHeader)'}))
    binaries = {}
    for role, source in arms.items():
        evidence, destination = out / role, work / f"{case['id']}-{role}"
        evidence.mkdir()
        destination.mkdir()
        env = os.environ | {'PATH': str(work/'wrapper') + os.pathsep + os.environ['PATH'],
                            'LUXO_WITNESS_REAL_GO': go, 'LUXO_WITNESS_PROFILE_LOG': str(evidence)}
        command = 'compile-performance-baseline' if role == 'A' else 'compile-performance'
        run(tools/'benchrun', command, source, destination, package, profile, env=env)
        binary = destination / (stem(case) + '.test')
        binaries[role] = binary
        inventory = native.sample(binary, source, package, case['selector'], '1x')
        native.inventory(inventory, case['leaves'], ROUTES[case['route']], package, one_iteration=True)
        (evidence/'inventory.raw').write_bytes(inventory)
        native.inspect_binary(go, binary, evidence, pattern, work)
    return binaries


def verify_compilation(read, case):
    selected, evidence = [], {}
    for role in SOURCE:
        suffix = f'{role}/{stem(case)}'
        selected.append(read(suffix + '.overlay.json'))
        dependencies = read(suffix + '.dependencies.tsv').decode().splitlines()
        prefixes = {line.split('\t',1)[0] for line in dependencies}
        info = read(f'{role}/buildinfo.txt')
        need(info.splitlines()[0].endswith(f": {TOOLS['GOVERSION']}".encode()) and all(f'\tbuild\t{name}={TOOLS[name]}\n'.encode() in info
             for name in ('GOOS','GOARCH','GOAMD64','CGO_ENABLED')), 'wrong linked Go compiler')
        elf = json.loads(read(f'{role}/elf.json'))
        need(set(elf) == {'fileSHA256','text','rodata'} and all(re.fullmatch('[0-9a-f]{64}',v) for v in elf.values()),
             'missing linked fingerprints')
        symbols = read(f'{role}/symbols.txt').decode()
        need(all(leaf.split('/')[0].removesuffix('-2') in symbols for leaf in case['leaves']), 'missing hot stock fixture')
        evidence[role] = {'elf':elf, 'h2InCompileDependencies': H2 in prefixes,
                          'linkedH2HotSymbols': [line.strip() for line in symbols.splitlines() if H2+'.' in line],
                          'updatedModuleDependencies': [line for line in dependencies if any(
                              f'\tgolang.org/x/{name}\t' in line for name in ('crypto','net','sync','sys','text'))]}
    need(len(set(selected)) == 1, 'changed original benchmark projection')
    return evidence


def sample(native, bins, arms, case, out):
    (out/'order.tsv').write_text('\n'.join(order_lines()) + '\n')
    for block, _, pair, side, role in schedule():
        raw = native.sample(bins[role], arms[role], case['package'], case['selector'], '200ms')
        native.inventory(raw, case['leaves'], ROUTES[case['route']], case['package'])
        with (out/f'{pair}-{block}.{side}.raw').open('ab') as stream:
            stream.write(raw)


def comparison(gate, native, arms, tools, expected, case, out, pair):
    left, right = pair
    directory = out / pair
    directory.mkdir()
    inputs = []
    for (alias, actual), block, side in product((('AA', left*2), ('HH', right*2), ('AH', pair)), (1,2), ('left','right')):
        suffix = f'-{block}.{side}.raw'
        path = directory / (alias + suffix)
        os.link(out / (actual + suffix), path)
        inputs.append(path)
    gate['CONFIG']['A']['commit'] = SOURCE[left]['revision']
    try:
        return gate['qualification'](native, tools, arms[right], directory, expected, case | {'timed':case['leaves']}, 120)
    finally:
        for path in inputs:
            path.unlink()


def execute(binding):
    bind_source()
    go = shutil.which('go')
    need(go is not None and not os.environ.get('GOMAXPROCS'), 'wrong compiler environment')
    env = json.loads(run(go, 'env', '-json', *TOOLS, *C_FLAGS, 'GOGCCFLAGS'))
    need(all(env[key] == val for key,val in (TOOLS | C_FLAGS).items()), 'wrong governed compiler inputs')
    gate, native = harness(binding['cpu'])
    cases = [case for case in MANIFEST['cases'] if case['route'] == binding['target']]
    for scope in sorted({scope for case in cases for scope in case['scopes']}):
        save(OUT/f'original-{scope}.json', original(scope, MANIFEST['scopes'][scope]))
    if binding['target'] == 'epyc7763':
        record = MANIFEST['previousModuleOnly']
        save(OUT/'module-only-history.json', original(record['scope'], record, True))
    save(OUT/'compiler.json', {'env':env,'goSHA256':digest(Path(go).read_bytes()),
                              'ccVersion':run(env['CC'],'--version').decode(), 'image':os.environ.get('ImageVersion')})
    results = {}
    with TemporaryDirectory(prefix='triage-', dir=WORK) as name:
        work = Path(name)
        arms = materialize(work)
        tools = gate['setup_tools'](go, arms['D'], work, OUT)
        for case in cases:
            out = OUT/case['id']
            out.mkdir()
            expected, selector = gate['expected'](tools, out, case | {'timed':case['leaves']})
            need(selector == case['selector'], 'changed exact confirmation selector')
            binaries = compile_case(gate, native, tools, go, work, arms, case, out)
            linkage = verify_compilation(lambda name: (out/name).read_bytes(), case)
            sample(native, binaries, arms, case, out)
            results[case['id']] = {'linkage':linkage,'pairs':{
                mode:comparison(gate,native,arms,tools,expected,case,out,mode) for mode in PAIRS[3:]}}
            save(out/'comparison.json', results[case['id']])
    need(binding == route(), 'runner changed during paired samples')
    save(OUT/'summary.json', {'route':binding,'source':SOURCE,'results':results,
                             'formalGateWaived':False,'scratchRemoved':True})


def verify_scope(archive, case, record, gate, native, compare_module_sections=True):
    def read(name):
        return archive.read(f"{case['id']}/{name}")
    need(read('order.tsv').decode().splitlines() == order_lines(), 'different sample schedule')
    need(json.loads(read('comparison.json')) == record, 'scope result and runner summary differ')
    for pair, block, side in product(PAIRS, (1,2), ('left','right')):
        native.inventory(read(f'{pair}-{block}.{side}.raw'), case['leaves'],
                         ROUTES[case['route']], case['package'], repeats=10)
    for role in SOURCE:
        native.inventory(read(f'{role}/inventory.raw'), case['leaves'], ROUTES[case['route']], case['package'], one_iteration=True)
    linkage = verify_compilation(read, case)
    need(linkage == record['linkage'] and record['pairs'].keys() == set(PAIRS[3:]), 'different retained scope evidence')
    controls, reds = [], {}
    for pair, result in record['pairs'].items():
        gate['validate_results'](case | {'timed':case['leaves']}, result)
        for name, code in result['gates'].items():
            log = read(f'{pair}/{name}.gate.txt').decode()
            need(('performance gate passed:' in log) if code == 0 else native.rejected_gate(log, name.split('-')[0]),
                 'archived gate and status differ')
            if name != 'AH-1.forward' and code:
                controls.append(f'{pair}/{name}')
        actual = re.findall(r'^confirmed performance regression: (\S+) (\S+) ',read(f'{pair}/AH-1.forward.gate.txt').decode(),re.M)
        need([list(failure) for failure in actual] == result['confirmed'], 'archived confirmed regression differs')
        if actual:
            reds[pair] = result['confirmed']
    evidence = {'controlFailures':controls, 'confirmed':reds, 'links':linkage}
    if compare_module_sections:
        evidence['moduleToProductCodeSectionsEqual'] = all(linkage['M']['elf'][part] == linkage['D']['elf'][part]
                                                           for part in ('text','rodata'))
    return evidence


def verify_slot(archive, route):
    summary = json.loads(archive.read('summary.json'))
    compiler = json.loads(archive.read('compiler.json'))
    need(compiler['ccVersion'] and compiler['image'] and all(
        compiler['env'][key] == value for key,value in (TOOLS | C_FLAGS).items()),
        'archived compiler environment differs')
    cases = {c['id']:c for c in MANIFEST['cases'] if c['route']==route['target']}
    need(summary['route']==route and summary['source']==SOURCE and summary['scratchRemoved']
         and summary['formalGateWaived'] is False and summary['results'].keys()==cases.keys()
         and digest(archive.read('compile-profile.txt'))==MANIFEST['compileProfileSHA256'], 'incomplete native evidence')
    need(not any(name.endswith(('.test','.elf','.exe')) for name in archive.namelist()), 'unexpected released test binary')
    gate, native = harness(route['cpu'])
    return {key:verify_scope(archive, case, summary['results'][key], gate, native) for key,case in cases.items()}


def summarize():
    event = bind_event()
    run_id, attempt = (event[key] for key in ('run','attempt'))
    items = json.loads(run('gh','api',f'{API}/runs/{run_id}/artifacts?per_page=100'))['artifacts']
    slots = []
    for slot in SLOTS:
        name = f'pr205-dependency-layer-{run_id}-{attempt}-slot-{slot}'
        matches = [meta for meta in items if meta['name']==name and not meta['expired']]
        need(len(matches)==1, f'no unique native slot {slot}')
        meta = matches[0]
        raw = run('gh','api',f"{API}/artifacts/{meta['id']}/zip")
        identity = meta['workflow_run']
        need((identity['id'],identity['head_sha'],identity['repository_id'],meta['size_in_bytes'],meta['digest']) ==
             (int(run_id),event['head'],1199679598,len(raw),'sha256:'+digest(raw)), 'wrong new native archive')
        with ZipFile(BytesIO(raw)) as archive:
            names = archive.namelist()
            need(len(names)==len(set(names)) and archive.testzip() is None, 'damaged native artifact')
            route = json.loads(archive.read('route.json'))
            target = route_for_cpu(route['cpu'])
            need(all(route[key]==value for key,value in event.items()) and route['slot']==slot
                 and route['target']==target and route['matched'] is (target is not None), 'native route differs')
            entry = {'route':route,'artifact':meta['id'],'digest':meta['digest']}
            if route['matched'] and 'summary.json' in names:
                entry['results'] = verify_slot(archive, route)
            if not route['matched']:
                need(names == ['route.json'], 'wrong physical CPU entered the timed path')
            slots.append(entry)
    need(len({entry['route']['bootID'] for entry in slots})==len(slots), 'reused benchmark host boot')
    valid = [entry for entry in slots if 'results' in entry and
             not any(result['controlFailures'] for result in entry['results'].values())]
    missing = sorted(set(ROUTES)-{entry['route']['target'] for entry in valid})
    invalid = [entry['route']['slot'] for entry in slots if entry['route']['matched'] and entry not in valid]
    red = {str(entry['route']['slot']):{case:result['confirmed'] for case,result in entry['results'].items()
                                      if any(pair in result['confirmed'] for pair in ('AD','MD'))}
           for entry in valid}
    red = {slot:cases for slot,cases in red.items() if cases}
    save(WORK/'summary.json', {'event':event,'source':SOURCE,'slots':slots,'missingRoutes':missing,
                              'invalidSlots':invalid,'productConfirmed':red,'formalGateWaived':False,
                              'separateScope':MANIFEST['separateScope']})
    need(not missing and not invalid and not red, 'native attribution is incomplete or the product comparison remains red')


def preflight():
    bind_source()
    actual = Counter((case['route'],case['package'],case['profile'],name) for case in MANIFEST['cases'] for name in case['leaves'])
    expected = Counter((route_for_cpu(scope['cpu']),item['package'],item['profile'],item['leaf'])
                       for scope in MANIFEST['scopes'].values() for item in scope['confirmed'])
    need(actual == expected and len(actual)==23 and len(MANIFEST['cases'])==11 and MANIFEST['separateScope']==['15'],
         'wrong exact failure grouping')
    inventory = Counter((block,pair,side) for block,_,pair,side,_ in schedule())
    need(len(inventory)==24 and set(inventory.values())=={10} and len(order_lines())==241, 'wrong sample counts')


def main():
    mode = sys.argv[1:]
    if mode == ['--preflight']:
        preflight()
        return
    if mode == ['--summarize']:
        WORK.mkdir(parents=True, exist_ok=True)
        summarize()
        return
    need(mode in ([], ['--probe']), 'unknown diagnostic mode')
    binding = route()
    OUT.mkdir(parents=True, exist_ok=True)
    if mode:
        save(OUT/'route.json', binding)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as stream:
            stream.write(f"matched={str(binding['matched']).lower()}\n")
        return
    need(binding['matched'] and binding == json.loads((OUT/'route.json').read_bytes()), 'unmatched or changed route')
    preflight()
    execute(binding)


if __name__ == '__main__':
    main()
