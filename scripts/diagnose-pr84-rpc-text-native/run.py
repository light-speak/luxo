"""Replay the remaining PR 84 RPC timing with the pinned three-way engine."""

from collections import Counter
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import runpy
import shutil
import sys
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr84-rpc-text-native'
WORK = ROOT / '.tmp' / NAME
INPUTS, OUT = WORK / 'inputs', WORK / 'evidence'
MANIFEST = json.loads((HERE / 'manifest.json').read_bytes())
SCOPES = MANIFEST['scopes'] | MANIFEST['supplemental']
BRANCH = 'refs/heads/diagnostics/' + NAME
PACKAGE = 'pkg/lux/rpc'
API = 'repos/light-speak/luxo/actions'
REPOSITORY = 1199679598
TESTS = ('TestRPCErrorDataDecoding', 'TestRPCErrorTextReusesExactCapacity', 'TestRPCErrorRejectsMalformedData')
C_ENV = {'CC': 'gcc', 'CXX': 'g++', 'CGO_CFLAGS': '-O2 -g', 'CGO_CPPFLAGS': '',
         'CGO_CXXFLAGS': '-O2 -g', 'CGO_FFLAGS': '-O2 -g', 'CGO_LDFLAGS': '-O2 -g', 'GOEXPERIMENT': ''}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(data):
    return sha256(data).hexdigest()


def load_engine(checkout):
    path = checkout / 'scripts/diagnose-pr143-rpc-native'
    entry = path / 'run.py'
    require(digest(entry.read_bytes()) == MANIFEST['engineSHA256'], 'wrong three-arm engine source')
    e = runpy.run_path(str(entry))['execute'].__globals__
    require(e['git'](checkout, 'rev-parse', 'HEAD') == MANIFEST['engine'], 'wrong three-arm engine revision')

    def fixture_bytes(case):
        data = (path / case['fixture']).read_bytes()
        require(digest(data) == case['fixtureSHA256'], 'wrong Unicode fixture')
        return data

    e.update(HERE=HERE, ROOT=ROOT, WORK=WORK, INPUTS=INPUTS, OUT=OUT, BRANCH=BRANCH, MANIFEST=MANIFEST, SCOPES=SCOPES,
             verify_compile_inputs=lambda read, stem: verify_compile_inputs(e, read, stem), fixture_bytes=fixture_bytes)
    return e


def verify_compile_inputs(e, read, stem):
    overlays = [read(f'{role}/{stem}.overlay.json') for role in 'AHC']
    require(all(digest(data) == MANIFEST['overlaySHA256'] for data in overlays), 'wrong stock RPC fixture overlay')
    rows = [e['dependency_rows'](read(f'{role}/{stem}.dependencies.tsv')) for role in 'AHC']
    require(rows[0] == rows[1] == rows[2], 'RPC candidate or control changed the dependency closure')


def archive_identity(meta, raw, run, head, sha):
    identity = meta['workflow_run']
    require((identity['id'], identity['head_sha'], identity['repository_id'], meta['expired'],
             meta['size_in_bytes'], meta['digest'], digest(raw)) ==
            (int(run), head, REPOSITORY, False, len(raw), 'sha256:' + sha, sha), 'wrong artifact identity')
    with ZipFile(BytesIO(raw)) as archive:
        require(len(archive.namelist()) == len(set(archive.namelist())) and archive.testzip() is None, 'damaged archive')


def verify_previous(meta, raw):
    before = MANIFEST['priorNative']
    require(meta['id'] == before['artifact']
            and meta['name'] == f"pr84-confirmed-leaves-{before['run']}-{before['attempt']}-{before['slot']}",
            'wrong previous witness')
    archive_identity(meta, raw, before['run'], before['diagnostic'], before['sha256'])
    case = SCOPES['07']
    cpu = MANIFEST['routes'][case['route']]
    with ZipFile(BytesIO(raw)) as archive:
        route = json.loads(archive.read('route.json'))
        require((route['boot'], route['cpu'], route['slot'], route['run'], route['attempt'], route['matched']) ==
                (before['boot'], cpu, before['slot'], str(before['run']), str(before['attempt']), True), 'wrong previous route')
        binding = json.loads(archive.read('binding.json'))
        require(binding['source'] == {'A': {'sha': MANIFEST['base'], 'tree': MANIFEST['baseTree']},
                                      'H': {'sha': MANIFEST['head'], 'tree': MANIFEST['headTree']}}
                and binding['overlaySHA256']['07'] == MANIFEST['overlaySHA256']
                and digest(archive.read('compile-profile.txt')) == MANIFEST['compileProfileSHA256'], 'wrong previous build inputs')
        result = json.loads(archive.read('result.json'))
        controls = {f'{pair}-{block}.{side}' for pair in ('AA', 'HH') for block in (1, 2) for side in ('forward', 'reverse')}
        codes = result['scopes']['07']['codes']
        require(result['route'] == route and result['scopes']['07']['processes'] == 120
                and codes == {**dict.fromkeys(controls, 0), 'AH-1.forward': 1}, 'previous gate was not qualified')
        gate = archive.read('07/samples/AH-1.forward.gate.txt').decode()
        name = f"github.com/light-speak/luxo/{PACKAGE}/{case['leaves'][0].removeprefix('Benchmark')}"
        require(gate.startswith(f'confirmed performance regression: {name} sec/op ') and
                f'confirmation {name} sec/op ' in gate, 'different previous timing failure')
        return gate


