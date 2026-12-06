"""Build the Swift benchmark client from current sources and the server schema."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from schema_server import introspection


def run(command):
    subprocess.run(command, check=True, timeout=180)


def build(schema, output):
    source = Path(__file__).resolve().parent
    root = source.parents[3]
    sdk = root / "luxo-swift"
    sources = sorted((sdk / "Sources/LuxoClient").glob("*.swift"))
    if not sources:
        raise RuntimeError("Swift SDK sources required")
    output = output.resolve()
    output.relative_to((root / ".tmp").resolve())
    runtime = output / "runtime"
    runtime.mkdir(parents=True, exist_ok=True)
    flags = ["-O", "-whole-module-optimization", "-swift-version", "6", "-strict-concurrency=complete",
             "-warnings-as-errors", "-parse-as-library"]
    run(["swiftc", *flags, "-enable-testing", "-emit-library", "-emit-module",
         "-module-name", "LuxoClient", "-emit-module-path", str(runtime / "LuxoClient.swiftmodule"),
         *map(str, sources), "-o", str(runtime / "libLuxoClient.dylib")])
    flags += ["-I", str(runtime), "-L", str(runtime), "-lLuxoClient",
              "-Xlinker", "-rpath", "-Xlinker", str(runtime)]
    run(["swiftc", *flags, str(source / "Generate.swift"), "-o", str(output / "generator")])
    with introspection(schema.read_bytes()) as endpoint:
        run([str(output / "generator"), endpoint, str(output / "generated")])
    run(["swiftc", *flags, str(source / "Echo.swift"), str(source / "PinnedTrust.swift"),
         str(source / "MeasurementPhase.swift"),
         *map(str, sorted((output / "generated").glob("*.swift"))), "-o", str(output / "echo")])
    files = [*sources, *source.glob("*.swift"), *output.rglob("*")]
    (output / "sha256.json").write_text(json.dumps({str(p): hashlib.sha256(p.read_bytes()).hexdigest()
        for p in files if p.is_file()}, indent=2))


def build_nio(generated, output):
    source = Path(__file__).resolve().parent
    workspace = source.parents[3]
    output = output.resolve()
    output.relative_to((workspace / ".tmp").resolve())
    sources = sorted(generated.glob("*.swift"))
    if not sources:
        raise ValueError("generated Swift sources required")
    output.mkdir()
    nio = source / "nio"
    for name in ("Package.swift", "Package.resolved"):
        shutil.copyfile(nio / name, output / name)
    (output / "luxo-swift").symlink_to(workspace / "luxo-swift", target_is_directory=True)
    target = output / "Sources/NIOEcho"
    target.mkdir(parents=True)
    for file in (*sources, source / "Echo.swift", source / "MeasurementPhase.swift", nio / "NIOBenchmarkTransport.swift"):
        shutil.copyfile(file, target / file.name)
    options = ["--package-path", str(output), "--scratch-path", str(output / "build"),
               "--cache-path", str(output / "cache"), "--config-path", str(output / "config"),
               "--security-path", str(output / "security"), "--configuration", "release",
               "--jobs", "4", "--force-resolved-versions", "--product", "NIOEcho"]
    subprocess.run(["swift", "build", *options], check=True)
    directory = subprocess.check_output(["swift", "build", *options, "--show-bin-path"], text=True).strip()
    requested = json.loads((nio / "Package.resolved").read_text())["pins"]
    resolved = json.loads((output / "Package.resolved").read_text())["pins"]
    if requested != resolved:
        raise ValueError("SwiftNIO build differs from the pinned dependencies")
    shutil.copy2(Path(directory) / "NIOEcho", output / "echo")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("schema", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--nio-output", type=Path)
    args = parser.parse_args()
    build(args.schema, args.output)
    if args.nio_output:
        build_nio(args.output / "generated", args.nio_output)
