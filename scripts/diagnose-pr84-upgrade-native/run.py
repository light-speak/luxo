"""Qualify the exact WebSocket upgrade candidate on the original #84 profile."""
import gzip
import io
import json
import os
import re
import runpy
import shutil
import subprocess
import sys
import tarfile
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
from zipfile import BadZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr84-upgrade-native'
INPUTS = ROOT / '.tmp' / 'pr84-upgrade-inputs'
OUT = ROOT / '.tmp' / NAME
CORRECTNESS = OUT.with_name(NAME + '-correctness')
MANIFEST = json.loads((HERE / 'manifest.json').read_bytes())
CANDIDATE = MANIFEST['candidate']
SCOPE = MANIFEST['scope']
HEAD = '65a63709f25dc0584fd2bb208c179aa27878257b'
HEAD_TREE = 'a75b090f1454379212880947b11c2d2131735265'
PREVIOUS_DIAGNOSTIC = 'e773f42c646ae990f2d584b30c915a4bc6cc357f'
BASE = '645a7e50ba3f7333352d56925ab44aa6e78d349e'
CPU = 'Intel(R) Xeon(R) 6975P-C'
REPO = 'light-speak/luxo'
PACKAGE = 'pkg/lux/api'
SLOTS = range(1, 7)
SCRIPTS = f'scripts/diagnose-{NAME}'
WORKFLOW = f'.github/workflows/diagnose-{NAME}.yml'
FILES = {WORKFLOW, *(f'{SCRIPTS}/{name}' for name in ('run.py', 'manifest.json', 'candidate.patch.gz'))}
STOCK = '2953586a6d804693df32de36fdf1217421fca9d2'
PAIRING = '8e84f752aa367d2783d0b6d0b241e8eed79f98d1'
TESTS = ('TestWebSocketUpgradeHeaderVariants', 'TestWebSocketRejectedHandshakeReleasesConnectionSlot',
         'TestWSUpgradeViaHTTP')
VARIANTS = ('no_upgrade', 'h2c', 'short_token', 'wrong_equal_length', 'lowercase', 'mixed_case', 'uppercase',
            'spaces', 'protocol_list', 'repeated_headers', 'prefix', 'suffix', 'quoted', 'versioned',
            'unicode_case', 'unicode_equal_byte_length', 'missing_connection', 'wrong_connection',
            'connection_suffix', 'connection_suffix_no_ows', 'connection_suffix_tab_ows', 'connection_suffix_folded',
            'connection_repeated_suffix', 'connection_suffix_missing_comma', 'connection_suffix_extended',
            'connection_suffix_quoted', 'connection_suffix_with_h2c')
ERRORS = (BadZipFile, KeyError, ValueError, OSError, RuntimeError, subprocess.SubprocessError)


def need(ok, message):
    if not ok:
        raise RuntimeError(message)


def sha(data):
    return sha256(data).hexdigest()


def call(*args, cwd=ROOT, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env)


def git(*args, cwd=ROOT, env=None):
    return call('git', '--no-replace-objects', *args, cwd=cwd, env=env)


def write(path, data):
    with path.open('x') as file:
        json.dump(data, file, sort_keys=True, indent=2)
        file.write('\n')


def verify_diagnostic_inputs(revision, parent):
    need(parent == PREVIOUS_DIAGNOSTIC, 'wrong diagnostic follow-up parent')
    need(git('rev-parse', HEAD + '^{tree}').decode().strip() == HEAD_TREE, 'wrong PR product tree')
    changes = set(git('diff', '--no-renames', '--name-status', HEAD, revision).decode().splitlines())
    need(changes == {'A\t' + name for name in FILES}, 'wrong diagnostic input paths')
    repair = set(git('diff', '--no-renames', '--name-status', PREVIOUS_DIAGNOSTIC, revision).decode().splitlines())
    need(repair == {'M\t' + WORKFLOW, f'M\t{SCRIPTS}/run.py'}, 'unexpected diagnostic follow-up changes')
    need(all((ROOT / name).read_bytes() == git('show', f'{revision}:{name}') for name in FILES),
         'diagnostic input bytes differ from the checked-out revision')


