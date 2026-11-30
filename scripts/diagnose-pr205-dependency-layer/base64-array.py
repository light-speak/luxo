"""Qualify the exact Base64 array token change on the original EPYC 7763."""
from base64 import b64decode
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
from tempfile import TemporaryDirectory
from zipfile import ZipFile

INPUT = Path(__file__).resolve().parent
base = runpy.run_path(str(INPUT/'run.py'))['execute'].__globals__
need, git, run, digest, save = (base[key] for key in ('need','git','run','digest','save'))
ROOT = base['ROOT']
WORK = ROOT/'.tmp/pr205-base64-array'
OUT = WORK/'evidence'
PARENT = '87df8d5fa21b83aa680d3607cf2a4ff9f7f73772'
F_TREE = '93a119b42e728c8d984e6053aa5f384b083a320b'
PATCH = 'e940bd0561b8463550aca6adecbfe5fde0ec1cf7a8f27917224713df776bc072'
SOURCE = {'A': base['SOURCE']['A'],
          'H': {'revision':'d8c2fe595f5f9d1d8ab8650473205cdffae59e1e','tree':'9162222306720fc656edb94d3a6afee365fbbe36'},
          'F': {'revision':F_TREE,'tree':F_TREE}}
SCOPE = {'artifact':15349102304,'digest':'sha256:aee59d3e81a127681b3f0cac8875c716ea7596dfe0154ef0bc3b086adee091aa',
         'run':46356160751,'attempt':1,'cpu':'AMD EPYC 7763 64-Core Processor',
         'batch':['pkg/lux/api\tapi-canonical-json\t^BenchmarkCanonicalJSONBytes$/^escapedList128$/^decode$|'
                  '^BenchmarkCanonicalJSONBytes$/^list128$/^canonical$|^BenchmarkCanonicalJSONBytes$/^list128$/^decode$'],
         'confirmed':[{'package':'pkg/lux/api','leaf':'BenchmarkCanonicalJSONBytes/list128/decode-2'}]}
CASE = {'id':'epyc7763-base64-array-stock','route':'epyc7763','package':'pkg/lux/api','profile':'api-canonical-json',
        'leaves':[f'BenchmarkCanonicalJSONBytes/{name}/{operation}-2'
                  for name in ('empty','small','escaped','long72KB','escaped4096','list0','list1','list128','escapedList128')
                  for operation in ('decode','canonical')],
        'hotSymbols':[r'(decodeJSONBytesParam|jsonParamValue|ParseBase64|parseBase64|decodeShortPlainBase64)']}
PAIRS = ('AA','HH','FF','AH','AF','HF')
TOOLS = base['TOOLS'] | base['C_FLAGS']
FIXTURE = 'pkg/lux/api/binary_bench_test.go'
FIXTURE_BLOB = '5983133bb9d0b47625b0242f8ff35ee9b7c40afd'
PRODUCT = ('pkg/lux/jsonutil/scalar.go','pkg/lux/jsonutil/scalar_test.go')
ARRAY_TESTS = ('TestParseBase64ArrayTokenBoundaries','TestParseBase64ArrayTokenErrors')
QUALITY = {
    'reference-tests': ARRAY_TESTS,
    'race-tests': (*ARRAY_TESTS,'TestParseBase64','TestParseBase64PaddedQuantumBoundary','TestParseBase64Array',
                   'TestJSONBytesParametersRequireBase64Strings','TestJSONBytesParametersPreserveOwnedValues',
                   'TestJSONBytesParametersRejectIncompleteValues','TestJSONBytesParametersPreserveNullableAndMissing',
                   'TestJSONBytesListValuesAreIndependent','TestJSONBytesParametersPreserveCanonicalWire','TestJSONBytesListCountBoundary'),
    'generated-tests': ('TestGeneratedJSONInputReader',),
    'interop-tests': ('TestCompileFixture',),
    'fuzz-tests': ('FuzzJSONBase64Parameter',),
}


def event():
    head = git('rev-parse','HEAD')
    fields = ('GITHUB_REPOSITORY','GITHUB_EVENT_NAME','GITHUB_REF','GITHUB_SHA','RUNNER_ENVIRONMENT')
    need(tuple(os.environ.get(k) for k in fields) == (base['REPO'],'push',base['REF'],head,'github-hosted')
         and git('show','-s','--format=%P',head) == PARENT,'wrong diagnostic event or parent')
    return {'head':head,'run':os.environ['GITHUB_RUN_ID'],'attempt':os.environ['GITHUB_RUN_ATTEMPT']}


