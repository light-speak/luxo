import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile


QUERY_MODULES = ('contract', 'gin-gorm', 'ent-gin', 'gqlgen-pg')

# Reproduce published profiles with a complete, immutable harness that was
# built against their compiler API. No old lock reader enters the current core.
ARCHIVED_RUNNER = '25381193bb8247cf6686c65f60d26a7644efca37'
ARCHIVED_CORES = {
    '01ca34a018a131314c9d3b154ffc889f6a40bbc9',
    '4891d1395440098367a31d9ac6ad9584b1dc0b27',
}


def run_go(args, directory, env):
    return subprocess.check_output(['go', *args], cwd=directory, env=env, text=True)


def git_environment():
    local = set(subprocess.check_output(['git', 'rev-parse', '--local-env-vars'], text=True).splitlines())
    env = {name: value for name, value in os.environ.items() if name not in local}
    env['GIT_NO_REPLACE_OBJECTS'] = '1'
    return env


def git(directory, *args):
    command = ['git', '-c', 'core.hooksPath=' + os.devnull, *args]
    return subprocess.check_output(command, cwd=directory, env=git_environment(), text=True).strip()


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def copy_harness(compare, destination):
    target = destination / 'benchmark' / 'compare'
    target.mkdir(parents=True)
    omit = shutil.ignore_patterns('.tmp', '__pycache__', 'node_modules', '.gradle', '.dart_tool', 'dist')

    def omit_generated(directory, names):
        skipped = set(omit(directory, names))
        if Path(directory) == compare / 'internal':
            skipped.add('generated')
        return skipped

    for path in ('cmd', 'fixture', 'gohttp2', 'internal', 'sdk', 'browser'):
        shutil.copytree(compare / path, target / path, ignore=omit_generated)
    if (compare / 'microservices').is_dir():
        shutil.copytree(compare / 'microservices', target / 'microservices', ignore=omit)
    for path in ('go.mod', 'go.sum', 'Dockerfile', 'build.sh', 'stage_release.py', 'run.py',
                 'docker_run.py', 'cohorts.py', 'reports.py', 'profile.json'):
        shutil.copy2(compare / path, target / path)
    for module in QUERY_MODULES:
        shutil.copytree(compare / 'postgres' / module, target.parent / module, ignore=omit)
    return target


def stage_worktree(compare, destination):
    """Lay out the comparison modules while binding Luxo to the current sources."""
    if destination.resolve().is_relative_to(compare.resolve()):
        raise ValueError('stage the worktree outside the comparison source directory')
    destination.mkdir(mode=0o700)
    (destination / '.tmp').mkdir(mode=0o700)
    (destination / 'luxo').symlink_to(compare.parents[1], target_is_directory=True)
    target = destination / 'benchmark' / 'compare'
    # A developer checkout may add packages or embed new assets. The archived
    # release runner's fixed file list must not decide which sources are tested.
    caches = shutil.ignore_patterns('.git', '.tmp', '__pycache__', 'node_modules',
                                   '.gradle', '.kotlin', '.dart_tool', '.build')

    def omit_outputs(directory, names):
        skipped = set(caches(directory, names))
        relative = Path(directory).relative_to(compare)
        if relative == Path('internal'):
            skipped.add('generated')
        if relative in (Path('browser'), Path('sdk/ts')):
            skipped.add('dist')
        return skipped

    shutil.copytree(compare, target, ignore=omit_outputs, symlinks=True)
    for directory in ('internal', 'postgres'):
        if (target / directory).is_symlink():
            raise ValueError(f'expected a directory in comparison staging: {directory}')
    for module in QUERY_MODULES:
        source = target / 'postgres' / module
        if source.is_dir():
            source.rename(target.parent / module)
    return target


def checkout_source(repository, target, revision):
    target.mkdir(parents=True)
    git(target, 'init', '-q')
    git(target, 'fetch', '--quiet', '--depth=1', '--no-tags', '--', str(repository), revision)
    git(target, 'checkout', '--quiet', '--detach', revision)


def harness_source(compare, work, revision):
    if revision not in ARCHIVED_CORES:
        return compare
    runner = work / 'runner'
    checkout_source(compare.parents[1], runner, ARCHIVED_RUNNER)
    return runner / 'benchmark' / 'compare'


def stage_release(compare, repository, revision, destination, go=run_go, *, offline=False):
    compare = compare.resolve(strict=True)
    repository = repository.resolve(strict=True)
    parent = destination.parent.resolve(strict=True)
    temp_root = (compare.parents[1] / '.tmp').resolve(strict=True)
    if not parent.is_relative_to(temp_root):
        raise ValueError('release staging must use the project .tmp directory')
    destination = parent / destination.name
    if destination.exists() or destination.is_symlink():
        raise FileExistsError(destination)
    if not re.fullmatch(r'[0-9a-f]{40}', revision):
        raise ValueError('a full core commit SHA is required')
    if git(repository, 'rev-parse', '--verify', f'{revision}^{{commit}}') != revision:
        raise ValueError('the selected object must be the core commit')

    with tempfile.TemporaryDirectory(prefix='.core-comparison-', dir=parent) as work:
        staged = Path(work) / 'release'
        core = staged / 'luxo'
        checkout_source(repository, core, revision)
        compare_stage = copy_harness(harness_source(compare, Path(work), revision), staged)
        prepare_fixture(core, compare_stage, revision, go, offline=offline)
        destination.mkdir(mode=0o700)
        try:
            staged.replace(destination)
        except OSError:
            destination.rmdir()
            raise