def activation():
    revision = git('rev-parse', 'HEAD').decode().strip()
    names = ('GITHUB_SHA', 'GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF')
    need(tuple(os.environ[key] for key in names) == (revision, REPO, 'push', 'refs/heads/diagnostics/' + NAME),
         'wrong diagnostic provenance')
    verify_diagnostic_inputs(revision, git('show', '-s', '--format=%P', revision).decode().strip())
    return {'diagnostic': revision, 'run': int(os.environ['GITHUB_RUN_ID']),
            'attempt': int(os.environ['GITHUB_RUN_ATTEMPT'])}


def boot():
    return Path('/proc/sys/kernel/random/boot_id').read_text().strip()


def route():
    event = activation()
    models = {line.split(':', 1)[1].strip() for line in Path('/proc/cpuinfo').read_text().splitlines()
              if line.startswith('model name')}
    slot = int(os.environ['SLOT'])
    need(len(models) == 1 and slot in SLOTS and os.environ['RUNNER_ENVIRONMENT'] == 'github-hosted',
         'wrong hosted runner identity')
    cpu = models.pop()
    if cpu == CPU:
        need(call('uname', '-sm').strip() == b'Linux x86_64'
             and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines()
             and call('getconf', '_NPROCESSORS_ONLN').strip() == b'4', 'wrong original runner platform')
    return {**event, 'slot': slot, 'cpu': cpu, 'scope': SCOPE if cpu == CPU else None, 'boot': boot()}


def loader(checkout, revision, path, payloads, entry):
    need(git('rev-parse', 'HEAD', cwd=checkout).decode().strip() == revision
         and all(sha((checkout / path / name).read_bytes()) == digest for name, digest in payloads.items()),
         'published harness input differs')
    return runpy.run_path(str(checkout / path / 'run.py'))[entry].__globals__


def engines():
    stock = loader(INPUTS / 'stock', STOCK, 'scripts/diagnose-pr84-four-scope', {
        'run.py': '714323c7233ec9815f196bff122cf8af7026af692b886f55bf49be51e53cb827',
        'scopes.json': '8191f0ff3370d15c4df2db424a0481e2fe85cfd699aeee350676ed82031d0957',
    }, 'main')
    pairing = loader(INPUTS / 'pairing', PAIRING, 'scripts/diagnose-pr83-production', {
        'run.py': '0f22ff977664da7bffc6de05b5690b719c332ced7ad8f770607cfbcbfa34fd33',
    }, 'sample_case')
    stock.update(ROOT=ROOT, OUT=OUT)
    runtime, harness = stock['load_harness']()
    case = {**stock['CASES'][SCOPE], 'tests': list(TESTS)}
    stock['CASES'] = {SCOPE: stock['CASES'][SCOPE]}
    runtime['CONFIG'] = {**runtime['CONFIG'], 'cpu': CPU, 'A': {'commit': BASE}}
    pairing.update(BASE=BASE, HEAD=HEAD)
    stock['SOURCE']['C'] = {'basedOn': HEAD, 'tree': CANDIDATE['tree']}
    stock['TRACE_HASH']['C'] = stock['TRACE_HASH']['H']
    need(stock['SOURCE']['A']['sha'] == BASE and stock['SOURCE']['H'] == {'sha': HEAD, 'tree': HEAD_TREE}
         and case['cpu'] == CPU and stock['PACKAGE'] == PACKAGE and stock['PROFILE'] == 'api-non-identity',
         'published reference scope differs')
    return stock, pairing, runtime, harness, case


def replay(work, repository=ROOT, payload=None):
    patch = payload if payload is not None else gzip.decompress((HERE / 'candidate.patch.gz').read_bytes())
    need(sha(patch) == CANDIDATE['patchSHA256'], 'wrong WebSocket candidate patch SHA256')
    patch_file = work / 'candidate.patch'
    patch_file.write_bytes(patch)
    env = {**os.environ, 'GIT_INDEX_FILE': str(work / 'candidate.index')}
    git('read-tree', HEAD, cwd=repository, env=env)
    git('apply', '--cached', '--whitespace=error-all', str(patch_file), cwd=repository, env=env)
    git('diff', '--cached', '--check', HEAD, cwd=repository, env=env)
    revision = git('write-tree', cwd=repository, env=env).decode().strip()
    changed = git('diff', '--name-only', '--no-renames', HEAD, revision, cwd=repository).decode().splitlines()
    need(revision == CANDIDATE['tree'] and changed == CANDIDATE['paths'], 'wrong WebSocket product tree or file list')
    return revision