base.update(WORK=WORK,OUT=OUT,SOURCE=SOURCE,ROUTES={'epyc7763':SCOPE['cpu']},PAIRS=PAIRS,bind_event=event)


def attach_head():
    checkout = WORK/'head-source'
    h = SOURCE['H']
    need(git('rev-parse','HEAD',cwd=checkout) == h['revision'] and git('rev-parse','HEAD^{tree}',cwd=checkout) == h['tree'],
         'wrong fetched current PR head')
    directory = Path(git('rev-parse','--path-format=absolute','--git-path','objects',cwd=checkout))
    need(directory == checkout/'.git/objects' and directory.is_dir(), 'wrong fetched Git objects')
    os.environ['GIT_ALTERNATE_OBJECT_DIRECTORIES'] = str(directory)


def bind_source(index):
    patch = b64decode(b''.join((INPUT/'base64-array-product.patch.b64').read_bytes().split()),validate=True)
    need(digest(patch) == PATCH,'wrong Base64 candidate patch')
    h = SOURCE['H']['revision']
    applied = index.with_suffix('.patch')
    applied.write_bytes(patch)
    env = os.environ | {'GIT_INDEX_FILE':str(index)}
    run('git','--no-replace-objects','read-tree',h,env=env)
    run('git','--no-replace-objects','apply','--cached','--check',applied,env=env)
    run('git','--no-replace-objects','apply','--cached',applied,env=env)
    need(run('git','--no-replace-objects','write-tree',env=env).decode().strip() == F_TREE,'wrong F tree')
    need(tuple(git('diff','--no-renames','--name-only',h,F_TREE).splitlines()) == PRODUCT
         and git('diff','--check',h,F_TREE) == '', 'unexpected Base64 source scope')
    for key,arm in SOURCE.items():
        rev = arm['revision']
        need(git('rev-parse',rev+'^{tree}') == arm['tree'] and git('rev-parse',f'{rev}:{FIXTURE}') == FIXTURE_BLOB,
             f'wrong {key} tree or stock fixture')
        need(not any(Path(f).name == '.gitattributes' for f in git('ls-tree','-r','--name-only',rev).splitlines()),
             f'{key} may archive out a source file')
    need(git('show','-s','--format=%P',h) == base['MANIFEST']['source']['D']['revision'], 'wrong released D8 ancestry')
    expected = Counter((block,pair,side) for block,_,pair,side,_ in base['schedule']())
    need(set(expected)==set(product((1,2),PAIRS,('left','right'))) and set(expected.values())=={10},
         'unexpected native schedule')
    need(tuple(pair for pair in PAIRS if pair[0]!=pair[1]) == PAIRS[3:], 'cross-pair order disagrees with the pinned verifier')
    need(len(set(CASE['leaves'])) == 18 and SCOPE['confirmed'][0]['leaf'] in CASE['leaves'], 'wrong stock leaf inventory')


def authenticate_official():
    prior_source, prior_manifest = base['SOURCE'], base['MANIFEST']
    base['SOURCE'] = prior_source | {'D':SOURCE['H']}
    base['MANIFEST'] = prior_manifest | {'officialRun':SCOPE['run'],'officialAttempt':SCOPE['attempt']}
    try:
        return base['original']('15',SCOPE)
    finally:
        base.update(SOURCE=prior_source,MANIFEST=prior_manifest)


def test_results(data, required):
    events = [json.loads(line) for line in data.splitlines() if line.startswith(b'{')]
    need(events and not any(row.get('Action')=='fail' for row in events), 'Go test evidence contains a failure')
    passed = {row['Test'] for row in events if row.get('Action')=='pass' and 'Test' in row}
    need(set(required) <= passed, 'a required Go correctness test did not pass')
    return sorted(required)


