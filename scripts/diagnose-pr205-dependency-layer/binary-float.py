"""Qualify the exact Binary Float and Decimal candidates on one physical CPU model."""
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
import subprocess
import sys
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
WORK = ROOT / '.tmp/pr205-pr84-binary-float'
EVIDENCE = WORK / 'evidence'
PARENT = '00cc7c4f3b86e531a0c0f56c45f0da641c8d9388'
REF = 'refs/heads/diagnostics/pr205-pr84-binary-float'
NAME = 'pr205-pr84-binary-float'
CPU = 'AMD EPYC 7763 64-Core Processor'
PROFILE = 'api-non-identity'
PACKAGE = 'pkg/lux/api'
CODEC = 'pkg/lux/codec'
PAIRS = ('AA', 'HH', 'FF', 'AH', 'AF', 'HF')
LIST_DISPATCH = 'readBinaryListParam'
LEGACY_DISPATCH = 'readBinaryListParamBeforePayload'
ARRAY_HELPERS = ('readBinaryDecimalArray','readBinaryFloatArray','readBinaryStringArray')
LINKED_SYMBOLS = (LIST_DISPATCH, LEGACY_DISPATCH, *ARRAY_HELPERS)
CASES = json.loads((HERE/'float-manifest.json').read_bytes())
base = runpy.run_path(str(HERE/'run.py'))['execute'].__globals__
BEFORE = base['MANIFEST']
TOOLS = base['TOOLS']
need, run, git, digest, save = (base[x] for x in ('need', 'run', 'git', 'digest', 'save'))
ERRORS = (ValueError, RuntimeError, OSError, KeyError, BadZipFile, subprocess.SubprocessError)
TESTS = {
    PACKAGE: ('TestBinaryFloatListPayloadPreservesBitsAndExtent', 'TestReadBinaryFloatArrayBoundsAndFinite',
              'TestBinaryFloatListRejectsInvalidHeaderAndShortPayload', 'TestBinaryFloatRejectsNonFiniteRequestValues',
              'TestBinaryListPreflightsElementPayload', 'TestBinaryListPreflightKeepsItemValidation',
              'TestBinaryDecimalListPayloadPreservesValuesAndExtent', 'TestBinaryDecimalListPayloadRejectsInvalidElements',
              'TestBinaryTextListsPreserveNondecimalValues'),
    CODEC: ('TestFixed64', 'TestFixed64Short', 'TestFiniteFloatWireBoundaries', 'TestNonFiniteFloatReadersReject'),
}


def event():
    head = git('rev-parse', 'HEAD')
    keys = ('GITHUB_REPOSITORY', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'GITHUB_SHA', 'RUNNER_ENVIRONMENT')
    need(tuple(os.environ.get(key) for key in keys) == (base['REPO'], 'push', REF, head, 'github-hosted')
         and git('show', '-s', '--format=%P', head) == PARENT, 'wrong diagnostic event or parent')
    scripts = 'scripts/diagnose-pr205-dependency-layer/'
    files = {scripts+name for name in ('binary-float.py','float-manifest.json','float-product.patch.b64')}
    need(set(git('diff','--no-renames','--name-only',PARENT,head).splitlines())==files
         and all((ROOT/path).read_bytes()==run('git','--no-replace-objects','show',f'{head}:{path}') for path in files),
         'unexpected or uncommitted diagnostic files')
    return {'head':head, 'run':os.environ['GITHUB_RUN_ID'], 'attempt':os.environ['GITHUB_RUN_ATTEMPT']}


base.update(WORK=WORK, ROUTES={'epyc7763':CPU}, PAIRS=PAIRS, bind_event=event)


