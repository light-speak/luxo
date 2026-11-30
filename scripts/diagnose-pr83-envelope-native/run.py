"""Qualify the production envelope profile against the exact earlier PR 83 arms."""
from base64 import b64decode
from io import BytesIO
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import BadZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr83-envelope-profile-native'
REF = 'refs/heads/diagnostics/' + NAME
OUT = ROOT / '.tmp' / (NAME + '-evidence')
INPUT = ROOT / '.tmp' / NAME
PARENT = '3c8baa04ecec63ae3aa2c46733851f8919324830'
TOOL_BASE = '790c845895713857b1bdd635a3f1763f309fe1aa'
TOOL_TREE = '9944c377ee15a619269d39c31c8dee3ab4479ba9'
PREVIOUS = '4a7cdb06328d9165bb1560fb552dcc90c2f8faa8'
PREVIOUS_SHA = 'aa1077958e32652a1f79831cc509480d2c0e90cf4de5e086186c8384ee149356'
STOCK = json.loads((HERE/'prior-stock.json').read_bytes())
QUALIFICATION = {'run':46376634144,'attempt':1,'artifact':15356524038,
                 'digest':'sha256:63427a532d9b36b67e8e03fb2b495ef5b3bcff13a4841a2f57c2f996ce6e2ff1','tree':TOOL_TREE}
PROFILE = 'api-websocket-json-envelope'
PACKAGE = 'pkg/lux/api'
BENCHMARK = 'BenchmarkWSJSONEnvelopeUnicode'
CPU = 'Intel(R) Xeon(R) 6975P-C'
FIXTURES = {
    'request_text_bench_test.go': ('2ed059dc8ac149f4666b7e5a9323b258b360c69d1bec266554bd56706c3c62cd',
                                   '599f41f20e340eb36a0f4809eb5dcce31bcd802cc2567a6946a819c9cac85852'),
    'request_unicode_bench_test.go': ('19e7c0283fa89c679533f893b688eaacb345fd9bf01409017b15753759f7ddc4',
                                      '97df96fc9a10dc2b587318378e4fdd2d64c2718caa3648e0199eeb82a1af4cf8'),
    'request_unicode_reference_test.go': ('1083df3cc04de3b7d37382f4ea9577616da8bd101d0d286892069f680da730eb',
                                          '2509aea04aec808f1dde1fd7cc36b514d1dce939753ecb0f532d173acca8cb72'),
}
TOOL_FILES = ['internal/benchlayout/layout_test.go','internal/benchlayout/profile.go','scripts/benchplan/inventory.go',
              'scripts/benchplan/profiles_test.go','scripts/benchrun/compact_fixtures.go',
              'scripts/benchrun/compact_fixtures_test.go','scripts/benchrun/linked_fixtures_test.go']
PAYLOADS = {
    'tests.patch.b64':'05e5f0bc731a1c23932221afd79759c013867ac77e251fbfb7787f2e145f9766',
    'implementation.patch.b64':'bdd0bea9d1ed42d339c36ecc22930139185b061bf20236efd76a3cb7e5bef582',
}
NEIGHBORS = ('ascii16','ascii1024','unicode24','unicode1026','unicode72000','escaped','nested','subscribe')
SELECTORS = tuple(sorted(f'{BENCHMARK}/{value}/{mode}' for value in NEIGHBORS for mode in ('before','strict')))
PROFILE_LINE = PROFILE+'-overlay-v1 '+' '.join(f'{name}={projected} {source}'
                                             for name,(source,projected) in FIXTURES.items())
ERRORS = (RuntimeError, ValueError, KeyError, BadZipFile, OSError, subprocess.SubprocessError)


def need(ok, problem):
    if not ok:
        raise RuntimeError(problem)


def git(*args, cwd=ROOT, env=None):
    return subprocess.check_output(('git','--no-replace-objects',*args),cwd=cwd,env=env)


def text(data):
    return data.decode().strip()


def activation():
    head = text(git('rev-parse','HEAD'))
    fields = ('GITHUB_SHA','GITHUB_REPOSITORY','GITHUB_EVENT_NAME','GITHUB_REF')
    need(tuple(os.environ[key] for key in fields)==(head,'light-speak/luxo','push',REF)
         and text(git('show','-s','--format=%P',head))==PARENT,'wrong profile diagnostic event')
    files = {f'.github/workflows/diagnose-{NAME}.yml',*(f'{HERE.relative_to(ROOT)}/{name}'
                                                     for name in ('run.py','prior-stock.json'))}
    need(set(text(git('diff','--no-renames','--name-only',PARENT,head)).splitlines())==files
         and all((ROOT/path).read_bytes()==git('show',f'{head}:{path}') for path in files),'unexpected diagnostic paths')
    return head,os.environ['GITHUB_RUN_ID'],os.environ['GITHUB_RUN_ATTEMPT']


def replay_tool_index(index, sha):
    env = os.environ | {'GIT_INDEX_FILE':str(index)}
    git('read-tree',TOOL_BASE,env=env)
    for name, expected in PAYLOADS.items():
        encoded = git('show',f'{PARENT}:.github/diagnostics/pr83-envelope-profile/{name}')
        need(sha(encoded)==expected,'wrong qualified profile patch')
        patch = b64decode(b''.join(encoded.split()),validate=True)
        subprocess.run(('git','--no-replace-objects','apply','--cached','--whitespace=error-all','-'),
                       cwd=ROOT,env=env,input=patch,check=True)
    need(text(git('write-tree',env=env))==TOOL_TREE
         and text(git('diff','--name-only',TOOL_BASE,TOOL_TREE)).splitlines()==TOOL_FILES
         and not git('diff','--cached','--check',TOOL_BASE,env=env),'unexpected profile compiler tree or changed scope')


