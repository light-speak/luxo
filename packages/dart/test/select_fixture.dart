import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:analyzer/dart/analysis/analysis_context_collection.dart';
import 'package:analyzer/dart/analysis/results.dart';
import 'package:analyzer/dart/ast/ast.dart';
import 'package:analyzer/dart/element/element.dart';
import 'package:analyzer/diagnostic/diagnostic.dart';
import 'package:build/build.dart';
import 'package:luxo_client/src/codegen.dart';
import 'package:test/test.dart';

const erasedFutureModels = '''
import 'package:luxo_client/luxo_client.dart';
abstract interface class Marker {}
class Child(final Selected<String> city, final Selected<String> secret) implements Marker;
class Envelope(final Selected<Child?> child);
class LuxoClient {
  Future<Child> getChild({String? select}) async => throw UnimplementedError();
  Future<Envelope> getEnvelope({String? select}) async => throw UnimplementedError();
}
void consume(Object? value) { print((value as Child?)?.secret.value); }
void consumeEnvelope(Object? value) { print((value as Envelope).child.value?.secret.value); }
''';

const erasedFutureBodies = {
  'cast object': '''
  final future = client.getChild();
  await future.then((row) { print(row.city.value); });
  final Object? erased = await (future as Future<Object?>);
  consume(erased);
''',
  'declared object': '''
  final Future<Object?> future = client.getChild();
  await future.then((row) { print((row as Child).city.value); });
  final erased = await future;
  consume(erased);
''',
  'declared dynamic': '''
  final Future<dynamic> future = client.getChild();
  await future.then((row) { print((row as Child).city.value); });
  final erased = await future;
  consume(erased);
''',
  'unmarked interface': '''
  final Future<Marker> future = client.getChild();
  await future.then((row) { print((row as Child).city.value); });
  final erased = await future;
  consume(erased);
''',
  'envelope object': '''
  final future = client.getEnvelope();
  await future.then((row) { print(row.child.value?.city.value); });
  final Object? erased = await (future as Future<Object?>);
  consumeEnvelope(erased);
''',
};

/// Compiles the launcher once without sharing the projects it runs.
class CliKernelFixture {
  CliKernelFixture(String source, this._prefix)
    : source = File(source).absolute.path;

  final String source;
  final String _prefix;
  final _scratch = Directory('.tmp').absolute;
  Directory? _compiled;
  late final String _scratchPath;
  late final String kernelPath;

  Future<void> prepare() async {
    await _scratch.create(recursive: true);
    _scratchPath = await _scratch.resolveSymbolicLinks();
    final output = await Directory(_scratchPath).createTemp(_prefix);
    _compiled = output;
    kernelPath = '${output.path}/launcher.dill';
    await _runDart([
      'compile',
      'kernel',
      source,
      '-o',
      kernelPath,
    ], timeout: const Duration(seconds: 25));
  }

  Future<void> close() async {
    final output = _compiled;
    if (output == null) return;
    if (FileSystemEntity.isLinkSync(output.path) ||
        output.parent.resolveSymbolicLinksSync() != _scratchPath) {
      throw StateError('Refusing cleanup outside owned CLI scratch');
    }
    await output.delete(recursive: true);
  }
}

/// Uses real resolved Dart libraries without starting a build daemon.
class SelectFixture implements Resolver {
  final Directory root;
  final Map<String, String> sources;
  final AnalysisContextCollection collection;
  final Map<String, ResolvedUnitResult> _units = {};
  int resolvedReads = 0;
  bool omitAST = false;

  SelectFixture._(this.root, this.sources, this.collection);

  static Future<SelectFixture> create(
    Map<String, String> sources, {
    Future<void> Function(Directory)? prepare,
  }) async {
    final temp = Directory('../../.tmp');
    await temp.create(recursive: true);
    final root = await Directory(await temp.resolveSymbolicLinks())
        .createTemp('dart-select-build-');
    try {
      await writeProject(root, sources);
      await prepare?.call(root);
      final assets = <String, String>{};
      final rootPath = root.uri.path;
      final lib = root.uri.resolve('lib');
      await for (final file in Directory.fromUri(lib).list(recursive: true)) {
        if (file is File && file.path.endsWith('.dart')) {
          final relative = Uri.decodeComponent(
            file.uri.path.substring(rootPath.length),
          );
          assets[relative] = await file.readAsString();
        }
      }
      final collection = AnalysisContextCollection(
        includedPaths: [lib.toFilePath()],
      );
      return SelectFixture._(root, assets, collection);
    } catch (_) {
      await root.delete(recursive: true);
      rethrow;
    }
  }