def archive_source(repository, revision, target):
    target.mkdir()
    with tarfile.open(fileobj=io.BytesIO(git('archive', revision, cwd=repository))) as archive:
        members = archive.getmembers()
        need(all((member.isfile() or member.isdir()) and not Path(member.name).is_absolute()
                 and '..' not in Path(member.name).parts and Path(member.name).name != '.gitattributes'
                 for member in members), 'unexpected source archive member')
        archive.extractall(target, members=members, filter='data')
    (target / '.tmp').mkdir()
    call('sh', target / 'scripts/setup-modules.sh', target, cwd=target)


def compiler(go, stock):
    values = json.loads(call(go, 'env', '-json', *stock['GO_ENV'], 'GOEXPERIMENT'))
    need(values == {**stock['GO_ENV'], 'GOEXPERIMENT': ''} and not os.environ.get('GOMAXPROCS'),
         'original Go, architecture or cgo settings differ')
    gcc, image = call(values['CC'], '--version').decode().strip(), os.environ['ImageVersion']
    need(gcc and image, 'missing runner compiler or image')
    return {'goEnv': values, 'image': image, 'cc': gcc, 'goSHA256': sha(Path(go).read_bytes())}


def run_correctness():
    event = activation()
    CORRECTNESS.mkdir(parents=True)
    go = shutil.which('go')
    need(go and call(go, 'env', 'GOVERSION', 'CGO_ENABLED').splitlines() == [b'go1.27.1', b'1'],
         'go1.27.1 with cgo is mandatory for the race test')
    with TemporaryDirectory(prefix=NAME + '-', dir=OUT.parent) as name:
        work = Path(name)
        revision = replay(work)
        candidate = work / 'C'
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        archive_source(ROOT, revision, candidate)
        commands = {
            'tests': (go, 'test', '-json', '-race', '-count=1', '-timeout=120s',
                      '-run', '^(' + '|'.join(TESTS) + ')$', './' + PACKAGE),
            'vet': (go, 'vet', './' + PACKAGE),
        }
        results = {}
        for label, args in commands.items():
            with (CORRECTNESS / (label + '.stdout')).open('xb') as out, \
                    (CORRECTNESS / (label + '.stderr')).open('xb') as err:
                results[label] = subprocess.run(args, cwd=candidate, stdout=out, stderr=err).returncode
    data = {'event': event, 'candidate': CANDIDATE, 'go': 'go1.27.1', 'race': True, 'results': results}
    write(CORRECTNESS / 'result.json', data)
    verify_correctness(lambda path: (CORRECTNESS / path).read_bytes(), event)


def verify_correctness(read, event):
    data = json.loads(read('result.json'))
    need(data == {'event': event, 'candidate': CANDIDATE, 'go': 'go1.27.1', 'race': True,
                  'results': {'tests': 0, 'vet': 0}}, 'candidate race tests or vet did not pass')
    rows = [json.loads(row) for row in read('tests.stdout').splitlines()]
    package = 'github.com/' + REPO + '/' + PACKAGE
    relevant = [row for row in rows if row.get('Package') == package]
    passed = {row.get('Test', '') for row in relevant if row['Action'] == 'pass'}
    expected = {'', *TESTS} | {TESTS[0] + '/' + name for name in VARIANTS}
    need(expected <= passed and not any(row['Action'] == 'fail' for row in rows),
         'missing named predicate or real handshake evidence')
    for name in ('tests.stderr', 'vet.stdout', 'vet.stderr'):
        read(name)
    return sorted(expected - {''})


def binding(stock, settings):
    return {**stock['bind'](SCOPE), 'profileOverlaySHA256': stock['OVERLAY_SHA'], 'compiler': settings,
            **MANIFEST, 'pairing': PAIRING, 'stockHarness': STOCK}


def compile_binaries(stock, runtime, harness, go, work, arms, case):
    inputs = [work / role / PACKAGE / case['fixture'] for role in arms]
    need(all(sha(path.read_bytes()) == case['fixtureSHA256'] for path in inputs), 'wrong stock benchmark fixture')
    need(len({(source / 'go.work').read_bytes() for source in arms.values()}) == 1, 'Go workspace differs')
    tools = stock['build_tools'](go, work, arms['H'], runtime)
    wrapper = work / 'wrapper/go'
    wrapper.parent.mkdir()
    shutil.copyfile(harness / 'go-capture.py', wrapper)
    wrapper.chmod(0o700)
    target = OUT / 'stock'
    target.mkdir()
    binaries = {role: stock['compile_arm'](runtime, go, tools, wrapper, work, role, source, target,
                                           case, 'stock', None)
                for role, source in arms.items()}
    return tools, binaries