def correctness(go, arms, work):
    h,f = arms['H'],arms['F']
    overlay = work/'reference-tests.json'
    save(overlay,{'Replace':{str(h/PRODUCT[1]):str(f/PRODUCT[1])}})
    coverage = OUT/'race-coverage.out'
    commands = {
        'reference-tests':(h,['test','-json','-count=1',f'-overlay={overlay}','-run','^TestParseBase64ArrayToken','./pkg/lux/jsonutil']),
        'race-tests':(f,['test','-json','-race','-count=1','-timeout=240s',f'-coverprofile={coverage}',
                         './pkg/lux/jsonutil','./pkg/lux/api']),
        'generated-tests':(f,['test','-json','-count=1','-timeout=300s','-run','^TestGeneratedJSONInputReader$','./pkg/codegen']),
        'interop-tests':(f,['test','-json','-count=1','-timeout=300s','-run','^TestCompileFixture$','./tests/sdk-interop']),
        'fuzz-tests':(f,['test','-json','-run=^$','-fuzz=^FuzzJSONBase64Parameter$','-fuzztime=1000x','-parallel=1','./pkg/lux/api']),
    }
    for key,(arm,args) in commands.items():
        with (OUT/f'{key}.jsonl').open('xb') as out:
            subprocess.run([go,*args],cwd=arm,env=os.environ | {'GOWORK':str(arm/'go.work')},
                           stdout=out,stderr=subprocess.STDOUT,check=True,timeout=420)
        test_results((OUT/f'{key}.jsonl').read_bytes(),QUALITY[key])
    packages = ('./pkg/lux/jsonutil','./pkg/lux/api','./pkg/codegen','./tests/sdk-interop')
    with (OUT/'vet.log').open('xb') as output:
        subprocess.run([go,'vet',*packages],cwd=f,env=os.environ | {'GOWORK':str(f/'go.work')},stdout=output,
                       stderr=subprocess.STDOUT,check=True,timeout=300)
    save(OUT/'vet.json',{'packages':packages,'exit':0,'tree':F_TREE,
                         'logSHA256':digest((OUT/'vet.log').read_bytes())})
    gofmt = Path(go).with_name('gofmt')
    need(run(gofmt,'-s','-l',*PRODUCT,cwd=f)==b'', 'candidate formatting differs')
    save(OUT/'correctness.json',verified_correctness(lambda name:(OUT/name).read_bytes()))


def verified_correctness(read):
    report = {k:test_results(read(f'{k}.jsonl'),tests) for k,tests in QUALITY.items()}
    cover = read('race-coverage.out')
    need(cover.startswith(b'mode: atomic\n') and all(
         b'github.com/light-speak/luxo/pkg/lux/'+pkg+b'/' in cover for pkg in (b'jsonutil',b'api')),
         'missing scoped race coverage')
    vet = json.loads(read('vet.json'))
    need(vet == {'packages':['./pkg/lux/jsonutil','./pkg/lux/api','./pkg/codegen','./tests/sdk-interop'],
                 'exit':0,'tree':F_TREE,'logSHA256':digest(read('vet.log'))},'incomplete Go vet evidence')
    return {'tests':report,'coverageSHA256':digest(cover),'vet':vet}


def normalized_deps(raw):
    rows = raw.splitlines(keepends=True)
    test_main = b'github.com/light-speak/luxo/pkg/lux/api.test'
    prefix = test_main + b'\tgithub.com/light-speak/luxo\t\t'
    need(rows and rows[-1].startswith(prefix) and sum(row.partition(b'\t')[0]==test_main for row in rows)==1,
         'unexpected generated Go test-main record')
    path = rows[-1][len(prefix):]
    cache = re.fullmatch(rb'(/home/runner/work/luxo/luxo/\.tmp/pr205-base64-array/base64-[a-z0-9_]{8}/go-cache)/'
                         rb'([0-9a-f]{2})/([0-9a-f]{64})-d\n',path)
    need(cache is not None and cache[2]==cache[3][:2],'unexpected generated cache binding')
    return b''.join(rows[:-1])+prefix+b'<generated-test-main>\n',cache[1]


def trim_guard(decoder):
    trim = re.findall(r'(?m)^.*?\b(0x[0-9a-f]+)\s+[0-9a-f]+\s+CALL bytes\.Trim\(SB\)',decoder)
    branches = re.findall(r'(?m)^.*TEST[LB] DI, DI[^\n]*\n[^\n]*?\b(0x[0-9a-f]+)\s+[0-9a-f]+\s+JNE (0x[0-9a-f]+)',decoder)
    if len(trim)!=1:
        return None
    bypass = [(start,end) for start,end in branches if int(start,16)<int(trim[0],16)<int(end,16)]
    if len(bypass)!=1:
        return None
    return {'trim':trim[0],'validatedBranch':bypass[0][0],'validatedTarget':bypass[0][1]}


