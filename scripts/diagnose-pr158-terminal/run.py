"""Run exact stock PR 158 leaves and capture ordinary application linking."""

from hashlib import sha256
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / '.tmp/pr158-terminal-evidence'
CHECKOUT = ROOT / '.tmp/pr158-terminal-inputs'
HARNESS = ROOT / '.tmp/pr158-terminal-harness/scripts/diagnose-pr83-amd'
HARNESS_SHA = 'c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea'
HARNESS_MANIFEST_SHA = '0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0'
CAPTURE = INPUT.parent / 'diagnose-pr158/go-capture.py'
CAPTURE_SHA = 'b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9'
PARENT = '87023854f4b72ec8b8b68823337855aea02d3119'
REF = 'refs/heads/diagnostics/pr158-terminal-layout'
WORKFLOW = '.github/workflows/diagnose-pr158-terminal-layout.yml'
MANIFEST = INPUT / 'manifest.json'
MANIFEST_SHA = '0a8e5d8462e65b97e7e4ead2fef5afc45a7a67e45a4fdbfa9350c466deb76be2'
CONFIG = json.loads(MANIFEST.read_bytes())
FIELDS = ('GOVERSION', 'GOHOSTOS', 'GOHOSTARCH', 'GOOS', 'GOARCH', 'GOAMD64', 'CGO_ENABLED', 'GOFLAGS', 'GOTOOLCHAIN')
COMPILER = ['go1.27.4', 'linux', 'amd64', 'linux', 'amd64', 'v1', '1', '', 'local']
CONTROLS = {f'{side}-{block}.{direction}' for side in ('AA', 'HH') for block in (1, 2) for direction in ('forward', 'reverse')}
HOT = {
    'pkg/lux/api': r'readBinary(ListParam|DecimalArray)|configuredOriginPolicy|logRequest(Timing)?|handleWSTextOwned|invalidJSONUnicode|appendStrictManualQuote|parseWSEnvelopeBeforeUnicode|encodeRawJSONArray|StreamParams.*LookupFloat|RunAsyncTask|DispatchPreparedEvent|utf8\.Valid',
    'pkg/lux/jsonutil': r'ParseFloat64|strconv\.(atof64|ParseFloat)|encoding/json\.Valid',
    'pkg/lux/rpc': r'validateRPCErrorData|rpcJSONField|rpcErrorData.*AppendText',
    'pkg/lux/schema': r'LookupModel|BinaryScalar(List)?ToJSON|appendDecodedJSON|appendRawJSON',
    'pkg/lux/luvia': r'luvia\.Plan|SelectionMaskNested|SplitSelectionMask',
}
APP_HOT = r'main\.(main|routerJSON|schemaJSON|rpcJSON)|ParseFloat64|ParamFloat|LookupModel|JSONToBinary|BinaryScalarToJSON|encodeRawJSONArray|validateRPCErrorData|rpcErrorData.*AppendJSON'
PG_HOT = r'main\.main|pg\.(QueryRaw|bindArgument|validateDurationArgument|validateDurationList)|\.queryBound'


