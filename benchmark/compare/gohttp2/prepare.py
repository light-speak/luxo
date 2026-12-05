"""Generate a checked, client-only Go build overlay from the local toolchain."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess

HERE = Path(__file__).resolve().parent
PROFILES = {
    'recycle': ('recycle',),
    'coalesce': ('coalesce',),
    'credit': ('credit',),
    'optimized': ('recycle', 'coalesce', 'credit'),
}
VERSION_PATCHES = {
    ('go1.27.4', 'coalesce'): ('coalesce-go1.27.4',),
}


def prepare(goroot, version, profile, output):
    manifest = json.loads((HERE / 'sources.json').read_bytes())
    if version not in manifest:
        raise ValueError(f'{profile} requires one of {", ".join(manifest)}, found {version}')
    source_hashes = manifest[version]
    features = PROFILES[profile]
    files = {name: digest for feature in features for name, digest in source_hashes[feature].items()}
    for name, digest in files.items():
        actual = hashlib.sha256((goroot / name).read_bytes()).hexdigest()
        if actual != digest:
            raise ValueError(f'Go source differs from the pinned version: {name}')

    output = output.resolve()
    output.mkdir()
    for name in files:
        path = output / name
        path.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(goroot / name, path)
    patch_env = os.environ | {'TMPDIR': str(output)}
    for feature in features:
        for name in (feature, *VERSION_PATCHES.get((version, feature), ())):
            subprocess.run(['patch', '-p1', '-F', '0', '-s', '-f', '-i', str(HERE / f'{name}.patch')],
                           cwd=output, env=patch_env, check=True)
    sources = [path for path in sorted(output.rglob('*.go')) if path.is_file()]
    replacements = {str(goroot / path.relative_to(output)): str(path) for path in sources}
    (output / 'overlay.json').write_text(json.dumps({'Replace': replacements}, indent=2) + '\n')
    (output / 'profile.json').write_text(json.dumps({
        'go': version, 'profile': profile, 'features': features, 'originalSHA256': files,
        'overlaySHA256': {str(p.relative_to(output)): hashlib.sha256(p.read_bytes()).hexdigest() for p in sources},
    }, indent=2) + '\n')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('profile', choices=PROFILES)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    try:
        go_env = json.loads(subprocess.check_output(['go', 'env', '-json', 'GOROOT', 'GOVERSION', 'GOMODCACHE']))
        goroot = Path(go_env['GOROOT'])
        if goroot.resolve().is_relative_to(Path(go_env['GOMODCACHE']).resolve()):
            raise ValueError('Go build overlays require a toolchain directory outside GOMODCACHE')
        prepare(goroot, go_env['GOVERSION'], args.profile, args.output)
    except (OSError, ValueError, subprocess.CalledProcessError) as err:
        parser.exit(1, f'go HTTP/2 overlay: {err}\n')


if __name__ == '__main__':
    main()