def sample_groups(stock, pairing, runtime, tools, arms, binaries, case):
    hashes = {role: runtime['digest'](binary) for role, binary in binaries.items()}
    results = {}
    for group, leaves in stock['groups'](case).items():
        folder = OUT / group
        expected = stock['make_plan'](tools, folder, leaves)
        selection = SimpleNamespace(cpu=CPU, package=PACKAGE, leaves=leaves, selector=stock['selector'](leaves))
        record = pairing['sample_case'](runtime, tools, expected, selection, arms, binaries, folder)
        need({role: runtime['digest'](binary) for role, binary in binaries.items()} == hashes,
             'stock binaries changed between batches')
        results[group] = {**record, 'binarySHA256': hashes}
    return results


def run_native(stock, pairing, runtime, harness, case):
    row = route()
    need(row['scope'] == SCOPE and json.loads((OUT / 'route.json').read_bytes()) == row, 'not the routed original CPU')
    go = shutil.which('go')
    need(go, 'missing original Go launcher')
    settings = compiler(go, stock)
    write(OUT / 'binding.json', binding(stock, settings))
    (OUT / 'lscpu.json').write_bytes(call('lscpu', '--json'))
    baseline = INPUTS / 'baseline'
    need(git('rev-parse', 'HEAD', 'HEAD^{tree}', cwd=baseline).decode().splitlines() ==
         [BASE, stock['SOURCE']['A']['tree']], 'wrong official baseline source')
    with TemporaryDirectory(prefix=NAME + '-', dir=OUT.parent) as name:
        work = Path(name)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        arms = {role: work / role for role in stock['SOURCE']}
        revision = replay(work)
        for role, source in arms.items():
            repo, identifier = {'A': (baseline, BASE), 'H': (ROOT, HEAD), 'C': (ROOT, revision)}[role]
            archive_source(repo, identifier, source)
        tools, binaries = compile_binaries(stock, runtime, harness, go, work, arms, case)
        stock['verify_elf'](runtime, lambda path: (OUT / 'stock' / path).read_bytes(), case, 'stock')
        results = sample_groups(stock, pairing, runtime, tools, arms, binaries, case)
        need(row['boot'] == boot(), 'runner changed during physical sampling')
    write(OUT / 'result.json', {'route': row, 'groups': results, 'workRemoved': True})


def verify_sample(stock, pairing, runtime, case, archive, row):
    names = archive.namelist()
    need(not any(path.endswith(('.test', '.elf', '.exe')) for path in names), 'archived a whole verification binary')
    data = json.loads(archive.read('binding.json'))
    settings = data['compiler']
    need(data == binding(stock, settings) and settings['goEnv'] == {**stock['GO_ENV'], 'GOEXPERIMENT': ''}
         and settings['cc'] and settings['image'] and re.fullmatch('[0-9a-f]{64}', settings['goSHA256'])
         and sha(archive.read('compile-profile.txt')) == stock['PROFILE_SHA'], 'native build provenance differs')
    native = json.loads(archive.read('result.json'))
    need(native['route'] == row and native['workRemoved'] is True
         and native['groups'].keys() == stock['groups'](case).keys(), 'native result is incomplete')
    elf = stock['verify_elf'](runtime, lambda path: archive.read('stock/' + path), case, 'stock')
    name = stock['STEM'] + '.dependencies.tsv'
    dependencies = {tuple(stock['dependencies'](archive.read(f'stock/{role}/{name}'))) for role in elf}
    need(len(dependencies) == 1, 'candidate timed dependency closure differs')
    groups = {}
    hashes = {role: values['fileSHA256'] for role, values in elf.items()}
    for group, leaves in stock['groups'](case).items():
        result = native['groups'][group]
        expected_batch = f"{PACKAGE}\t{stock['PROFILE']}\t{stock['selector'](leaves)}\n".encode()
        need(result['binarySHA256'] == hashes and archive.read(group + '/batch.tsv') == expected_batch,
             'paired scope or binary identity differs')
        selection = SimpleNamespace(cpu=CPU, package=PACKAGE, leaves=leaves)
        groups[group] = pairing['verify_samples'](lambda path: archive.read(group + '/' + path),
                                                  runtime, selection, result)
    return {'groups': groups, 'elf': elf}


