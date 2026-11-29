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
from zipfile import ZipFile

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / '.tmp/pr158-terminal-evidence'
CHECKOUT = ROOT / '.tmp/pr158-terminal-inputs'
HARNESS = ROOT / '.tmp/pr158-terminal-harness/scripts/diagnose-pr83-amd'
HARNESS_SHA = 'c01ed27ff3b3a361e86495611507a7f298bbda1fdbbcb9fa7144a2309e722eea'
HARNESS_MANIFEST_SHA = '0c12129c702cf833c79f9e8d3269d1cfb7171d7cd54b1b6255c63a0598bc09a0'
CAPTURE = INPUT.parent / 'diagnose-pr158/go-capture.py'
CAPTURE_SHA = 'b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9'
PARENT = '23725122e3b5fd45ab0ca5c1c175716b3711e445'
REF = 'refs/heads/diagnostics/pr158-terminal-layout'
WORKFLOW = '.github/workflows/diagnose-pr158-terminal-layout.yml'
SLOTS = set(range(1, 7))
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
    require(len({route['cpu'] for route in CONFIG['routes'].values()}) == 4,'expected four distinct native CPUs')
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
    script = Path(__file__).resolve().relative_to(ROOT).as_posix()
    require(git(ROOT, 'show', '-s', '--format=%P', active) == PARENT and
            git(ROOT, 'diff', '--no-renames', '--name-status', PARENT, active).splitlines() == [f'M\t{WORKFLOW}',f'M\t{script}'],
            'unexpected diagnostic parent or paths')
    return active


def cpu_model(cpuinfo):
    cpus = {line.split(':', 1)[1].strip() for line in cpuinfo.splitlines() if line.startswith('model name')}
    require(len(cpus) == 1, 'mixed or unknown CPU model')
    return cpus.pop()


def validate_compiler(observed):
    require(observed == COMPILER, 'wrong Go version, GOAMD64 or flags')


def cpu_role(cpu):
    return next((key for key,route in CONFIG['routes'].items() if route['cpu'] == cpu),None)


