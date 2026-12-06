"""Build the macOS SQL consumer and runtime from current Swift sources."""
import os
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
from evidence import save_evidence, wait_for_projection_gate


def run(args):
    subprocess.run(args, check=True, timeout=180)


def build_inferred(sdk, core, work, arguments):
    build = ['swift', 'build', '--package-path', str(sdk), '--disable-automatic-resolution']
    run([*build, '--product', 'LuxoAnalyze'])
    binary_directory = subprocess.check_output([*build, '--show-bin-path'], text=True).strip()
    analyzer = Path(binary_directory) / 'LuxoAnalyze'
    # Swift 6 already enables complete concurrency checking. Diagnostic flags
    # remain on the downstream compiler, alongside the prepared VFS overlay.
    semantic = [arg for arg in arguments if arg not in ('-strict-concurrency=complete', '-warnings-as-errors')]
    prepare = [str(analyzer), 'prepare-build', '--workspace', str(core),
               '--manifest', str(work / 'generated/LuxoSelection.json'),
               '--scratch', str(work / 'overlay'), '--', '-module-name', 'LuxoGenerated', *semantic]
    overlay = subprocess.check_output(prepare, text=True).strip().splitlines()[-1]
    Path(overlay).resolve().relative_to(work.resolve())
    compiler = ['swiftc', '-module-name', 'LuxoGenerated', *arguments, '-vfsoverlay', overlay]
    (work / 'compiler-arguments.json').write_text(json.dumps({'prepare': prepare, 'compile': compiler}, indent=2))
    run(compiler)
    return analyzer


def build_nio_projection(sdk, source, work):
    lock = source.parent / 'swift/Package.resolved'
    template = source / 'ProjectionPackage.swift'
    generated = sorted((work / 'generated').glob('*.swift'))
    if not generated:
        raise ValueError('generated Swift projection client required')
    with tempfile.TemporaryDirectory(prefix='swift-nio-', dir=work) as scratch:
        package = Path(scratch)
        target = package / 'Sources/NIOProjection'
        target.mkdir(parents=True)
        shutil.copyfile(template, package / 'Package.swift')
        shutil.copyfile(lock, package / 'Package.resolved')
        (package / 'luxo-swift').symlink_to(sdk, target_is_directory=True)
        for file in (source / 'Projection.swift', *generated):
            shutil.copyfile(file, target / file.name)
        command = ['swift', 'build', '--package-path', str(package), '--scratch-path', str(package / 'build'),
                   '--cache-path', str(package / 'cache'), '--config-path', str(package / 'config'),
                   '--security-path', str(package / 'security'), '--configuration', 'release',
                   '--jobs', '4', '--force-resolved-versions', '--product', 'NIOProjection']
        subprocess.run(command, check=True, timeout=600)
        directory = subprocess.check_output([*command, '--show-bin-path'], text=True, timeout=120).strip()
        executable = (Path(directory) / 'NIOProjection').resolve(strict=True)
        executable.relative_to(package.resolve())
        if json.loads((package / 'Package.resolved').read_text())['pins'] != json.loads(lock.read_text())['pins']:
            raise ValueError('SwiftNIO projection must use the pinned SDK dependencies')
        shutil.copy2(executable, work / 'consumer')
        shutil.copy2(package / 'Package.swift', work / 'Package.swift')
        shutil.copy2(package / 'Package.resolved', work / 'Package.resolved')
        version = subprocess.check_output(['swift', '--version'], text=True).strip()
        (work / 'nio-build.json').write_text(json.dumps({'arguments': command, 'swift': version}, indent=2))


def main():
    source = Path(__file__).resolve().parent
    core = source.parents[2]
    evidence = Path(os.environ['LUXO_SQL_SCRATCH']).resolve()
    evidence.relative_to((core / '.tmp').resolve())
    sdk = Path(os.environ.get('LUXO_SWIFT_PATH', str(core.parent / 'luxo-swift'))).resolve()
    sources = sorted((sdk / 'Sources/LuxoClient').glob('*.swift'))
    if not sources:
        raise RuntimeError('Swift SDK sources are required')
    work = evidence / 'swift'
    work.mkdir()
    consumer = source / ('Projection.swift' if os.environ.get('LUXO_SQL_PROJECTION') == '1' else 'Consumer.swift')
    if os.environ.get('LUXO_SQL_PRECISION') == '1':
        consumer = source / 'Precision.swift'
    inferred = os.environ.get('LUXO_SQL_INFERRED') == '1'
    if inferred:
        consumer = source / 'Inferred.swift'
    if os.environ.get('LUXO_SQL_RELATIONS') == '1':
        consumer = source / 'Relations.swift'
    nio_projection = os.environ.get('LUXO_SQL_SWIFT_NIO') == '1'
    if nio_projection and consumer.name != 'Projection.swift':
        raise ValueError('LUXO_SQL_SWIFT_NIO requires the projection benchmark')
    runtime = work / 'runtime'
    runtime.mkdir()
    flags = ['-O', '-swift-version', '6', '-strict-concurrency=complete',
             '-warnings-as-errors', '-parse-as-library']
    run(['swiftc', *flags, '-enable-testing', '-emit-library', '-emit-module',
         '-module-name', 'LuxoClient', '-emit-module-path', str(runtime / 'LuxoClient.swiftmodule'),
         *map(str, sources), '-o', str(runtime / 'libLuxoClient.dylib')])
    flags += ['-I', str(runtime), '-L', str(runtime), '-l', 'LuxoClient',
              '-Xlinker', '-rpath', '-Xlinker', str(runtime)]
    generator = work / 'generator'
    run(['swiftc', *flags, str(source / 'Generate.swift'), '-o', str(generator)])
    run([str(generator), os.environ['LUXO_SQL_SCHEMA_ENDPOINT'], str(work / 'generated')])
    arguments = [*flags, str(consumer), str(source / 'Trust.swift'),
                 *map(str, sorted((work / 'generated').glob('*.swift'))), '-o', str(work / 'consumer')]
    analyzer = None
    if nio_projection:
        build_nio_projection(sdk, source, work)
    elif inferred:
        analyzer = build_inferred(sdk, core, work, arguments)
    else:
        run(['swiftc', *arguments])
    wait_for_projection_gate()
    run([str(work / 'consumer'), os.environ['LUXO_SQL_ENDPOINT'], os.environ['LUXO_SQL_CERTIFICATE']])
    files = [*sources, consumer, source / 'Trust.swift', source / 'Generate.swift', *work.rglob('*')]
    if nio_projection:
        files.extend([source / 'swift.py', *sdk.glob('Sources/LuxoNIO/*.swift')])
    if analyzer:
        files.extend([analyzer, source / 'swift.py', *sdk.glob('Sources/LuxoCompiler/*.swift'),
                      sdk / 'Sources/LuxoAnalyze/main.swift'])
    save_evidence(files, evidence, 'swift', core.parent)


if __name__ == '__main__':
    main()