def prepare_fixture(core, compare, revision, go, *, offline=False):
    staged = core.parent
    scratch = staged / '.tmp'
    scratch.mkdir()
    env = dict(git_environment(), GOWORK='off', GOTOOLCHAIN='local',
               TMPDIR=str(scratch), GOTMPDIR=str(scratch))
    if offline:
        env.update(GOPROXY='off', GOSUMDB='off')
    go_version = go(['env', 'GOVERSION'], compare, env).strip()
    declared = re.search(r'^go ([\d.]+)$', (core / 'go.mod').read_text(), re.MULTILINE)
    if not declared or go_version != 'go' + declared.group(1):
        raise ValueError(f'core Go version differs from the active toolchain {go_version}')
    go(['run', '-mod=readonly', './cmd/generate'], compare, env)
    go(['list', '-mod=readonly', '-deps', '-test', './...'], compare, env)
    for module in QUERY_MODULES:
        go(['list', '-mod=readonly', '-deps', '-test', './...'], compare.parent / module, env)
    modules = go(['list', '-mod=readonly', '-m', 'all'], compare, env)
    binding = core_binding(core)
    if binding['commit'] != revision:
        raise ValueError('the staged core changed during fixture generation')
    generated = compare / 'internal' / 'generated'
    manifest = {
        **binding,
        'goVersion': go_version,
        'goModSHA256': sha256(compare / 'go.mod'),
        'goSumSHA256': sha256(compare / 'go.sum'),
        'derivedModules': modules.splitlines(),
        'generated': {path.name: sha256(path) for path in sorted(generated.iterdir()) if path.is_file()},
        'harness': harness_hashes(staged),
    }
    (staged / 'release-source.json').write_text(json.dumps(manifest, indent=2) + '\n')


def core_binding(core):
    if git(core, 'status', '--porcelain', '--untracked-files=all'):
        raise ValueError('the staged core changed after checkout')
    return {'commit': git(core, 'rev-parse', 'HEAD'), 'tree': git(core, 'rev-parse', 'HEAD^{tree}')}


def harness_hashes(staged):
    root = staged / 'benchmark'
    skip = {'node_modules', 'dist', '.dart_tool', '.gradle', '__pycache__'}
    result = {}
    for directory, dirs, files in os.walk(root):
        dirs[:] = sorted(set(dirs) - skip)
        for name in sorted(files):
            path = Path(directory) / name
            result[path.relative_to(root).as_posix()] = sha256(path)
    return result


def verify_release(staged, go=run_go):
    manifest = json.loads((staged / 'release-source.json').read_text())
    if core_binding(staged / 'luxo') != {name: manifest[name] for name in ('commit', 'tree')}:
        raise ValueError('the staged core changed after checkout')
    if harness_hashes(staged) != manifest['harness']:
        raise ValueError('the staged benchmark inputs changed')
    env = dict(git_environment(), GOWORK='off', GOTOOLCHAIN='local')
    actual_go = go(['env', 'GOVERSION'], staged / 'benchmark' / 'compare', env).strip()
    if actual_go != manifest['goVersion']:
        raise ValueError(f'the staged comparison requires {manifest["goVersion"]}, got {actual_go}')
    return manifest['commit']


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Stage the Go comparison at an exact core revision')
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--check', action='store_true', help='verify the prepared comparison')
    mode.add_argument('--worktree', type=Path, metavar='DESTINATION', help='stage modules against the current sources')
    parser.add_argument('--offline', action='store_true', help='require an already-populated Go module cache')
    parser.add_argument('repository', type=Path, nargs='?')
    parser.add_argument('revision', nargs='?')
    parser.add_argument('destination', type=Path, nargs='?')
    options = parser.parse_args()
    compare = Path(__file__).resolve().parent
    try:
        if options.check:
            if any((options.repository, options.revision, options.destination)):
                parser.error('--check takes no positional arguments')
            print(verify_release(compare.parents[1]))
        elif options.worktree:
            if any((options.repository, options.revision, options.destination, options.offline)):
                parser.error('--worktree takes only a destination')
            stage_worktree(compare, options.worktree)
        else:
            if not all((options.repository, options.revision, options.destination)):
                parser.error('repository, revision and destination are required')
            stage_release(compare, options.repository, options.revision, options.destination, offline=options.offline)
            print(options.destination.resolve() / 'benchmark' / 'compare')
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f'{error}\n')
