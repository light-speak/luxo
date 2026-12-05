"""在项目 .tmp 内用锁定的官方工具生成独立 Dart benchmark。"""
import argparse
import json
from pathlib import Path
import shlex
import shutil
import subprocess


def prepare(output, dart):
    source = Path(__file__).resolve().parent
    root = source.parents[4]
    output = output.resolve()
    temporary = (root / '.tmp').resolve()
    if output == temporary or not output.is_relative_to(temporary):
        raise ValueError('output must be a new directory inside project .tmp')
    executable = shutil.which(dart)
    if not executable:
        raise ValueError('Dart executable not found')
    executable = str(Path(executable).resolve())
    protoc = source.parents[1] / 'ts/grpc/node_modules/grpc-tools/bin/protoc'
    if not protoc.is_file():
        raise ValueError('install the locked benchmark Node grpc-tools first')
    output.mkdir()
    for name in ('pubspec.yaml', 'pubspec.lock', 'bin', 'lib', 'test'):
        item = source / name
        if item.is_dir():
            shutil.copytree(item, output / name, ignore=shutil.ignore_patterns('generated'))
        else:
            shutil.copyfile(item, output / name)
    shutil.copyfile(source.parent / 'measurement_phase.dart',
                    output / 'lib/measurement_phase.dart')
    run = lambda args: subprocess.run(args, cwd=output, check=True)
    run([executable, '--suppress-analytics', 'pub', 'get', '--enforce-lockfile'])
    plugin = output / 'protoc-gen-dart'
    plugin.write_text('#!/bin/sh\nexec ' + shlex.quote(executable) +
                      ' --suppress-analytics run protoc_plugin "$@"\n')
    plugin.chmod(0o755)
    (output / 'lib/generated').mkdir()
    fixture = source.parents[2] / 'fixture'
    run([str(protoc), '--plugin=protoc-gen-dart=' + str(plugin),
         '--proto_path=' + str(fixture), '--proto_path=' + str(protoc.parent),
         '--dart_out=grpc:lib/generated', 'echo.proto'])
    (output / 'generation.json').write_text(json.dumps({
        'dart': subprocess.check_output([executable, '--version'], text=True).strip(),
        'protoc': subprocess.check_output([str(protoc), '--version'], text=True).strip(),
        'schema': str(fixture / 'echo.proto'),
    }, indent=2))


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('output', type=Path)
    parser.add_argument('--dart', default='dart')
    arguments = parser.parse_args()
    prepare(arguments.output, arguments.dart)