def route_guard():
    active = bind_event()
    slot = int(os.environ['SLOT'])
    cpu = cpu_model(Path('/proc/cpuinfo').read_text())
    role = cpu_role(cpu)
    require(os.environ.get('RUNNER_KIND') == 'github-hosted' and slot in SLOTS, 'expected hosted runner and assigned slot')
    result = {'slot':slot, 'role':role, 'cpu':cpu, 'matched':role is not None,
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


def setup_tools(go, head, work, evidence=OUT):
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
    (evidence/'compile-profile.txt').write_bytes(profile)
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


def stock(runtime, go, tools, arms, work, path, case, verify_elf=None):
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
        if verify_elf is not None:
            verify_elf(dest)
        binaries[role] = binary
    count = runtime.measure(arms,binaries,package,selector,names,path)
    return qualification(runtime,tools,arms['H'],path,plan,case,count)


def compare_csv(tools, csv, inputs):
    with csv.open('xb') as stats, csv.with_suffix('.warnings').open('xb') as warnings:
        subprocess.run([tools/'benchstat','-alpha','0.01','-filter','.unit:(sec/op OR B/op OR allocs/op)',
                        '-format','csv',f'base={inputs[0]}',f'head={inputs[1]}'],stdout=stats,stderr=warnings,check=True)


def confirmation_files(runtime, tools, path, expected_plan, case, csvs):
    primary = csvs[0]
    targets = path/'AH-confirmation-targets.tsv'
    targets.write_bytes(run(tools/'benchgate','--confirmation-targets',primary))
    if not targets.stat().st_size:
        return [primary]

    batch, plan = path/'AH-confirmation-batch.tsv', path/'AH-confirmation-expected.json'
    run(tools/'benchplan','--confirmation-plan',expected_plan,targets,batch,plan)
    run(tools/'benchplan','--verify-profile-batch','confirmation',plan,batch)
    selection = json.loads(plan.read_bytes())
    wanted = {row['Name'] for row in selection['Base']}
    require(selection['Base'] == selection['Head'] and wanted <= set(case['timed']) and
            all(row['Package'] == case['package'] for row in selection['Base']), 'invalid confirmation leaves')

    names = {name.encode() for name in wanted}
    halves = []
    for side in ('left','right'):
        raw = (path/f'AH-2.{side}.raw').read_bytes()
        runtime.inventory(raw,case['timed'],runtime.CONFIG['cpu'],case['package'],repeats=10)
        selected = b''.join(line for line in raw.splitlines(keepends=True)
                            if not line.startswith(b'Benchmark') or line.split(maxsplit=1)[0] in names)
        runtime.inventory(selected,wanted,runtime.CONFIG['cpu'],case['package'],repeats=10)
        narrowed, normal = path/f'AH-confirmation.{side}.raw', path/f'AH-confirmation.{side}.txt'
        narrowed.write_bytes(selected)
        run(tools/'benchplan','--normalize',narrowed,normal)
        halves.append(normal)
    run(tools/'benchplan','--verify',plan,*halves)
    confirmation = path/'AH-confirmation.forward.csv'
    compare_csv(tools,confirmation,halves)
    return [primary,confirmation]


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
                compare_csv(tools,csv,order)
                csvs.append(csv)
        groups, options = [[item] for item in csvs], []
        if pair == 'AH':
            files = confirmation_files(runtime,tools,path,expected_plan,case,csvs)
            groups = [files]
            options = ['--approved-costs',head/'scripts/benchgate/approved-costs.json','--base-sha',CONFIG['A']['commit']]
            if len(files) == 2:
                options.append('--targeted-confirmation')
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


def authenticate_artifact(meta, payload, active, run_id, attempt):
    prefix = f'pr158-terminal-{run_id}-{attempt}-slot-'
    suffix = meta['name'].removeprefix(prefix)
    origin = meta['workflow_run']
    require(meta['name'] == prefix+suffix and suffix in {str(slot) for slot in SLOTS} and not meta['expired'] and
            origin['id'] == int(run_id) and origin['head_sha'] == active and
            meta['size_in_bytes'] == len(payload) and meta['digest'] == 'sha256:'+sha(payload),
            'unexpected hosted slot artifact identity or digest')
    with ZipFile(io.BytesIO(payload)) as archive:
        names = archive.namelist()
        require(len(names) == len(set(names)) and archive.testzip() is None and 'route.json' in names,
                'invalid hosted slot archive')
        route = json.loads(archive.read('route.json'))
        status = json.loads(archive.read('status.json')) if 'status.json' in names else None
    require(route['slot'] == int(suffix), 'hosted receipt slot differs from artifact name')
    return {'id':meta['id'],'digest':meta['digest'],'route':route,'status':status}


def hosted_artifacts(active, run_id, attempt):
    api = 'repos/light-speak/luxo/actions'
    listing = json.loads(run('gh','api','--paginate','--slurp',f'{api}/runs/{run_id}/artifacts?per_page=100'))
    prefix = f'pr158-terminal-{run_id}-{attempt}-slot-'
    for page in listing:
        for meta in page['artifacts']:
            if meta['name'].startswith(prefix):
                payload = run('gh','api',f'{api}/artifacts/{meta["id"]}/zip',timeout=60)
                yield authenticate_artifact(meta,payload,active,run_id,attempt)


def aggregate(artifacts, active, run_id, attempt):
    seen, boots, roles, ids = set(),set(),set(),set()
    receipts, outcomes, incomplete = [],[],[]
    for artifact in artifacts:
        route, result = artifact['route'],artifact['status']
        slot, boot, role = route['slot'],route['bootID'],route['role']
        require(type(slot) is int and slot in SLOTS-seen and boot and boot not in boots and artifact['id'] not in ids and
                route['commit'] == active and route['run'] == run_id and route['attempt'] == attempt and
                role == cpu_role(route['cpu']) and route['matched'] == (role is not None),
                'wrong or duplicate hosted slot or boot receipt')
        seen.add(slot)
        boots.add(boot)
        ids.add(artifact['id'])
        receipts.append({'slot':slot,'bootID':boot,'cpu':route['cpu'],'role':role,'artifact':artifact['id'],'digest':artifact['digest']})
        if role is None:
            require(result is None,'unsupported CPU produced benchmark results')
            continue
        if result is None:
            incomplete.append(slot)
            continue
        cases = CONFIG['routes'][role]['cases']
        require(result['route'] == route and result['scratchRemoved'] and result['stockComplete'] and
                result['formalGateRemains'] is True and len(result['cases']) == len(cases) and result['openPG'] == CONFIG['openPG'],
                'incomplete stock evidence')
        for case,row in zip(cases,result['cases']):
            validate_results(case,row)
        if CONFIG['routes'][role]['production']:
            require(bool(result.get('ordinary')) != bool(result.get('ordinaryError')), 'missing ordinary application evidence')
        roles.add(role)
        outcomes.append({'slot':slot,'role':role,'bootID':boot,'cases':result['cases'],'ordinary':result.get('ordinary'),
                         'ordinaryError':result.get('ordinaryError')})
    return {'scope':'Targeted attribution only','formalGateRemains':True,'openPG':CONFIG['openPG'],
            'missingSlots':sorted(SLOTS-seen),'incompleteMatchedSlots':sorted(incomplete),
            'missingRoles':sorted(set(CONFIG['routes'])-roles),'routes':sorted(receipts,key=lambda row:row['slot']),
            'results':sorted(outcomes,key=lambda row:row['slot'])}


def qualification_passed(summary):
    return not (summary['missingSlots'] or summary['incompleteMatchedSlots'] or summary['missingRoles']) and all(
        not item['ordinaryError'] and all(not any(x['gates'].values()) for x in item['cases']) for item in summary['results'])


def summarize():
    active = bind_event()
    run_id, attempt = os.environ['GITHUB_RUN_ID'],os.environ['GITHUB_RUN_ATTEMPT']
    summary = aggregate(hosted_artifacts(active,run_id,attempt),active,run_id,attempt)
    save(ROOT/'.tmp/pr158-terminal-summary.json',summary)
    require(qualification_passed(summary),'missing CPU, failed same-side controls or strict result still red')


def main():
    validate_inputs()
    if sys.argv[1:] == ['--summarize']:
        summarize()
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