def summarize(stock, pairing, runtime, case):
    event = activation()
    run, attempt = event['run'], event['attempt']
    prefix = f'repos/{REPO}/actions/runs/{run}/artifacts?per_page=100'
    artifacts = json.loads(call('gh', 'api', prefix))['artifacts']
    entries, errors = [], []
    old, correctness = {}, {}

    def receive(name):
        matches = [meta for meta in artifacts if meta['name'] == name and not meta['expired']]
        need(len(matches) == 1, f'missing or repeated artifact {name}')
        meta, = matches
        return meta, stock['verify_zip'](meta, stock['get_artifact'](meta), run, event['diagnostic'])

    try:
        old = stock['official'](SCOPE)
    except ERRORS as error:
        errors.append({'official': str(error)})
    try:
        meta, archive = receive(f'{NAME}-correctness-{run}-{attempt}')
        correctness = {'id': meta['id'], 'digest': meta['digest']}
        with archive:
            correctness['tests'] = verify_correctness(archive.read, event)
        need(os.environ['CORRECTNESS_JOB_RESULT'] == 'success', 'the independent correctness job failed')
    except ERRORS as error:
        errors.append({'correctness': str(error)})
    for slot in SLOTS:
        try:
            meta, archive = receive(f'{NAME}-{run}-{attempt}-{slot}')
            with archive:
                row = json.loads(archive.read('route.json'))
                stock['verify_route'](row, event, slot)
                entry = {'route': row, 'id': meta['id'], 'digest': meta['digest']}
                entries.append(entry)
                if row['scope'] is None:
                    need(archive.namelist() == ['route.json'], 'wrong CPU entered original sampling')
                else:
                    if 'failure.json' in archive.namelist():
                        entry['failure'] = json.loads(archive.read('failure.json'))
                        raise RuntimeError(entry['failure']['error'])
                    entry['native'] = verify_sample(stock, pairing, runtime, case, archive, row)
        except ERRORS as error:
            errors.append({'slot': slot, 'error': str(error)})
    need_boots = {entry['route']['boot'] for entry in entries}
    if len(need_boots) != len(entries):
        errors.append({'runner': 'hosted boot ID reused'})
    matched = [entry for entry in entries if 'native' in entry]
    failed = {
        str(entry['route']['slot']): {f'{name}/{key}': code
            for name, sample in entry['native']['groups'].items() for key, code in sample['codes'].items() if code}
        for entry in matched
    }
    write(OUT.with_name(NAME + '-summary.json'), {
        'event': event, 'official': old, 'candidate': CANDIDATE, 'stockWitnesses': MANIFEST['stockWitnesses'],
        'previousDiagnostics': MANIFEST['previousDiagnostics'],
        f'scope{SCOPE}Passed': bool(matched and not errors and not any(failed.values())),
        'outsideScopeStillOpen': MANIFEST['outsideScopeStillOpen'], 'correctness': correctness,
        'routes': entries, 'errors': errors, 'failedCandidateOrSameSideGates': failed,
    })
    need(matched and not errors and not any(failed.values()),
         f'scope{SCOPE} unavailable on the original CPU or a candidate or same-side gate failed')


def main():
    args = sys.argv[1:]
    if args == ['--probe']:
        row = route()
        OUT.mkdir(parents=True)
        write(OUT / 'route.json', row)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as file:
            print(f"matched={str(row['scope'] is not None).lower()}", file=file)
        return
    if args == ['--correctness']:
        run_correctness()
        return
    stock, pairing, runtime, harness, case = engines()
    if args == ['--summarize']:
        summarize(stock, pairing, runtime, case)
        return
    need(not args, 'unknown diagnostic command')
    try:
        run_native(stock, pairing, runtime, harness, case)
    except ERRORS as error:
        write(OUT / 'failure.json', {'kind': type(error).__name__, 'error': str(error)})
        if isinstance(error, subprocess.CalledProcessError) and error.output:
            (OUT / 'failed-command.stdout').write_bytes(error.output)
        raise


if __name__ == '__main__':
    main()