def require(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def sha(data):
    return sha256(data).hexdigest()


def file_sha(path):
    return sha(path.read_bytes())


def run(*args, cwd=ROOT, env=None, timeout=None):
    return subprocess.check_output(args, cwd=cwd, env=env, timeout=timeout)


def git(path, *args):
    return run('git', '--no-replace-objects', '-C', path, *args).decode().strip()


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def validate_inputs():
    require(file_sha(MANIFEST) == MANIFEST_SHA and file_sha(CAPTURE) == CAPTURE_SHA, 'changed diagnostic manifest or compiler capture')
    for name, digest in CONFIG['fileSHA256'].items():
        require(file_sha(INPUT / name) == digest, f'changed program source: {name}')
    require({key: [len(route['cases']), sum(len(case['timed']) for case in route['cases'])]
             for key, route in CONFIG['routes'].items()} == {
                 'xeon6975p-c': [5, 18], 'xeon8573c': [1, 1], 'epyc9v74': [1, 1], 'epyc7763': [3, 3]},
            'expected ten stock profiles and 23 timed leaves')
    for route in CONFIG['routes'].values():
        keys = set()
        for case in route['cases']:
            key = (case['package'], case['profile'])
            require(key not in keys and case['package'] in HOT and set(case['timed']) <= set(case['inventory']) and
                    len(set(case['inventory'])) == len(case['inventory']) and len(set(case['timed'])) == len(case['timed']),
                    'invalid timed/profile/inventory list')
            keys.add(key)
    require(len(CONFIG['openPG']) == 2 and all('/BoundDatabaseQuery/' in leaf for leaf in CONFIG['openPG']),
            'the two formal PG failures must remain open')


def bind_event():
    active = git(ROOT, 'rev-parse', 'HEAD')
    require(os.environ.get('GITHUB_REPOSITORY') == 'light-speak/luxo' and os.environ.get('GITHUB_EVENT_NAME') == 'push'
            and os.environ.get('GITHUB_REF') == REF and os.environ.get('GITHUB_SHA') == active, 'wrong diagnostic push')
    names = [WORKFLOW, *(f'{INPUT.relative_to(ROOT)}/{name}' for name in ('run.py', 'manifest.json', *CONFIG['fileSHA256']))]
    require(git(ROOT, 'show', '-s', '--format=%P', active) == PARENT and
            git(ROOT, 'diff', '--no-renames', '--name-status', PARENT, active).splitlines() == ['A\t'+name for name in sorted(names)],
            'unexpected diagnostic parent or paths')
    return active


def cpu_model(cpuinfo):
    cpus = {line.split(':', 1)[1].strip() for line in cpuinfo.splitlines() if line.startswith('model name')}
    require(len(cpus) == 1, 'mixed or unknown CPU model')
    return cpus.pop()


def validate_compiler(observed):
    require(observed == COMPILER, 'wrong Go version, GOAMD64 or flags')


def route_guard():
    active = bind_event()
    requested = os.environ['ROUTE']
    expected = CONFIG['routes'][requested]['cpu']
    cpu = cpu_model(Path('/proc/cpuinfo').read_text())
    require(os.environ.get('RUNNER_KIND') == 'github-hosted', 'expected hosted runner')
    result = {'role': requested, 'cpu': cpu, 'expectedCPU': expected, 'matched': cpu == expected,
              'commit': active, 'bootID': Path('/proc/sys/kernel/random/boot_id').read_text().strip(),
              'run': os.environ['GITHUB_RUN_ID'], 'attempt': os.environ['GITHUB_RUN_ATTEMPT']}
    if result['matched']:
        require(run('uname', '-sm').strip() == b'Linux x86_64' and run('getconf', '_NPROCESSORS_ONLN').strip() == b'4'
                and 'VERSION_ID="24.04"' in Path('/etc/os-release').read_text().splitlines(), 'wrong hosted runner image')
    OUT.mkdir(parents=True, exist_ok=True)
    receipt = OUT / 'route.json'
    if receipt.exists():
        require(json.loads(receipt.read_bytes()) == result, 'route changed after probe')
    else:
        save(receipt, result)
    return result


def sample(binary, source, package, selector, duration):
    return run(binary, '-test.run=^$', '-test.bench='+selector, '-test.benchmem', '-test.benchtime='+duration,
               '-test.count=1', '-test.cpu=2', cwd=source/package, timeout=180)


def runtime(cpu, directory=HARNESS):
    require(file_sha(directory/'run.py') == HARNESS_SHA and file_sha(directory/'manifest.json') == HARNESS_MANIFEST_SHA,
            'pinned paired harness differs')
    spec = importlib.util.spec_from_file_location('native_pairs', directory/'run.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    module.ROOT, module.CONFIG, module.sample = ROOT, {'cpu': cpu}, sample
    return module


def verify_role(checkout, role):
    info = CONFIG[role]
    require(git(checkout,'rev-parse','HEAD') == info['commit'] and git(checkout,'rev-parse','HEAD^{tree}') == info['tree'],
            f'unexpected source identity for {role}')
    require(git(checkout,'rev-parse','--show-toplevel') == str(checkout) and not git(checkout,'status','--porcelain'),
            f'benchmark checkout differs for {role}')
    require(not any(Path(name).name == '.gitattributes' for name in git(checkout,'ls-tree','-r','--name-only','HEAD').splitlines()),
            'candidate changes archive attributes')
    for name, digests in CONFIG['sourceSHA256'].items():
        require(file_sha(checkout/name) == digests[role], f'{role} hot source SHA differs: {name}')
    if role == 'H':
        require(git(checkout,'show','-s','--format=%P','HEAD').split() == info['parents'], 'wrong tested merge parents')


def materialize(work):
    arms = {}
    for role in ('A', 'H'):
        source = CHECKOUT/role
        verify_role(source, role)
        destination = work/role
        if role == 'A':
            run('git', 'clone', '--shared', '--no-checkout', source, destination)
            run('git', '-C', destination, 'checkout', '--detach', CONFIG[role]['commit'])
        else:
            destination.mkdir()
            with tarfile.open(fileobj=io.BytesIO(run('git','--no-replace-objects','-C',source,'archive','HEAD'))) as bundle:
                bundle.extractall(destination, filter='data')
        for name, digests in CONFIG['sourceSHA256'].items():
            require(file_sha(destination/name) == digests[role], f'{role} archived bytes differ: {name}')
        (destination/'.tmp').mkdir()
        run('sh', destination/'scripts/setup-modules.sh', destination, cwd=destination)
        arms[role] = destination
    return arms


def setup_tools(go, head, work):
    tools, wrapper, temp = work/'tools', work/'wrapper', work/'temp'
    for directory in (tools, wrapper, temp):
        directory.mkdir()
    shutil.copyfile(CAPTURE, wrapper/'go')
    (wrapper/'go').chmod(0o700)
    os.environ.update(TMPDIR=str(temp), GOTMPDIR=str(temp), GOCACHE=str(work/'go-cache'),
                      GOMODCACHE=str(work/'go-mod'), GOWORK='off')
    for name in ('benchrun', 'benchplan', 'benchgate'):
        run(go,'build','-o',tools/name,'./scripts/'+name,cwd=head)
    run(go,'install','golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70',
        cwd=head,env=os.environ|{'GOBIN':str(tools)})
    profile = run(tools/'benchrun','performance-profile')
    require(sha(profile) == CONFIG['profileSHA256'], 'original compile profile changed')
    (OUT/'compile-profile.txt').write_bytes(profile)
    return tools


def expected(tools, directory, case):
    package, profile, names = (case[key] for key in ('package','profile','timed'))
    plan, targets, batch, confirm = (directory/name for name in ('expected.json','targets.tsv','batch.tsv','confirmed.json'))
    keys = [{'Package':package,'Name':name} for name in names]
    save(plan, {'Base':keys,'Head':keys})
    targets.write_text(''.join(f'{package}\t{name}\n' for name in names))
    run(tools/'benchplan','--confirmation-plan',plan,targets,batch,confirm)
    run(tools/'benchplan','--verify-profile-batch','confirmation',confirm,batch)
    package_actual, profile_actual, selector = batch.read_text().strip().split('\t')
    require((package_actual,profile_actual) == (package,profile), 'formal benchmark profile was not preserved')
    return plan, selector


def check_elf(runtime, go, binary, target, pattern, work):
    runtime.inspect_binary(go,binary,target,pattern,work)
    info = (target/'buildinfo.txt').read_text().splitlines()
    require(info and re.search(r':\s+go1\.27\.4$',info[0]), f'wrong linked toolchain: {binary.name}')


def stock(runtime, go, tools, arms, work, path, case):
    plan, selector = expected(tools,path,case)
    package, profile, names = (case[key] for key in ('package','profile','timed'))
    stem = package.replace('/','-') + ('-'+profile if profile != 'default' else '')
    roots = sorted({name.split('/')[0].removesuffix('-2') for name in case['inventory']})
    inventory_selector = '^('+'|'.join(roots)+')$'
    binaries = {}
    for role, source in arms.items():
        dest = path/role
        dest.mkdir()
        link = work/('bins-'+path.name+'-'+role)
        env = os.environ | {'PATH':str(work/'wrapper')+os.pathsep+os.environ['PATH'], 'GOWORK':str(source/'go.work'),
                            'LUXO_WITNESS_REAL_GO':go, 'LUXO_WITNESS_PROFILE_LOG':str(dest)}
        operation = 'compile-performance-baseline' if role == 'A' else 'compile-performance'
        run(tools/'benchrun',operation,source,link,package,profile,env=env)
        binary = link/(stem+'.test')
        sample = runtime.sample(binary,source,package,inventory_selector,'1x')
        runtime.inventory(sample,case['inventory'],runtime.CONFIG['cpu'],package,one_iteration=True)
        (dest/'inventory.raw').write_bytes(sample)
        check_elf(runtime,go,binary,dest,'|'.join(roots+[HOT[package]]),work)
        binaries[role] = binary
    count = runtime.measure(arms,binaries,package,selector,names,path)
    return qualification(runtime,tools,arms['H'],path,plan,case,count)


def qualification(runtime, tools, head, path, expected_plan, case, count):
    statuses = {}
    for pair in ('AA','HH','AH'):
        csvs = []
        for block in (1,2):
            halves = []
            for side in ('left','right'):
                prefix = path/f'{pair}-{block}.{side}'
                raw, normal = prefix.with_suffix(f'.{side}.raw'), prefix.with_suffix(f'.{side}.txt')
                runtime.inventory(raw.read_bytes(),case['timed'],runtime.CONFIG['cpu'],case['package'],repeats=10)
                run(tools/'benchplan','--normalize',raw,normal)
                halves.append(normal)
            run(tools/'benchplan','--verify',expected_plan,*halves)
            for direction, order in ((('forward',halves),) if pair == 'AH' else (('forward',halves),('reverse',halves[::-1]))):
                csv = path/f'{pair}-{block}.{direction}.csv'
                with csv.open('xb') as stats,csv.with_suffix('.warnings').open('xb') as warnings:
                    subprocess.run([tools/'benchstat','-alpha','0.01','-filter','.unit:(sec/op OR B/op OR allocs/op)',
                                    '-format','csv',f'base={order[0]}',f'head={order[1]}'],stdout=stats,stderr=warnings,check=True)
                csvs.append(csv)
        groups = [csvs] if pair == 'AH' else [[item] for item in csvs]
        options = ['--approved-costs',head/'scripts/benchgate/approved-costs.json','--base-sha',CONFIG['A']['commit'],
                   '--targeted-confirmation'] if pair == 'AH' else []
        for files in groups:
            log = files[0].with_suffix('.gate.txt')
            with log.open('xb') as output:
                result = subprocess.run([tools/'benchgate',*options,*files],stdout=output,stderr=subprocess.STDOUT)
            data = log.read_text()
            require(result.returncode == 0 and 'performance gate passed:' in data or
                    result.returncode == 1 and runtime.rejected_gate(data,pair), f'invalid gate result: {log.name}')
            statuses[files[0].stem] = result.returncode
    confirmed = re.findall(r'^confirmed performance regression: (\S+) (\S+) ',(path/'AH-1.forward.gate.txt').read_text(),re.M)
    result = {'processes':count,'gates':statuses,'confirmed':confirmed}
    validate_results(case,result)
    return result


def validate_results(case, result):
    require(result['processes'] == 120 and result['gates'].keys() == CONTROLS|{'AH-1.forward'} and
            all(type(v) is int and v in (0,1) for v in result['gates'].values()), 'missing samples or gate comparisons')
    confirmed = [tuple(value) for value in result['confirmed']]
    leaves = {f'github.com/light-speak/luxo/{case["package"]}/{leaf.removeprefix("Benchmark")}' for leaf in case['timed']}
    require(len(confirmed) == len(set(confirmed)) and all(name in leaves and unit in ('sec/op','B/op','allocs/op') for name,unit in confirmed)
            and bool(confirmed) == bool(result['gates']['AH-1.forward']), 'unbound confirmed benchmark inputs')


def ordinary(runtime, go, arms, work):
    outcomes = {}
    for role, source in arms.items():
        env = os.environ | {'GOWORK':str(source/'go.work')}
        for name, pattern in (('production',APP_HOT),('query',PG_HOT)):
            app = work/(name+'.go')
            app.write_bytes((INPUT/(name+'.go.txt')).read_bytes())
            binary = work/(name+'-'+role)
            target = OUT/(name+'-'+role)
            target.mkdir()
            run(go,'build','-trimpath','-buildvcs=false','-o',binary,app,cwd=source,env=env)
            deps = run(go,'list','-deps','-f','{{.ImportPath}}\t{{join .GoFiles ","}}',app,cwd=source,env=env)
            require(b'_test.go' not in deps and b'\ntesting\t' not in deps,'ordinary driver linked benchmark code')
            (target/'dependencies.tsv').write_bytes(deps)
            check_elf(runtime,go,binary,target,pattern,work)
            if name == 'production':
                raw = run(binary,cwd=source,env=env,timeout=30)
                (target/'application.json').write_bytes(raw)
                outcome = json.loads(raw)
                require(outcome['floatBits'] == 1 and outcome['rawJSON'] == outcome['rpcJSON'] == '{"ok":true}' and
                        outcome['jsonWire'] and len(outcome['models']) == 4, 'ordinary application omitted required output')
                outcomes[role] = outcome
    require(outcomes['A'] == outcomes['H'], 'application results diverge')
    layouts = {name: {role: json.loads((OUT/(name+'-'+role)/'elf.json').read_bytes()) for role in ('A','H')}
               for name in ('production','query')}
    return {'output':outcomes['A'],'sameSemanticOutput':True,'applicationTiming':False, 'layouts':layouts,
            'pgDriverExecuted':False,'pgFormalLeavesStillOpen':CONFIG['openPG']}


def execute(route):
    go = shutil.which('go')
    require(go is not None,'missing Go')
    compiler = run(go,'env',*FIELDS).decode().splitlines()
    validate_compiler(compiler)
    witness = runtime(route['cpu'])
    binding = {'route':route,'sources':{role:CONFIG[role] for role in ('A','H')},
               'toolchain':dict(zip(FIELDS,compiler)),'goSHA256':file_sha(Path(go)), 'manifestSHA256':MANIFEST_SHA}
    (OUT/'lscpu.json').write_bytes(run('lscpu','--json'))
    binding['sourceMode'] = 'A checkout, H archive'
    save(OUT/'binding.json',binding)
    cases = CONFIG['routes'][route['role']]['cases']
    status = {'route':route,'cases':[],'stockComplete':False,'formalGateRemains':True,'openPG':CONFIG['openPG']}
    with TemporaryDirectory(prefix='pr158-terminal-',dir=OUT.parent) as tmp:
        work = Path(tmp)
        arms = materialize(work)
        tools = setup_tools(go,arms['H'],work)
        if CONFIG['routes'][route['role']]['production']:
            try:
                status['ordinary'] = ordinary(witness,go,arms,work)
            except (RuntimeError,OSError,ValueError,subprocess.SubprocessError) as error:
                status['ordinaryError'] = str(error)
        for index,case in enumerate(cases,1):
            path = OUT/f'{index:02d}'
            path.mkdir()
            result = stock(witness,go,tools,arms,work,path,case)
            status['cases'].append(result)
        status['stockComplete'] = True
    status['scratchRemoved'] = not work.exists()
    save(OUT/'status.json',status)
    require('ordinaryError' not in status and all(not any(row['gates'].values()) for row in status['cases']),
            'stock or ordinary diagnostic still has an unresolved result')


def summarize(directory):
    active = bind_event()
    seen, boots, outcomes, incomplete = set(), set(), [], []
    for receipt in sorted(directory.glob('*/route.json')):
        route = json.loads(receipt.read_bytes())
        key, boot = route['role'], route['bootID']
        require(key in CONFIG['routes'] and key not in seen and boot and boot not in boots and route['commit'] == active
                and route['run'] == os.environ['GITHUB_RUN_ID'] and route['attempt'] == os.environ['GITHUB_RUN_ATTEMPT']
                and route['expectedCPU'] == CONFIG['routes'][key]['cpu'] and route['matched'] == (route['cpu'] == route['expectedCPU']),
                'wrong or duplicate hosted route receipt')
        seen.add(key)
        boots.add(boot)
        status = receipt.with_name('status.json')
        if not route['matched'] or not status.exists():
            incomplete.append(key)
            continue
        result = json.loads(status.read_bytes())
        cases = CONFIG['routes'][key]['cases']
        require(result['route'] == route and result['scratchRemoved'] and result['stockComplete'] and
                len(result['cases']) == len(cases) and result['openPG'] == CONFIG['openPG'], 'incomplete stock evidence')
        for case,row in zip(cases,result['cases']):
            validate_results(case,row)
        if CONFIG['routes'][key]['production']:
            require(bool(result.get('ordinary')) != bool(result.get('ordinaryError')), 'missing ordinary application evidence')
        outcomes.append({'route':key,'cases':result['cases'],'ordinary':result.get('ordinary'),
                         'ordinaryError':result.get('ordinaryError')})
    incomplete.extend(sorted(set(CONFIG['routes'])-seen))
    summary = {'scope':'Targeted attribution only','formalGateRemains':True,'openPG':CONFIG['openPG'],
               'missingOrUnmatched':incomplete,'results':outcomes}
    save(ROOT/'.tmp/pr158-terminal-summary.json',summary)
    require(not incomplete and all(not item['ordinaryError'] and all(not any(x['gates'].values()) for x in item['cases'])
                                   for item in outcomes), 'missing CPU, failed same-side controls or strict result still red')


def main():
    validate_inputs()
    if sys.argv[1:2] == ['--summarize']:
        summarize(Path(sys.argv[2]))
        return
    route = route_guard()
    if sys.argv[1:] == ['--probe']:
        with open(os.environ['GITHUB_OUTPUT'],'a') as output:
            output.write(f'matched={str(route["matched"]).lower()}\n')
        return
    require(len(sys.argv) == 1 and route['matched'],'expected an exact matched route')
    execute(route)


if __name__ == '__main__':
    main()
