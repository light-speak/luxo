"""用锁定的官方 SwiftPM 插件生成并构建独立 gRPC benchmark。"""
import argparse
import os
from pathlib import Path
import shutil
import subprocess


def build(output, disable_sandbox=False, swift="swift"):
    source = Path(__file__).resolve().parent
    root = source.parents[4]
    output = output.resolve()
    temporary = (root / '.tmp').resolve()
    if output == temporary or not output.is_relative_to(temporary):
        raise ValueError('output must be a new directory inside project .tmp')
    output.mkdir()
    for name in ('Package.swift', 'Package.resolved', 'Sources', 'Tests'):
        path = source / name
        if path.is_dir():
            shutil.copytree(path, output / name)
        else:
            shutil.copyfile(path, output / name)
    shutil.copyfile(source.parents[2] / 'fixture/echo.proto',
                    output / 'Sources/BenchmarkCore/Protos/echo.proto')
    shutil.copyfile(source.parent / 'MeasurementPhase.swift',
                    output / 'Sources/BenchmarkCore/MeasurementPhase.swift')
    for name in ('tmp', 'modules', 'cache', 'config', 'security'):
        (output / name).mkdir()
    environment = dict(os.environ, TMPDIR=str(output / 'tmp'),
                       CLANG_MODULE_CACHE_PATH=str(output / 'modules'),
                       SWIFT_MODULECACHE_PATH=str(output / 'modules'))
    options = ['--package-path', str(output), '--scratch-path', str(output / 'build'),
               '--cache-path', str(output / 'cache'), '--config-path', str(output / 'config'),
               '--security-path', str(output / 'security'), '--configuration', 'release',
               '--jobs', '4', '--force-resolved-versions']
    if disable_sandbox:
        options.append('--disable-sandbox')
    subprocess.run([swift, 'test', *options], env=environment, check=True)
    subprocess.run([swift, 'build', *options, '--product', 'GrpcEcho'], env=environment, check=True)
    directory = subprocess.check_output([swift, 'build', *options, '--show-bin-path'],
                                        env=environment, text=True).strip()
    (output / 'executable.txt').write_text(str(Path(directory) / 'GrpcEcho') + '\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    parser.add_argument('--disable-sandbox', action='store_true')
    parser.add_argument('--swift', default='swift')
    args = parser.parse_args()
    build(args.output, args.disable_sandbox, args.swift)