def implementation(read):
    stem = base['stem'](CASE)
    graphs = [normalized_deps(read(f'{r}/{stem}.dependencies.tsv')) for r in 'HF']
    modules = [[row for row in read(f'{r}/buildinfo.txt').splitlines() if row.startswith(b'\tdep\t')] for r in 'HF']
    need(graphs[0] == graphs[1] and modules[0] and modules[0] == modules[1], 'candidate dependency graph changed')
    result = {}
    for arm in SOURCE:
        hot = read(f'{arm}/hot.txt').decode()
        heads = re.split(r'(?m)^TEXT ',hot)
        sections = {s.split(maxsplit=1)[0]:s for s in heads if s.strip()}
        def block(name):
            offsets = [content for symbol,content in sections.items() if symbol.endswith('.'+name+'(SB)')]
            need(len(offsets)==1,f'{arm}: missing compiled {name}')
            return offsets[0]
        array, decoder = block('ParseBase64Array.func1'),block('parseBase64')
        decode_call = 'CALL github.com/light-speak/luxo/pkg/lux/jsonutil.parseBase64(SB)'
        public_call = 'CALL github.com/light-speak/luxo/pkg/lux/jsonutil.ParseBase64(SB)'
        api = block('decodeJSONBytesParam')
        guard = trim_guard(decoder)
        need(decode_call in array and 'CALL bytes.Trim(SB)' in decoder,
             f'{arm}: missing expected array decoder or scalar trim')
        if arm=='F':
            need(decode_call in api and public_call not in api and guard is not None,
                 'candidate did not preserve the inlined scalar wrapper and skip trim for validated tokens')
        result[arm] = {'arrayCallbackSHA256':digest(array.encode()),'decoderSHA256':digest(decoder.encode()),
                       'scalarDirectCall':decode_call in api,'arrayTrimBypass':guard}
    return {'hot':result,'graphSHA256':digest(graphs[0][0]),'linkedModulesSHA256':digest(b'\n'.join(modules[0]))}


def verified_compiler():
    go = shutil.which('go')
    need(go is not None and not os.environ.get('GOMAXPROCS'),'wrong native Go environment')
    compiler = json.loads(run(go,'env','-json',*TOOLS,'GOGCCFLAGS'))
    need(all(compiler[k]==v for k,v in TOOLS.items()),'wrong native compiler')
    save(OUT/'compiler.json',{'env':compiler,'goSHA256':sha256(Path(go).read_bytes()).hexdigest(),
                              'image':os.environ.get('ImageVersion'),'ccVersion':run(compiler['CC'],'--version').decode()})
    return go


def execute_correctness():
    binding = event()
    attach_head()
    go = verified_compiler()
    with TemporaryDirectory(prefix='correctness-',dir=WORK) as temp:
        work = Path(temp)
        bind_source(work/'inputs.index')
        correctness(go,base['materialize'](work),work)
    save(OUT/'correctness-source.json',{'event':binding,'sources':SOURCE,'patchSHA256':PATCH,
                                        'artifactsVerified':verified_correctness(lambda name:(OUT/name).read_bytes()),
                                        'scratchRemoved':True,'benchmarkSamples':0})


def execute(binding):
    attach_head()
    go = verified_compiler()
    save(OUT/'original-15.json',authenticate_official())
    with TemporaryDirectory(prefix='base64-',dir=WORK) as temp:
        work = Path(temp)
        bind_source(work/'inputs.index')
        gate,native = base['harness'](binding['cpu'])
        arms = base['materialize'](work)
        tools = gate['setup_tools'](go,arms['F'],work,OUT)
        correctness(go,arms,work)
        out = OUT/CASE['id']
        out.mkdir()
        expected,selector = gate['expected'](tools,out,CASE | {'timed':CASE['leaves']})
        case = CASE | {'selector':selector}
        binaries = base['compile_case'](gate,native,tools,go,work,arms,case,out)
        read = lambda name:(out/name).read_bytes()
        proof = implementation(read)
        linkage = base['verify_compilation'](read,case)
        base['sample'](native,binaries,arms,case,out)
        result = {'linkage':linkage,'pairs':{pair:base['comparison'](gate,native,arms,tools,expected,case,out,pair)
                                          for pair in PAIRS if pair[0]!=pair[1]}}
        save(out/'comparison.json',result)
        save(out/'implementation.json',proof)
    need(binding==base['route'](),'runner changed during native validation')
    save(OUT/'summary.json',{'route':binding,'sources':SOURCE,'patchSHA256':PATCH,'case':CASE,'result':result,
                             'scratchRemoved':True,'formalGateWaived':False})


