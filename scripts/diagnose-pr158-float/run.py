"""Verify the shared JSON number validator on the original PR 158 CPU."""
from base64 import b64decode
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
previous = HERE.parent / 'diagnose-pr158-terminal/run.py'
spec = importlib.util.spec_from_file_location('original', previous)
original = importlib.util.module_from_spec(spec)
spec.loader.exec_module(original)
require, run, git, save = original.require, original.run, original.git, original.save
root = original.ROOT
out = root / '.tmp/pr158-float-evidence'
parent = '2378686f6dffdf14949d9c8c8744b5c2dfc0eec4'
ref = 'refs/heads/diagnostics/pr158-float-validator'
product = 'fc77e9d93c4a335d87af8dd887095d4b6b6f19dd'
patch_sha = '7e6c51fa98e3866c8af156d376073db7dcd125284f916f3215520ca6041fac3f'
role = 'xeon6975p-c'
route = original.CONFIG['routes'][role]
package = 'pkg/lux/jsonutil'
paths = ['A\t.github/workflows/diagnose-pr158-float.yml', 'A\tscripts/diagnose-pr158-float/product.patch.b64',
         'A\tscripts/diagnose-pr158-float/run.py']


def case():
    item, = (row for row in route['cases'] if row['package'] == package and row['profile'] == 'default')
    require(len(item['inventory']) == 12 and item['timed'] == ['BenchmarkParseJSONFloat64/5e-324/after-2'],
            'changed original Float inventory')
    return dict(item, timed=item['inventory'])


def diagnostic_head():
    head = git(root, 'rev-parse', 'HEAD')
    require(os.environ['GITHUB_REPOSITORY'] == 'light-speak/luxo' and os.environ['GITHUB_SHA'] == head and
            os.environ['GITHUB_REF'] == ref and os.environ['GITHUB_EVENT_NAME'] == 'push' and
            git(root, 'show', '-s', '--format=%P', 'HEAD') == parent and
            git(root, 'diff', '--no-renames', '--name-status', parent, head).splitlines() == paths,
            'unexpected diagnostic source or event')
    return head


def bound():
    head = diagnostic_head()
    cpu = original.cpu_model(Path('/proc/cpuinfo').read_text())
    slot = int(os.environ['SLOT'])
    require(slot in (1, 2, 3, 4) and os.environ['RUNNER_KIND'] == 'github-hosted', 'wrong hosted witness slot')
    return {'cpu': cpu, 'slot': slot, 'head': head, 'run': int(os.environ['GITHUB_RUN_ID']),
            'attempt': int(os.environ['GITHUB_RUN_ATTEMPT']), 'matched': cpu == route['cpu'],
            'boot': Path('/proc/sys/kernel/random/boot_id').read_text().strip()}


def prepare(work):
    source = work / 'C'
    head = original.CONFIG['H']['commit']
    patch = b64decode((HERE / 'product.patch.b64').read_bytes().strip(), validate=True)
    require(original.sha(patch) == patch_sha, 'different Float candidate patch')
    run('git', 'clone', '--shared', '--no-checkout', original.CHECKOUT / 'H', source)
    run('git', '-C', source, 'checkout', '--detach', head)
    subprocess.run(['git', 'apply', '--index', '--whitespace=error-all', '-'], input=patch, check=True, cwd=source)
    require(git(source, 'write-tree') == product and git(source, 'diff', '--cached', '--name-only').splitlines() ==
            [package + '/jsonutil.go', package + '/jsonutil_test.go'], 'different Float candidate tree or paths')
    (source / '.tmp').mkdir()
    run('sh', source / 'scripts/setup-modules.sh', source, cwd=source)
    return source