def load_scope(number):
    scope = CASES['scopes'][number]
    head = scope['stockHead']['revision'] if 'headPatch' not in scope else scope['headTree']
    source = {'A':scope['base'], 'H':{'revision':head, 'tree':scope['headTree']},
              'F':{'revision':scope['candidateTree'], 'tree':scope['candidateTree']}}
    leaves = [f'BenchmarkBinaryListPayload/{item}/count={count}/version={version}-2'
              for item, count, version in product(('Float', 'Decimal'), (0, 1, 128), (0, 1))]
    case = {'id':f'float-{number}-stock', 'route':'epyc7763', 'package':PACKAGE, 'profile':PROFILE,
            'leaves':leaves + scope['siblings'],
            'hotSymbols':[r'|'.join((*LINKED_SYMBOLS,'ReadFixed64'))]}
    original = scope['original']
    out = EVIDENCE / number
    base.update(SOURCE=source, TOOLS=TOOLS | {'GOVERSION':scope['go']}, OUT=out, MANIFEST=BEFORE | {
        'compileProfileSHA256':CASES['compileProfileSHA256'],
        'officialRun':original['run'], 'officialAttempt':original['attempt']})
    return scope, case, source, out


def patch_into(revision, spec, tree, index):
    patch = b64decode(b''.join((HERE/spec['file']).read_bytes().split()), validate=True)
    need(digest(patch) == spec['sha256'], 'source patch hash differs')
    path = index.with_suffix('.patch')
    path.write_bytes(patch)
    env = os.environ | {'GIT_INDEX_FILE':str(index)}
    call = lambda *args: run('git', '--no-replace-objects', *args, env=env).decode().strip()
    call('read-tree', revision)
    call('apply', '--cached', '--check', path)
    call('apply', '--cached', path)
    need(call('write-tree') == tree and git('diff', '--no-renames', '--name-only', revision, tree).splitlines()
         == spec['paths'] and git('diff', '--check', revision, tree) == '', 'unexpected product tree or scope')


def attach(scope):
    directories = []
    for arm in (scope['base'], scope['stockHead']):
        if 'checkout' not in arm:
            continue
        checkout = WORK / arm['checkout']
        need(git('rev-parse', 'HEAD', cwd=checkout) == arm['revision'] and
             git('rev-parse', 'HEAD^{tree}', cwd=checkout) == arm['tree'], 'wrong fetched source checkout')
        directory = Path(git('rev-parse', '--path-format=absolute', '--git-path', 'objects', cwd=checkout))
        need(directory == checkout/'.git/objects' and directory.is_dir(), 'wrong fetched Git objects directory')
        directories.append(str(directory))
    os.environ['GIT_ALTERNATE_OBJECT_DIRECTORIES'] = os.pathsep.join(directories)


def bind_source(scope, case, source, work):
    for arm in (scope['base'], scope['stockHead']):
        need(git('rev-parse', arm['revision'] + '^{tree}') == arm['tree'], 'wrong stock revision tree')
    if 'headPatch' in scope:
        patch_into(scope['stockHead']['revision'], scope['headPatch'], scope['headTree'], work/'head.index')
    patch_into(source['H']['revision'], CASES['product'], scope['candidateTree'], work/'float.index')
    for role, arm in source.items():
        revision = arm['revision']
        need(git('rev-parse', revision + '^{tree}') == arm['tree'], f'wrong linked source {role}')
        need(not any(Path(name).name == '.gitattributes'
                     for name in git('ls-tree', '-r', '--name-only', revision).splitlines()), 'source archive may omit files')
        fixtures = CASES['fixtures']
        if role != 'F':
            fixtures = fixtures | {'pkg/lux/api/binary.go':CASES['oldBinaryBlob'],
                                   'pkg/lux/api/binary_test.go':CASES['oldBinaryTestBlob']}
        need(all(git('rev-parse', f'{revision}:{path}') == blob for path, blob in fixtures.items()),
             f'wrong benchmark, fixture, or codec source {role}')
    need(set(scope['focus']) < set(case['leaves']) and len(set(case['leaves'])) == len(case['leaves'])
         and len(case['leaves']) == 12 + len(scope['siblings']), 'incomplete native leaf inventory')
    counts = Counter((block, pair, side) for block, _, pair, side, _ in base['schedule']())
    need(counts.keys() == set(product((1,2), PAIRS, ('left','right'))) and set(counts.values()) == {10},
         'wrong two-block paired schedule')