def compiler_record(e, go):
    values = json.loads(e['run'](go, 'env', '-json', *C_ENV, 'GOGCCFLAGS'))
    require(all(values[key] == value for key, value in C_ENV.items()), 'wrong formal C environment')
    compiler = e['run'](values['CC'], '--version').decode().strip()
    image = os.environ.get('ImageVersion')
    require(image and compiler, 'missing compiler or hosted image identity')
    return {'goEnv': values, 'ccVersion': compiler, 'runnerImageVersion': image}


def get_artifact(e, identity):
    url = f'{API}/artifacts/{identity}'
    return json.loads(e['run']('gh', 'api', url)), e['run']('gh', 'api', url + '/zip')


def execute(e, binding):
    require(binding['matched'], 'expected original 9V74 runner')
    gate, native = e['load_gate'](binding['cpu'])
    go = shutil.which('go')
    require(go is not None and not os.environ.get('GOMAXPROCS'), 'unexpected Go CPU configuration')
    compiler = e['run'](go, 'env', *gate.FIELDS).decode().splitlines()
    require(compiler == ['go1.27.1', *gate.COMPILER[1:]], 'wrong Go compiler flags')
    e['save'](OUT / 'compiler-settings.json', compiler_record(e, go))
    case = SCOPES['07']
    formal, archive = get_artifact(e, case['artifact'])
    e['save'](OUT / 'original.json', {'artifact': formal, 'gates': e['verify_original']('07', case, formal, archive)})
    before, archive = get_artifact(e, MANIFEST['priorNative']['artifact'])
    e['save'](OUT / 'previous.json', {'artifact': before, 'gate': verify_previous(before, archive)})

    with TemporaryDirectory(prefix='work-', dir=WORK) as scratch:
        work = Path(scratch)
        arms = e['materialize'](work)
        tools = gate.setup_tools(go, arms['H'], work, OUT)
        for arm in arms.values():
            (arm / '.tmp').mkdir()
            gate.run('sh', arm / 'scripts/setup-modules.sh', arm, cwd=arm)
        e['bind_candidate'](go, arms)
        e['save'](OUT / 'stock-text-inputs.json', e['stock_text_inputs'](arms))
        results = {}
        stock = OUT / '07'
        stock.mkdir()
        bins, results['07'] = e['sample_scope'](gate, native, tools, go, work, arms, case, stock)
        raw = OUT / '07-raw'
        raw.mkdir()
        _, results['07-raw'] = e['sample_scope'](gate, native, tools, go, work, arms, SCOPES['07-raw'], raw, bins)
        text = OUT / '07-text'
        text.mkdir()
        with e['install_fixture'](arms, SCOPES['07-text']):
            _, results['07-text'] = e['sample_scope'](gate, native, tools, go, work, arms, SCOPES['07-text'], text)
        tests = e['run'](bins['C'], '-test.v', '-test.run=^(' + '|'.join(TESTS) + ')$', '-test.count=1',
                         '-test.timeout=45s', cwd=arms['C'] / PACKAGE)
        verify_regression(tests)
        (OUT / 'regression.txt').write_bytes(tests)
    require(e['route']() == binding, 'runner changed during paired comparison')
    e['save'](OUT / 'summary.json', {'runner': binding, 'source': MANIFEST, 'toolchain': dict(zip(gate.FIELDS, compiler)),
                                    'scopes': results, 'formalGateWaived': False})
    require(all(result['sameBinaryControlsPassed'] and (pair == 'AH' or not result['gates']['AH-1.forward'])
                for comparison in results.values() for pair, result in comparison.items()),
            'same-binary control or candidate comparison failed')


