"""Prepare a dependency-free build context from the already generated TS benchmark."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil


def stage(generated, output):
    source = Path(__file__).resolve().parent
    output = output.resolve()
    output.relative_to(source.parents[3] / '.tmp')
    files = {}
    for mode in ('cjs', 'esm'):
        root = generated / mode
        required = [root / 'package.json', root / 'out/client.js',
                    root / 'node_modules/@luxojs/client/package.json']
        if any(not file.is_file() for file in required):
            raise ValueError('complete generated client required: ' + mode)
        for folder in ('out', 'node_modules/@luxojs/client'):
            for file in (root / folder).rglob('*'):
                if file.is_symlink():
                    raise ValueError('build context cannot depend on symlinks')
                if file.is_file():
                    files[Path(mode) / file.relative_to(root)] = file
        files[Path(mode) / 'package.json'] = root / 'package.json'
    for name in ('echo.mjs', 'payload.mjs', 'measurement-phase.mjs', 'Dockerfile'):
        files[Path(name)] = source / name
    output.mkdir(parents=True, exist_ok=False)
    hashes = {}
    for relative, original in files.items():
        target = output / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(original, target)
        hashes[str(relative)] = hashlib.sha256(target.read_bytes()).hexdigest()
    (output / 'manifest.json').write_text(json.dumps(hashes, sort_keys=True, indent=2) + '\n')
    return hashes


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('generated', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    stage(args.generated, args.output)