def original(scope, metadata=None, raw=None):
    entry = scope['original']
    old = base['SOURCE']
    base['SOURCE'] = old | {'D':entry['tested']}
    try:
        if metadata is None:
            return base['original'](entry['scope'], entry)
        return base['verify_original'](metadata, raw, entry['scope'], entry)
    finally:
        base['SOURCE'] = old


def verify_prior_native(meta, raw):
    prior = CASES['priorNative']
    summary = prior['summary']
    event = prior['event']
    identity = meta['workflow_run']
    need((meta['id'],meta['name'],meta['expired'],meta['size_in_bytes'],meta['digest'],
          identity['id'],identity['head_sha'],identity['repository_id']) ==
         (summary['artifact'],f"{NAME}-summary-{event['run']}-{event['attempt']}",False,len(raw),summary['digest'],
          int(event['run']),event['head'],1199679598) and 'sha256:'+digest(raw)==summary['digest'],
         'wrong earlier native summary')
    with ZipFile(BytesIO(raw)) as archive:
        need(archive.namelist()==['summary.json'] and archive.testzip() is None, 'invalid earlier native archive')
        receipt = json.loads(archive.read('summary.json'))
    need(receipt['event']==event and receipt['uniqueBoots'] and not receipt['artifactErrors']
         and receipt['formalGateWaived'] is False, 'wrong earlier run identity')
    need(set(receipt['scopes'])==set(CASES['scopes']) and all(
        state['valid'] and state['floatQualified'] and not state['allMeasuredQualified']
        for state in receipt['scopes'].values()), 'earlier measured regressions were omitted')
    matched = {}
    for slot in receipt['slots']:
        if slot['route']['matched']:
            route = slot['route']
            need(route['cpu']==CPU and all(route[field]==value for field,value in event.items()), 'wrong earlier CPU route')
            matched[str(route['slot'])] = {'artifact':slot['artifact'],'digest':slot['digest'],
                                          'confirmed':{name:result['native']['confirmed']
                                                       for name,result in slot['results'].items()}}
    need(matched==prior['slots'], 'earlier native failures or raw artifacts differ')
    return prior


def prior_native():
    endpoint = f"{base['API']}/artifacts/{CASES['priorNative']['summary']['artifact']}"
    return verify_prior_native(json.loads(run('gh','api',endpoint)), run('gh','api',endpoint+'/zip'))


def correctness(data):
    events = [json.loads(line) for line in data.splitlines() if line.startswith(b'{')]
    passed = {(row.get('Package'), row.get('Test')) for row in events if row.get('Action') == 'pass'}
    module = 'github.com/light-speak/luxo/'
    need(not any(row.get('Action') == 'fail' for row in events)
         and all((module+pkg, test) in passed for pkg, tests in TESTS.items() for test in (*tests, None)),
         'required Go race tests did not run and pass')


def run_quality(go, tree, out):
    tests = '|'.join(sorted({test for names in TESTS.values() for test in names}))
    with (out/'race.jsonl').open('xb') as stdout:
        subprocess.run([go,'test','-race','-json','-count=1','-run',f'^({tests})$',f'./{PACKAGE}',f'./{CODEC}'],
                       cwd=tree, stdout=stdout, stderr=subprocess.STDOUT, check=True)
    correctness((out/'race.jsonl').read_bytes())
    run(go, 'vet', f'./{PACKAGE}', f'./{CODEC}', cwd=tree)
    formatter = Path(go).with_name('gofmt')
    need(not run(formatter,'-s','-l',*CASES['product']['paths'],cwd=tree), 'candidate Go files need formatting')
    save(out/'quality.json', {'race':TESTS,'vet':[PACKAGE,CODEC],'formatted':CASES['product']['paths']})


def dependency_list(data):
    # Go links a checkout-specific first line and build identifier. Compare immutable module entries only.
    return [line for line in data.decode().splitlines() if line.startswith(('\tdep\t','\t=>\t'))]


