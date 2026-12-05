"""Freeze the generated official client and locked production dependencies before timing."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil


def runtime_files(package):
    lock = json.loads((package / 'package-lock.json').read_text())
    files = {}
    for name, metadata in lock['packages'].items():
        if not name or metadata.get('dev'):
            continue
        relative = Path(name)
        if relative.is_absolute() or '..' in relative.parts or relative.parts[0] != 'node_modules':
            raise ValueError('invalid dependency location')
        folder = package / relative
        if not folder.is_dir() or folder.is_symlink():
            raise ValueError('installed dependency directory required: ' + name)
        for file in folder.rglob('*'):
            if file.is_symlink():
                raise ValueError('runtime staging cannot depend on symlinks')
            if file.is_file():
                files[file.relative_to(package)] = file
    return files


def stage(package, generated, output):
    source = Path(__file__).resolve().parent
    output = output.resolve()
    temporary = source.parents[4] / '.tmp'
    if output == temporary:
        raise ValueError('new output directory required')
    output.relative_to(temporary)
    files = runtime_files(package)
    for name in ('echo_pb.js', 'echo_grpc_pb.js'):
        file = generated / name
        if not file.is_file() or file.is_symlink():
            raise ValueError('generated client required: ' + name)
        files[Path('generated') / name] = file
    files[Path('grpc/echo.mjs')] = source / 'echo.mjs'
    files[Path('payload.mjs')] = source.parent / 'payload.mjs'
    files[Path('measurement-phase.mjs')] = source.parent / 'measurement-phase.mjs'
    files[Path('Dockerfile')] = source / 'Dockerfile'
    files[Path('package-lock.json')] = package / 'package-lock.json'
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
    stage(Path(__file__).resolve().parent, args.generated, args.output)