def verify(go, source):
    env = dict(os.environ, GOWORK=str(source / 'go.work'))
    for name, args in {
        'race': ('test', '-race', '-cover', '-count=1', './' + package),
        'fuzz': ('test', '-run=^$', '-fuzz=^FuzzParseFloat64$', '-fuzztime=25s', '-parallel=2', './' + package),
        'vet': ('vet', './' + package),
    }.items():
        with (out / (name + '.log')).open('xb') as log:
            subprocess.run([go, *args], cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
    require(git(source, 'write-tree') == product and not git(source, 'diff', '--name-only'), 'product changed during correctness tests')


def execute(host):
    go = shutil.which('go')
    require(go is not None, 'missing original Go toolchain')
    original.validate_compiler(run(go, 'env', *original.FIELDS).decode().splitlines())
    witness = original.runtime(host['cpu'])
    original.OUT = out
    with TemporaryDirectory(prefix='pr158-float-', dir=out.parent) as temp:
        work = Path(temp)
        arms = original.materialize(work)
        tools = original.setup_tools(go, arms['H'], work)
        candidate = prepare(work)
        verify(go, candidate)
        results = {}
        for baseline in ('A', 'H'):
            target = out / (baseline + 'C')
            target.mkdir()
            results[baseline + 'C'] = original.stock(witness, go, tools, {'A': arms[baseline], 'H': candidate},
                                                       work, target, case())
        require(bound() == host, 'runner identity changed')
    require(not work.exists(), 'owned build scratch remains')
    save(out / 'result.json', {'route': host, 'tree': product, 'comparisons': results, 'scratchRemoved': True})
    require(all(not any(row['gates'].values()) for row in results.values()), 'candidate still fails original timing gate')


def summarize():
    head = diagnostic_head()
    run_id = int(os.environ['GITHUB_RUN_ID'])
    attempt = int(os.environ['GITHUB_RUN_ATTEMPT'])
    prefix = f'pr158-float-{run_id}-{attempt}-slot-'
    api = 'repos/light-speak/luxo/actions'
    pages = json.loads(run('gh', 'api', '--paginate', '--slurp', f'{api}/runs/{run_id}/artifacts?per_page=100'))
    artifacts = [a for page in pages for a in page['artifacts'] if a['name'].startswith(prefix)]
    require(sorted(a['name'] for a in artifacts) == [prefix + str(slot) for slot in (1, 2, 3, 4)], 'missing slot artifacts')
    witnesses, boots = [], set()
    for artifact in artifacts:
        bound_run = artifact['workflow_run']
        require(not artifact['expired'] and (bound_run['id'], bound_run['head_sha'], bound_run['repository_id']) ==
                (run_id, head, 1199679598), 'artifact belongs to another run')
        body = run('gh', 'api', f'{api}/artifacts/{artifact["id"]}/zip', timeout=60)
        require(len(body) == artifact['size_in_bytes'] and artifact['digest'] == 'sha256:' + original.sha(body),
                'mismatched witness archive')
        with ZipFile(io.BytesIO(body)) as archive:
            entries = archive.namelist()
            require(len(entries) == len(set(entries)) and archive.testzip() is None, 'corrupt witness archive')
            host = json.loads(archive.read('route.json'))
            require((host['run'], host['attempt'], host['head'], prefix + str(host['slot'])) ==
                    (run_id, attempt, head, artifact['name']) and host['matched'] == (host['cpu'] == route['cpu']) and
                    host['boot'] and host['boot'] not in boots, 'incorrect native witness identity')
            boots.add(host['boot'])
            if not host['matched']:
                require(entries == ['route.json'], 'unexpected result from an unmatched CPU')
                continue
            result = json.loads(archive.read('result.json'))
            require(result['route'] == host and result['tree'] == product and result['scratchRemoved'] and
                    set(result['comparisons']) == {'AC', 'HC'}, 'incomplete native result')
            for measured in result['comparisons'].values():
                original.validate_results(case(), measured)
            witnesses.append({'artifact': artifact['id'], 'digest': artifact['digest'], **result})
    save(out.parent / 'pr158-float-summary.json', {'matched': witnesses, 'candidate': product, 'formalGateRemains': True})
    require(witnesses and all(not any(row['gates'].values()) for w in witnesses for row in w['comparisons'].values()),
            'missing original CPU or original performance limit failed')


def main():
    original.validate_inputs()
    case()
    if sys.argv[1:] == ['--summarize']:
        summarize()
        return
    host = bound()
    if sys.argv[1:] == ['--probe']:
        out.mkdir(parents=True, exist_ok=False)
        save(out / 'route.json', host)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as log:
            print('matched=' + str(host['matched']).lower(), file=log)
        return
    require(not sys.argv[1:] and host['matched'] and json.loads((out / 'route.json').read_bytes()) == host,
            'missing original native route')
    execute(host)


if __name__ == '__main__':
    main()