def decoded_calls(body):
    return [match.group(1).rsplit('.',1)[-1] for match in re.finditer(r'\bCALL\s+(\S+)\(SB\)',body)]


def array_symbols(assembly, symbols, role):
    parsed = {}
    for body in re.split(r'(?m)^TEXT ',assembly)[1:]:
        key = body.split(maxsplit=1)[0].split('(SB)')[0].rsplit('.',1)[-1]
        if key in LINKED_SYMBOLS:
            need(key not in parsed and '\n' in body,'duplicate or empty Go disassembly')
            parsed[key] = body
    named = {}
    for line in symbols.splitlines():
        address, size, symbol_type, name = line.split(maxsplit=3)
        key = name.rsplit('.',1)[-1]
        if key in LINKED_SYMBOLS:
            need(key not in named and symbol_type.lower()=='t' and int(size)>0,'invalid ELF symbol')
            named[key] = {'address':address,'size':int(size)}
    need(set(parsed)==set(named)==set(LINKED_SYMBOLS),'missing Float or Decimal disassembly')
    current_calls = decoded_calls(parsed[LIST_DISPATCH])
    legacy_calls = decoded_calls(parsed[LEGACY_DISPATCH])
    need('readBinaryFloatArray' in current_calls and 'readBinaryFloatArray' in legacy_calls
         and 'readBinaryStringArray' in current_calls and 'readBinaryStringArray' in legacy_calls,
         'changed shared Float or String dispatch')
    need(('readBinaryDecimalArray' in current_calls)==(role=='F')
         and 'readBinaryDecimalArray' not in legacy_calls,'wrong Decimal dispatch route')
    return {name:entry | {'objdumpSHA256':digest(parsed[name].encode()),'calls':decoded_calls(parsed[name])}
            for name,entry in named.items()}


def link_witness(read):
    applied = {arm:dependency_list(read(f'{arm}/buildinfo.txt')) for arm in 'AHF'}
    need(applied['H'] and applied['H']==applied['F'],'candidate changed linked dependencies')
    paths = {}
    for arm in 'AHF':
        overlay = json.loads(read(f'{arm}/pkg-lux-api-api-non-identity.overlay.json'))
        need(overlay==CASES['linkedOverlay'],'stock API benchmark overlay differs')
        asm = read(f'{arm}/hot.txt').decode()
        need('BenchmarkBinaryListPayload' in asm,'missing Binary list benchmark')
        paths[arm] = array_symbols(asm,read(f'{arm}/symbols.txt').decode(),arm)
    return {'modules':applied,'symbols':paths}


def execute(number, binding):
    scope, case, source, out = load_scope(number)
    out.mkdir()
    attach(scope)
    go = shutil.which('go')
    wanted = base['TOOLS'] | base['C_FLAGS']
    need(go is not None and not os.environ.get('GOMAXPROCS'), 'wrong native compiler environment')
    env = json.loads(run(go,'env','-json',*wanted,'GOGCCFLAGS'))
    need(all(env.get(key)==value for key,value in wanted.items()), 'wrong native compiler inputs')
    save(out/'compiler.json', {'env':env,'goSHA256':digest(Path(go).read_bytes()),
                              'ccVersion':run(env['CC'],'--version').decode(),'image':os.environ['ImageVersion']})
    save(out/'original.json', original(scope))
    with TemporaryDirectory(prefix=f'float-{number}-',dir=WORK) as tmp:
        work = Path(tmp)
        bind_source(scope,case,source,work)
        gate, native = base['harness'](binding['cpu'])
        arms = base['materialize'](work)
        tools = gate['setup_tools'](go,arms['F'],work,out)
        run_quality(go,arms['F'],out)
        target = out/case['id']
        target.mkdir()
        expected, selector = gate['expected'](tools,target,case | {'timed':case['leaves']})
        selected = case | {'selector':selector}
        binaries = base['compile_case'](gate,native,tools,go,work,arms,selected,target)
        read = lambda name:(target/name).read_bytes()
        linkage = base['verify_compilation'](read,selected)
        save(target/'linked-paths.json',link_witness(read))
        base['sample'](native,binaries,arms,selected,target)
        result = {'linkage':linkage,'pairs':{pair:base['comparison'](
            gate,native,arms,tools,expected,selected,target,pair) for pair in PAIRS[3:]}}
        save(target/'comparison.json',result)
    need(base['route']()==binding,'host changed during timing')
    save(out/'summary.json', {'route':binding,'sources':source,'case':case,'result':result,
                              'patchSHA256':CASES['product']['sha256'],'scratchRemoved':True,'formalGateWaived':False,
                              'priorNativeSummarySHA256':CASES['priorNative']['summary']['digest']})