def verify_regression(text):
    require(all(f'--- PASS: {test} (' in text.decode() for test in TESTS) and text.endswith(b'PASS\n'),
            'candidate correctness tests did not pass')


def verify_sample(e, archive, route):
    require(not any(path.endswith(('.test', '.elf', '.exe')) for path in archive.namelist()), 'archive contains full binaries')
    compiler = json.loads(archive.read('compiler-settings.json'))
    require(compiler['ccVersion'] and compiler['runnerImageVersion']
            and all(compiler['goEnv'].get(key) == value for key, value in C_ENV.items()), 'wrong sampled C flags')
    verify_regression(archive.read('regression.txt'))
    fixture = MANIFEST['stockTextFixture']
    require(json.loads(archive.read('stock-text-inputs.json')) == {
        'benchmarkSHA256': fixture['sha256'], 'unicodeOverride': {'label': '精度 café'},
        'rawNumber': fixture['rawNumber']}, 'wrong stock text branch inputs')
    order = ['process\tblock\tpair\tcomparison\tside\tarm']
    for index, (block, pair, comparison, side, role) in enumerate(e['read_schedule'](), 1):
        order.append(f"{index}\t{block}\t{pair}\t{comparison}\t{('left', 'right')[side]}\t{role}")
    for key, case in SCOPES.items():
        require(archive.read(f'{key}/order.tsv').decode().splitlines() == order, 'wrong archived timing order')
        for pair in e['PAIRS']:
            for block in (1, 2):
                for side in ('left', 'right'):
                    rows = archive.read(f'{key}/{pair}-{block}.{side}.raw').decode().splitlines()
                    require(Counter(row.split()[0] for row in rows if row.startswith('Benchmark')) ==
                            dict.fromkeys(case['leaves'], 10) and
                            {row[5:].strip() for row in rows if row.startswith('cpu: ')} == {route['cpu']},
                            'wrong archived timed benchmark inventory')
    return e['verify_slot'](archive, route)


def summarize(e):
    event = e['bind_event']()
    run, attempt = event['run'], event['attempt']
    entries = []
    assets = json.loads(e['run']('gh', 'api', f'{API}/runs/{run}/artifacts?per_page=100'))['artifacts']
    for slot in MANIFEST['slots']:
        matches = [meta for meta in assets if meta['name'] == f'{NAME}-{run}-{attempt}-slot-{slot}' and not meta['expired']]
        require(len(matches) == 1, 'missing or repeated diagnostic slot')
        meta, = matches
        raw = e['run']('gh', 'api', f"{API}/artifacts/{meta['id']}/zip")
        archive_identity(meta, raw, run, event['head'], digest(raw))
        with ZipFile(BytesIO(raw)) as archive:
            route = json.loads(archive.read('route.json'))
            target = e['target_for_cpu'](route['cpu'])
            require(all(route[key] == value for key, value in event.items()) and route['slot'] == slot
                    and route['target'] == target and route['matched'] is (target is not None), 'wrong hosted route')
            entry = {'route': route, 'artifact': meta['id'], 'digest': meta['digest']}
            if route['matched'] and 'summary.json' in archive.namelist():
                entry['result'] = verify_sample(e, archive, route)
            if not route['matched']:
                require(archive.namelist() == ['route.json'], 'nonmatching runner entered timing')
            entries.append(entry)
    require(len({item['route']['bootID'] for item in entries}) == len(entries), 'reused runner')
    matched = [item for item in entries if item['route']['matched']]
    failed = [item['route']['slot'] for item in matched if not item.get('result') or
              item['result']['failedControls'] or item['result']['confirmedRegressions']]
    WORK.mkdir(parents=True, exist_ok=True)
    e['save'](WORK / 'summary.json', {'event': event, 'source': MANIFEST, 'slots': entries,
                                    'missingCPU': not matched, 'failedSlots': failed})
    require(matched and not failed, '9V74 was unavailable or native controls or comparisons failed')


def main():
    mode = sys.argv[1:]
    require(mode in ([], ['--probe'], ['--summarize']), 'unknown diagnostic argument')
    e = load_engine(INPUTS / 'engine')
    if mode == ['--summarize']:
        summarize(e)
        return
    binding = e['route']()
    if mode == ['--probe']:
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as output:
            output.write(f"matched={str(binding['matched']).lower()}\n")
        return
    execute(e, binding)


if __name__ == '__main__':
    main()
