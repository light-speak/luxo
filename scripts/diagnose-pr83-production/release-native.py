"""Run the pinned paired driver for the exact PR 83 Go 1.27.4 candidate."""

from hashlib import sha256
import inspect
import json
from math import isfinite
from pathlib import Path
import re
import runpy
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = 'pr83-production'
PARENT = '131fc820e62d1dae39410f00c0af2a91d4c770cb'
DRIVER = 'dccb1fcde360b6b0f5d06445517c7fcb0315fb9b'
DRIVER_SHA = 'e1205213b37dbf2b8b3a95bc104f56e5100daf4959536860305398d1f4a906eb'
CONFIG = json.loads((HERE / 'release-cases.json').read_bytes())
BASE = CONFIG['base']
CANDIDATE = CONFIG['candidate']
NUMBER = r'-?[0-9]+(?:\.[0-9]+)?(?:e[+-][0-9]+)?'
WARNING = re.compile(
    r'unconfirmed performance variation: (\S+) (sec/op|B/op|allocs/op) (\+[0-9]+(?:\.[0-9]+)?%|\?) '
    rf'\(base=({NUMBER}) head=({NUMBER}) delta=\+({NUMBER})\)'
)


def successful_gate_report(transcript, gate, case):
    lines = transcript.splitlines()
    grouped = gate == 'AH-1.forward'
    suffix = (' confirmed across two sample groups' if grouped
              else '; primary sample group clean without confirmation')
    count = len(case['leaves'])
    footer = f'performance gate passed: {count} time and {count*2} allocation comparisons{suffix}'
    if not transcript.endswith('\n') or not lines or lines[-1] != footer:
        return False
    warnings = lines[:-1]
    if not grouped:
        return not warnings
    if warnings != sorted(warnings):
        return False
    prefix = f"github.com/light-speak/luxo/{case['package']}/"
    leaves = {prefix + name.removeprefix('Benchmark') for name in case['leaves']}
    seen = set()
    for line in warnings:
        match = WARNING.fullmatch(line)
        if not match:
            return False
        leaf, unit, change, before, after, delta = match.groups()
        base, head, amount = map(float, (before, after, delta))
        if (leaf not in leaves or (leaf, unit) in seen
                or not all(map(isfinite, (base, head, amount)))
                or not 0 <= base < head or head - base != amount
                or (change == '?' and base != 0)):
            return False
        seen.add((leaf, unit))
    return True


def load_driver():
    checkout = ROOT / '.tmp/pr83-paired-driver'
    script = checkout / 'scripts/diagnose-pr158-opt-ins/run.py'
    revision = subprocess.check_output(['git', '--no-replace-objects', 'rev-parse', 'HEAD'], cwd=checkout).decode().strip()
    if revision != DRIVER or sha256(script.read_bytes()).hexdigest() != DRIVER_SHA:
        raise RuntimeError('wrong paired driver checkout or digest')
    driver = runpy.run_path(str(script))['main'].__globals__
    for name in ('call', 'git', 'revision'):
        driver[name].__kwdefaults__['cwd'] = ROOT
    require, rev, apply = (driver[name] for name in ('require', 'revision', 'apply_tree'))

    def baseline_tree(_index, repo=ROOT, object_env=None):
        require(rev('rev-parse', BASE['revision'] + '^{tree}', cwd=repo, env=object_env) == BASE['tree'],
                'wrong exact main tree')
        return BASE['tree']

    def product_tree(group, index, repo=ROOT, object_env=None):
        case = CONFIG['cases'][group]
        tree, env = apply(BASE['tree'], 'release.patch.b64', CANDIDATE['patchSHA256'], index, repo, object_env)
        paths = rev('diff', '--cached', '--no-renames', '--name-only', BASE['tree'], cwd=repo, env=env).splitlines()
        require(tree == case['tree'] == CANDIDATE['tree'] and paths == CANDIDATE['paths'], 'wrong release candidate tree or paths')
        for name, sources in CONFIG['fixtures'].items():
            require(rev('rev-parse', f"{BASE['tree']}:{name}", cwd=repo, env=env) == sources['base']
                    and rev('rev-parse', f'{tree}:{name}', cwd=repo, env=env) == sources['candidate'], 'wrong fixture source')
        for name, blob in BASE['lockfiles'].items():
            require(all(rev('rev-parse', f'{source}:{name}', cwd=repo, env=env) == blob for source in (BASE['tree'], tree)),
                    'module lock differs between the two exact trees')
        return tree

    def baseline_binding():
        return {'baseRevision': BASE['revision'], 'baseTree': BASE['tree'], 'baselineLockfiles': BASE['lockfiles'],
                'candidateTree': CANDIDATE['tree'], 'candidatePatchSHA256': CANDIDATE['patchSHA256'],
                'candidateCompileProfileSHA256': CANDIDATE['profileSHA256'], 'priorEvidence': CONFIG['priorEvidence']}

    verify_samples = inspect.getsource(driver['verify_samples'])
    old_check = "transcript.startswith('performance gate passed:') if code == 0"
    new_check = "successful_gate_report(transcript, gate, case) if code == 0"
    require(verify_samples.count(old_check) == 1, 'unexpected pinned successful gate verifier')
    driver['successful_gate_report'] = successful_gate_report
    exec(compile(verify_samples.replace(old_check, new_check), str(script), 'exec'), driver)

    workflow = f'.github/workflows/diagnose-{NAME}.yml'
    inputs = {str((HERE / name).relative_to(ROOT)) for name in ('release-native.py', 'release-cases.json', 'release.patch.b64')}
    modified = inputs | {workflow}
    driver.update(HERE=HERE, ROOT=ROOT, NAME=NAME, REF=f'refs/heads/diagnostics/{NAME}',
                  PARENT=PARENT, OUT=ROOT / '.tmp' / (NAME + '-native'), SLOTS=range(1, 7),
                  MODIFIED=modified, ADDED=set(), FILES=inputs | {workflow}, CASES=CONFIG['cases'],
                  BASE_TREE=BASE['tree'], PROFILE_SHA=BASE['profileSHA256'],
                  NETWORK=CONFIG['linkedNetwork'], MODULES=CONFIG['modules'],
                  baseline_tree=baseline_tree, baseline_binding=baseline_binding, product_tree=product_tree)
    return driver


if __name__ == '__main__':
    load_driver()['main']()