class ScopeArchive:
    def __init__(self, archive, number):
        self.archive = archive
        self.prefix = number + '/'

    def read(self, name):
        return self.archive.read(self.prefix + name)


def verify_scope_archive(archive, number, binding, official):
    scope, case, source, _ = load_scope(number)
    scoped = ScopeArchive(archive,number)
    report = json.loads(scoped.read('summary.json'))
    compiler = json.loads(scoped.read('compiler.json'))
    need(report['route']==binding and report['sources']==source and report['case']==case
         and report['scratchRemoved'] and report['formalGateWaived'] is False
         and report['patchSHA256']==CASES['product']['sha256']
         and report['priorNativeSummarySHA256']==CASES['priorNative']['summary']['digest'],
         'wrong archived source or scope')
    need(compiler['image'] and compiler['ccVersion'] and re.fullmatch('[0-9a-f]{64}',compiler['goSHA256'])
         and all(compiler['env'].get(key)==val for key,val in (base['TOOLS'] | base['C_FLAGS']).items()),
         'wrong archived compiler environment')
    need(digest(scoped.read('compile-profile.txt'))==CASES['compileProfileSHA256']
         and json.loads(scoped.read('original.json'))==official, 'wrong archived profile or strict evidence')
    correctness(scoped.read('race.jsonl'))
    expected_quality = {'race':{pkg:list(tests) for pkg,tests in TESTS.items()},'vet':[PACKAGE,CODEC],
                        'formatted':CASES['product']['paths']}
    need(json.loads(scoped.read('quality.json'))==expected_quality,'incomplete archived Go quality')
    read = lambda name:scoped.read(f"{case['id']}/{name}")
    paths = link_witness(read)
    need(json.loads(read('linked-paths.json'))==paths, 'different linked module or symbol evidence')
    gate, native = base['harness'](binding['cpu'])
    result = base['verify_scope'](scoped,case,report['result'],gate,native,compare_module_sections=False)
    return classify(case, scope['focus'], result) | {'linkedArrayPaths':paths['symbols']}


def classify(case, focus, result):
    names = {f'github.com/light-speak/luxo/{case["package"]}/{leaf.removeprefix("Benchmark")}' for leaf in focus}
    confirmed = result['confirmed']
    relevant = {pair: [row for row in confirmed.get(pair,[]) if row[0] in names] for pair in ('AF','HF')}
    neighbors = {pair: [row for row in confirmed.get(pair,[]) if row[0] not in names] for pair in ('AF','HF')}
    valid = not result['controlFailures']
    return {'valid':valid,'floatQualified':valid and not any(relevant.values()),
            'allMeasuredQualified':valid and not any(relevant.values()) and not any(neighbors.values()),
            'floatConfirmed':relevant,'neighborConfirmed':neighbors,'native':result}