def projection(older, sha):
    need(older['SOURCE']==STOCK['previous']['source'],'wrong previous production sources')
    wanted = []
    for role,arm in older['SOURCE'].items():
        revision = arm['tree'] if role=='C' else arm['sha']
        files = text(older['git']('ls-tree','--name-only',f'{revision}:{PACKAGE}')).splitlines()
        overlay = {f'{PACKAGE}/{name}':'' for name in files if name.endswith('_test.go')}
        for name,(original,projected) in FIXTURES.items():
            path = f'{PACKAGE}/{name}'
            need(path in overlay and sha(older['git']('show',f'{revision}:{path}'))==original,
                 f'{role} fixture source changed {name}')
            overlay[path] = projected
        wanted.append(overlay)
    need(all(overlay==wanted[0] for overlay in wanted),'stock test inventory differs across arms')
    return wanted[0]


def build_projected_tools(older, engine, old_build, go, work, source, native):
    tools = old_build(go,work,source,native)
    replay_tool_index(work/'profile.index',older['sha'])
    tool_source = work/'profile-tool-source'
    tool_source.mkdir()
    with tarfile.open(fileobj=BytesIO(git('archive',TOOL_TREE))) as archive:
        archive.extractall(tool_source,filter='data')
    for name in ('benchplan','benchrun'):
        older['call'](go,'build','-p','1','-o',tools/name,'./scripts/'+name,cwd=tool_source)
    profile = older['call'](tools/'benchrun','performance-profile')
    need(profile.decode().splitlines().count(PROFILE_LINE)==1,'reviewed profile fingerprint missing')
    (OUT/'projected-compile-profile.txt').write_bytes(profile)
    return tools


def measure_scope(older, engine, go, tools, wrapper, runtime, arms, work, key, case, native):
    need(key=='05' and native,'wrong scope or native route')
    output = OUT/key
    output.mkdir()
    expected = engine['plan'](tools,output,case)
    binaries = {role:engine['compile_arm'](go,tools,wrapper,runtime,role,source,work,output,case,native)
                for role,source in arms.items()}
    older['verify_binaries'](lambda name:(output/name).read_bytes(),runtime,key,case)
    return older['sample_case'](runtime,tools,expected,case,arms,binaries,output)


def verify_scope(older, archive, runtime, key, case, result):
    need(key=='05' and archive.read('projected-compile-profile.txt').decode().splitlines().count(PROFILE_LINE)==1,
         'archived production profile fingerprint differs')
    older['check_compiler_receipt'](json.loads(archive.read('compiler-settings.json')))
    read = lambda name:archive.read(f'{key}/{name}')
    verdict = older['verify_samples'](read,runtime,case,result)
    verdict['sections'] = older['verify_binaries'](read,runtime,key,case)
    verdict['codes']['AH/AH-1.forward'] = result['comparisons']['AH']['AH-1.forward']
    return verdict


def configure():
    previous = INPUT/'previous'
    runner = previous/'scripts/diagnose-pr83-production/run.py'
    older = runpy.run_path(str(runner))['configure'].__globals__
    need(text(git('rev-parse','HEAD',cwd=previous))==PREVIOUS and
         older['sha'](runner.read_bytes())==PREVIOUS_SHA,'wrong previous production harness')
    older.update(OUT=OUT,SUMMARY=OUT.parent/(NAME+'-summary.json'))
    engine = older['configure'](INPUT/'engine')
    case = engine['Scope'](CPU,older['FORMAL']['05']['job'],PACKAGE,PROFILE,SELECTORS,BENCHMARK,
                           r'BenchmarkWSJSONEnvelopeUnicode|parseWSEnvelopeBeforeUnicode|parseWSEnvelopeUnicode')
    old_binding, old_build, old_verify = (engine[name] for name in ('binding','build_tools','verify_sample'))

    def binding():
        proof = old_binding()
        overlay = projection(older,older['sha'])
        engine['OVERLAY_DIGESTS']['05'] = older['sha']((json.dumps(overlay,sort_keys=True)+'\n').encode())
        return proof | {'stock':STOCK,'productionProfile':QUALIFICATION,'projectedOverlay':overlay,'formalGateWaived':False}

    def verify_sample(archive, route, runtime):
        try:
            return old_verify(archive,route,runtime)
        except ERRORS as error:
            return {'05':{'codes':{'invalidArtifact':1},'error':str(error)}}

    engine.update(NAME=NAME,REF=REF,ROOT=ROOT,CPUS={CPU},SCOPES={'05':case},
                  activation=activation,binding=binding,verify_sample=verify_sample,
                  verify_scope=lambda *args:verify_scope(older,*args),
                  build_tools=lambda *args:build_projected_tools(older,engine,old_build,*args),
                  execute_scope=lambda *args:measure_scope(older,engine,*args))
    os.environ['PR83_NATIVE_HARNESS'] = str(INPUT/'harness')
    return engine


if __name__=='__main__':
    need(sys.argv[1:] in ([],['--probe'],['--summarize']),'unknown profile diagnostic mode')
    configure()['main']()
