"""Generate the benchmark's Kotlin client and compile against the local SDK, offline."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from schema_server import introspection


def run(command, **kwargs):
    subprocess.run(command, check=True, timeout=180, **kwargs)


def bundle_runtime(entries, output):
    """Copy an ordered runtime classpath for execution from a Linux bundle directory."""
    root = Path(__file__).resolve().parents[4]
    output = output.resolve()
    output.relative_to((root / '.tmp').resolve())
    sources = [Path(entry).resolve(strict=True) for entry in entries]
    if not sources:
        raise ValueError('Runtime classpath must not be empty')
    for source in sources:
        if source.is_dir() and (source == output or source in output.parents):
            raise ValueError('Bundle must not be inside a classpath directory')
        if not source.is_dir() and source.suffix != '.jar':
            raise ValueError('Runtime entry must be a directory or JAR')
    output.mkdir(parents=True, exist_ok=False)
    runtime = output / 'runtime'
    runtime.mkdir()
    paths = []
    for index, source in enumerate(sources):
        name = f'{index:04d}' + ('.jar' if source.is_file() else '')
        destination = runtime / name
        if source.is_dir():
            shutil.copytree(source, destination)
        else:
            shutil.copyfile(source, destination)
        paths.append('runtime/' + name)
    (output / 'classpath.txt').write_text(':'.join(paths) + '\n')
    manifest = {str(path.relative_to(output)): hashlib.sha256(path.read_bytes()).hexdigest()
                for path in sorted(output.rglob('*')) if path.is_file()}
    (output / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')


def build(schema, output):
    source = Path(__file__).resolve().parent
    root = source.parents[3]
    package = root / "luxo/packages/kotlin"
    output = output.resolve()
    output.relative_to((root / ".tmp").resolve())
    output.mkdir(parents=True, exist_ok=True)
    temporary = output / "tmp"
    temporary.mkdir(exist_ok=True)
    java = ["java", "-Djava.io.tmpdir=" + str(temporary)]
    classpath = output / "classpath.txt"
    init = source / "classpath.gradle"
    offline = ["--offline"] if os.environ.get("LUXO_BENCH_OFFLINE") == "1" else []
    run([str(package / "gradlew"), *offline, "--no-daemon", "--warning-mode", "fail",
         "-Pkotlin.compiler.execution.strategy=in-process",
         "-I", str(init), "benchmarkClasspaths"], cwd=package,
        env=dict(os.environ, LUXO_BENCH_CLASSPATH_DIR=str(output)))
    cp = classpath.read_text().strip()
    compiler_cp = (output / "compiler-classpath.txt").read_text().strip()
    raw = schema.read_bytes()

    with introspection(raw) as endpoint:
        run(java + ["-cp", cp, "com.luxo.client.LuxoCodegenCli",
             endpoint, str(output / "generated"), "probe"],
            env=dict(os.environ, LUXO_INTROSPECTION_KEY="benchmark"))
    run(java + ["-cp", compiler_cp, "org.jetbrains.kotlin.cli.jvm.K2JVMCompiler", "-no-stdlib",
         "-no-reflect", "-Werror", "-jvm-target", "26", "-classpath", cp,
         # Benchmark-only access to the real SDK defaults; no public API or copied transport.
         "-Xfriend-paths=" + str((package / "build/classes/kotlin/main").resolve()), "-Xverify-ir=error", "-d",
         str(output / "classes"), str(source / "Echo.kt"), str(source / "shared/HttpClient.kt"),
         str(source / "shared/MeasurementPhase.kt"),
         *map(str, sorted((output / "generated").glob("*.kt")))])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("schema", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument('--bundle', type=Path, help='new portable runtime directory inside .tmp')
    args = parser.parse_args()
    build(args.schema, args.output)
    if args.bundle:
        bundle_runtime([args.output / 'classes',
                        *map(Path, (args.output / 'classpath.txt').read_text().strip().split(os.pathsep))],
                       args.bundle)