def authenticate(meta, raw, binding, slot):
    identity = meta['workflow_run']
    need((identity['id'],identity['head_sha'],identity['repository_id'],meta['digest'],meta['size_in_bytes']) ==
         (int(binding['run']),binding['head'],1199679598,'sha256:'+digest(raw),len(raw)), 'wrong native archive')
    with ZipFile(BytesIO(raw)) as archive:
        names = archive.namelist()
        need(len(names)==len(set(names)) and archive.testzip() is None and
             not any(name.endswith(('.test','.elf','.exe')) for name in names), 'damaged native artifact')
        route = json.loads(archive.read('route.json'))
        target = base['route_for_cpu'](route['cpu'])
        need(all(route[key]==value for key,value in binding.items()) and route['slot']==slot
             and route['target']==target and route['matched'] is (target is not None), 'wrong physical route')
        need(route['matched'] or names==['route.json'], 'unmatched CPU entered native validation')
        return route


def read_slot(meta, binding, slot, originals):
    raw = run('gh','api',f"{base['API']}/artifacts/{meta['id']}/zip")
    route = authenticate(meta,raw,binding,slot)
    record = {'route':route,'artifact':meta['id'],'digest':meta['digest'],'results':{}}
    if route['matched']:
        with ZipFile(BytesIO(raw)) as archive:
            for number, receipt in originals.items():
                try:
                    need('error' not in receipt, receipt.get('error'))
                    record['results'][number] = verify_scope_archive(archive,number,route,receipt)
                except ERRORS as error:
                    record['results'][number] = {'valid':False,'error':str(error)}
    return record


def summarize():
    binding = event()
    run_id, attempt = (binding[key] for key in ('run','attempt'))
    items = json.loads(run('gh','api',f"{base['API']}/runs/{run_id}/artifacts?per_page=100"))['artifacts']
    originals = {}
    try:
        prior = prior_native()
    except ERRORS as error:
        prior = {'error':str(error)}
    for number in CASES['scopes']:
        scope, _, _, _ = load_scope(number)
        try:
            originals[number] = original(scope)
        except ERRORS as error:
            originals[number] = {'error':str(error)}
    slots, errors = [], {}
    for slot in base['SLOTS']:
        name = f'{NAME}-{run_id}-{attempt}-slot-{slot}'
        match = [m for m in items if m['name']==name and not m['expired']]
        try:
            need(len(match)==1,f'no unique native slot {slot}')
            slots.append(read_slot(match[0],binding,slot,originals))
        except ERRORS as error:
            errors[str(slot)] = str(error)
    unique = len({row['route']['bootID'] for row in slots}) == len(slots)
    reports = {}
    for number in originals:
        matches = [row for row in slots if row['route']['matched']]
        valid = [row['route']['slot'] for row in matches if row['results'][number]['valid']]
        rejected = [row['route']['slot'] for row in matches if not row['results'][number]['valid']]
        qualified = unique and bool(valid) and not rejected and not errors
        reports[number] = {'validSlots':valid,'invalidSlots':rejected,'valid':qualified,
                          'floatQualified':qualified and all(row['results'][number]['floatQualified'] for row in matches),
                          'allMeasuredQualified':qualified and all(
                              row['results'][number]['allMeasuredQualified'] for row in matches)}
    save(WORK/'summary.json', {'event':binding,'slots':slots,'artifactErrors':errors,'uniqueBoots':unique,
                              'original':originals,'priorNative':prior,'scopes':reports,'formalGateWaived':False})
    need('error' not in prior and all(report['allMeasuredQualified'] for report in reports.values()),
         'a Binary list diagnostic scope is incomplete, invalid, or has a confirmed regression')


def main():
    mode = sys.argv[1:]
    WORK.mkdir(parents=True,exist_ok=True)
    if mode==['--summarize']:
        summarize()
        return
    binding = base['route']()
    EVIDENCE.mkdir(exist_ok=True)
    if mode==['--probe']:
        save(EVIDENCE/'route.json',binding)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as out:
            out.write(f"matched={str(binding['matched']).lower()}\n")
        return
    need(len(mode)==1 and mode[0] in CASES['scopes'] and binding['matched'] and
         binding==json.loads((EVIDENCE/'route.json').read_bytes()), 'wrong scope or runner')
    execute(mode[0],binding)


if __name__ == '__main__':
    main()