  /// Writes a fixture's sources and package config into an owned directory.
  static Future<void> writeProject(
    Directory root,
    Map<String, String> sources,
  ) async {
    for (final entry in sources.entries) {
      final file = File.fromUri(_fixtureUri(root, entry.key));
      await file.parent.create(recursive: true);
      await file.writeAsString(entry.value);
    }
    await _writePackageConfig(root);
  }

  static Future<void> _writePackageConfig(Directory root) async {
    final current = File('.dart_tool/package_config.json').absolute;
    final config =
        jsonDecode(await current.readAsString()) as Map<String, dynamic>;
    final packages = config['packages'] as List<dynamic>;
    for (final entry in packages.cast<Map<String, dynamic>>()) {
      entry['rootUri'] = current.uri
          .resolve(entry['rootUri'] as String)
          .toString();
    }
    packages.add({
      'name': 'fixture',
      'rootUri': root.uri.toString(),
      'packageUri': 'lib/',
      'languageVersion': '3.13',
    });
    final file = File('${root.path}/.dart_tool/package_config.json');
    await file.parent.create(recursive: true);
    await file.writeAsString(jsonEncode(config));
  }

  Future<ResolvedUnitResult> unit(String path) async {
    final absolute = _fixtureUri(root, path).toFilePath();
    final session = collection.contextFor(absolute).currentSession;
    final result = await session.getResolvedUnit(absolute);
    expect(result, isA<ResolvedUnitResult>());
    final resolved = result as ResolvedUnitResult;
    expect(
      resolved.diagnostics.where((d) => d.severity == Severity.error),
      isEmpty,
    );
    return resolved;
  }

  @override
  Future<bool> isLibrary(AssetId id) async => !(await unit(id.path)).isPart;

  @override
  Future<LibraryElement> libraryFor(
    AssetId id, {
    bool allowSyntaxErrors = false,
  }) async {
    final path = _fixtureUri(root, id.path).toFilePath();
    final session = collection.contextFor(path).currentSession;
    final result = await session.getResolvedLibrary(path);
    expect(result, isA<ResolvedLibraryResult>());
    final library = result as ResolvedLibraryResult;
    for (final unit in library.units) {
      expect(
        unit.diagnostics.where((d) => d.severity == Severity.error),
        isEmpty,
      );
      _units[unit.path] = unit;
    }
    return library.element;
  }

  @override
  Future<AstNode?> astNodeFor(Fragment fragment, {bool resolve = false}) async {
    expect(resolve, isTrue, reason: 'Selection needs resolved static types');
    resolvedReads++;
    if (omitAST) return null;
    return _units[(fragment as LibraryFragment).source.fullName]!.unit;
  }

  Future<void> close() async {
    await collection.dispose();
    await root.delete(recursive: true);
  }

  Future<void> runDart(List<String> arguments, {String? workingDirectory}) =>
      _runDart(arguments, workingDirectory: workingDirectory ?? root.path);

  @override
  dynamic noSuchMethod(Invocation invocation) => throw UnsupportedError(
    'Unexpected resolver call: ${invocation.memberName}',
  );
}

Future<void> _runDart(
  List<String> arguments, {
  String? workingDirectory,
  Duration timeout = const Duration(seconds: 60),
}) async {
  final process = await Process.start(
    Platform.resolvedExecutable,
    arguments,
    workingDirectory: workingDirectory,
  );
  final stdout = process.stdout.transform(utf8.decoder).join();
  final stderr = process.stderr.transform(utf8.decoder).join();
  final timer = Timer(timeout, () => process.kill(ProcessSignal.sigkill));
  try {
    final status = await process.exitCode;
    expect(status, 0, reason: '${await stdout}\n${await stderr}');
  } finally {
    timer.cancel();
  }
}

Uri _fixtureUri(Directory root, String path) =>
    root.uri.resolveUri(Uri(path: path));

Future<void> generateSelectionClient(
  Directory root, {
  Map<String, Object?>? schema,
}) async {
  final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
  final response = server.first.then((request) async {
    request.response.headers.contentType = ContentType.json;
    request.response.write(
      jsonEncode(
        schema ??
            {
              'models': {
                'User': {
                  'name': 'User',
                  'usage': 'output',
                  'fields': [
                    {'id': 1, 'name': 'id', 'type': 'Int'},
                    {'id': 2, 'name': 'name', 'type': 'String'},
                  ],
                },
              },
              'apis': {
                'getUser': {
                  'id': 1,
                  'name': 'getUser',
                  'module': 'user',
                  'returnType': 'User',
                },
              },
            },
      ),
    );
    await request.response.close();
  });
  try {
    await generate(
      endpoint: 'http://${server.address.host}:${server.port}/luvia',
      key: 'fixture',
      outDir: '${root.path}/lib/src/luxo',
    );
    await response;
  } finally {
    await server.close(force: true);
  }
}