def verify_slot(archive, route):
    report = json.loads(archive.read('summary.json'))
    compiler = json.loads(archive.read('compiler.json'))
    need(report['route']==route and report['sources']==SOURCE and report['case']==CASE and report['patchSHA256']==PATCH
         and report['scratchRemoved'] and report['formalGateWaived'] is False,'wrong source or scope archive')
    need(compiler['ccVersion'] and compiler['image'] and all(compiler['env'].get(key)==value for key,value in TOOLS.items()),
         'wrong archived native compiler')
    need(digest(archive.read('compile-profile.txt'))==base['MANIFEST']['compileProfileSHA256']
         and not any(path.endswith(('.test','.elf','.exe')) for path in archive.namelist()),'wrong native artifact inventory')
    official = json.loads(archive.read('original-15.json'))
    need((official['artifact'],official['digest'],official['run'],official['scope'],official['cpu'],official['profiles']) ==
         (SCOPE['artifact'],SCOPE['digest'],SCOPE['run'],'15',SCOPE['cpu'],SCOPE['batch'])
         and len(official['failures'])==1 and official['failures'][0].startswith(base['golden_line'](
             CASE['package'],SCOPE['confirmed'][0]['leaf'])),'wrong recorded official failure')
    correctness = verified_correctness(archive.read)
    need(json.loads(archive.read('correctness.json'))==correctness,'incorrect archived functional evidence')
    read = lambda name:archive.read(f"{CASE['id']}/{name}")
    proof = implementation(read)
    need(json.loads(read('implementation.json'))==proof,'incorrect archived production path')
    gate,native = base['harness'](route['cpu'])
    result = base['verify_scope'](archive,CASE,report['result'],gate,native,compare_module_sections=False)
    qualified = not result['controlFailures'] and not any(result['confirmed'].get(pair) for pair in ('AF','HF'))
    return {'correctness':correctness,'implementation':proof,'native':result,'qualified':qualified}


def summarize():
    binding = event()
    run_id,attempt = binding['run'],binding['attempt']
    api = base['API']
    metas = json.loads(run('gh','api',f'{api}/runs/{run_id}/artifacts?per_page=100'))['artifacts']
    slots=[]
    for slot in base['SLOTS']:
        name=f'pr205-base64-array-{run_id}-{attempt}-slot-{slot}'
        matches=[m for m in metas if m['name']==name and not m['expired']]
        need(len(matches)==1,f'no unique native slot {slot}')
        m,=matches
        raw=run('gh','api',f"{api}/artifacts/{m['id']}/zip")
        uid=m['workflow_run']
        need((uid['id'],uid['head_sha'],uid['repository_id'],m['digest'],m['size_in_bytes']) ==
             (int(run_id),binding['head'],1199679598,'sha256:'+digest(raw),len(raw)),'wrong native archive')
        with ZipFile(BytesIO(raw)) as archive:
            names=archive.namelist()
            need(len(names)==len(set(names)) and archive.testzip() is None,'damaged native archive')
            route=json.loads(archive.read('route.json'))
            target=base['route_for_cpu'](route['cpu'])
            need(all(route[key]==value for key,value in binding.items()) and route['slot']==slot
                 and route['target']==target and route['matched'] is (target is not None),'wrong native routing')
            result={'route':route,'artifact':m['id'],'digest':m['digest']}
            if route['matched'] and 'summary.json' in names:
                result['result']=verify_slot(archive,route)
            if not route['matched']:
                need(names==['route.json'],'unmatched CPU entered native validation')
            slots.append(result)
    need(len({s['route']['bootID'] for s in slots})==len(slots),'duplicate physical boot')
    matched=[s for s in slots if s['route']['matched']]
    passed=bool(matched) and all(s.get('result',{}).get('qualified') for s in matched)
    save(WORK/'summary.json',{'event':binding,'slots':slots,'sources':SOURCE,'qualified':passed,'formalGateWaived':False})
    need(passed,'Base64 matched native qualification missing, incomplete or red')


def main():
    mode=sys.argv[1:]
    WORK.mkdir(parents=True,exist_ok=True)
    if mode==['--preflight']:
        with TemporaryDirectory(prefix='index-',dir=WORK) as temp:
            bind_source(Path(temp)/'inputs.index')
        return
    if mode==['--summarize']:
        summarize()
        return
    OUT.mkdir(parents=True,exist_ok=True)
    if mode==['--correctness']:
        execute_correctness()
        return
    need(mode in ([],['--probe']),'unknown diagnostic mode')
    binding=base['route']()
    if mode:
        save(OUT/'route.json',binding)
        with Path(os.environ['GITHUB_OUTPUT']).open('a') as out:
            out.write(f"matched={str(binding['matched']).lower()}\n")
        return
    need(binding['matched'] and binding==json.loads((OUT/'route.json').read_bytes()),'unmatched or changed CPU')
    execute(binding)


if __name__=='__main__':
    main()
