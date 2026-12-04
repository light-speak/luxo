import 'dart:collection';
import 'dart:convert';
import 'dart:ffi';
import 'dart:io';
import 'dart:typed_data';

import 'package:luxo_client/src/builder/artifact_publish.dart';
import 'package:luxo_client/src/builder/selection_build.dart';
import 'package:luxo_client/src/builder/snapshot_names.dart';
import 'package:test/test.dart';

import 'select_fixture.dart';

const _minimal = {'lib/main.dart': 'void main() {}', 'asset.txt': 'original'};

final class _DeferredSnapshotByte extends ListBase<int> {
  final int Function() read;
  _DeferredSnapshotByte(this.read);

  @override
  int get length => 1;

  @override
  set length(int value) => throw UnsupportedError('Fixed-length input');

  @override
  int operator [](int index) {
    RangeError.checkValidIndex(index, this);
    return read();
  }

  @override
  void operator []=(int index, int value) =>
      throw UnsupportedError('Read-only input');
}

final class _SourceGraphUnavailable extends IOOverrides {
  final String graphPath;
  final Future<void> Function()? beforeFailure;
  _SourceGraphUnavailable(this.graphPath, {this.beforeFailure});

  @override
  File createFile(String path) => path == graphPath
      ? _UnavailableFile(beforeFailure)
      : super.createFile(path);
}

class _UnavailableFile implements File {
  final Future<void> Function()? beforeFailure;
  _UnavailableFile(this.beforeFailure);

  @override
  Future<bool> exists() async {
    await beforeFailure?.call();
    throw const FileSystemException('Source graph is unavailable');
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _SourceDirectoryWithTrailingSeparator implements Directory {
  final Directory source;

  _SourceDirectoryWithTrailingSeparator(this.source);

  @override
  Future<String> resolveSymbolicLinks() async =>
      '${await source.resolveSymbolicLinks()}${Platform.pathSeparator}';

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void _windowsDirectoryRecord(
  Uint8List storage,
  int offset,
  String name, {
  int next = 0,
}) {
  final record = ByteData.sublistView(storage);
  final units = name.codeUnits;
  record.setUint32(offset, next, Endian.little);
  record.setUint32(offset + 60, units.length * 2, Endian.little);
  for (var i = 0; i < units.length; i++) {
    record.setUint16(offset + 68 + i * 2, units[i], Endian.little);
  }
}

Matcher _windowsDirectoryError(String message) => throwsA(
  isA<StateError>().having((error) => error.message, 'message', message),
);

void main() {
  group('Windows directory page', () {
    test('decodes bounded UTF-16 names and ignores dot entries', () {
      final bytes = Uint8List.sublistView(Uint8List(272), 8, 256);
      _windowsDirectoryRecord(bytes, 0, '.', next: 72);
      _windowsDirectoryRecord(bytes, 72, '..', next: 72);
      _windowsDirectoryRecord(bytes, 144, '\uFEFF中文😀.txt');
      final page = WindowsDirectoryPage(bytes);
      final names = ['previous page'];
      page.appendNames(names);
      _windowsDirectoryRecord(bytes, 0, 'refilled page');
      page.appendNames(names);
      expect(names, ['previous page', '\uFEFF中文😀.txt', 'refilled page']);
    });

    test('rejects incomplete first and following headers', () {
      const message = 'Invalid native directory entry';
      expect(
        () => WindowsDirectoryPage(Uint8List(64)).appendNames([]),
        _windowsDirectoryError(message),
      );
      final bytes = Uint8List(160);
      _windowsDirectoryRecord(bytes, 0, 'a', next: 96);
      expect(
        () => WindowsDirectoryPage(bytes).appendNames([]),
        _windowsDirectoryError(message),
      );
    });

    test('uses only bytes returned in the current page', () {
      final bytes = Uint8List(160);
      _windowsDirectoryRecord(bytes, 0, 'first', next: 80);
      _windowsDirectoryRecord(bytes, 80, 'second');
      final page = WindowsDirectoryPage(bytes);
      final names = <String>[];
      page.appendNames(names, bytesWritten: 160);
      expect(names, ['first', 'second']);
      _windowsDirectoryRecord(bytes, 0, 'one');
      expect(
        () => page.appendNames([], bytesWritten: 72),
        _windowsDirectoryError('Invalid native build directory name'),
      );
      expect(
        () => page.appendNames([], bytesWritten: 161),
        _windowsDirectoryError('Invalid native directory byte count'),
      );
      names.clear();
      page.appendNames(names, bytesWritten: 74);
      expect(names, ['one']);
    });

    test('rejects empty odd and out-of-bounds filename lengths', () {
      for (final length in [0, 1, 14]) {
        // The larger backing store has space beyond the page view.
        final bytes = Uint8List.sublistView(Uint8List(256), 8, 88);
        _windowsDirectoryRecord(bytes, 0, 'a');
        ByteData.sublistView(bytes).setUint32(60, length, Endian.little);
        expect(
          () => WindowsDirectoryPage(bytes).appendNames([]),
          _windowsDirectoryError('Invalid native build directory name'),
          reason: 'filename length $length',
        );
      }
    });

    test('rejects every non-ABI-aligned next record', () {
      for (final next in [73, 74, 75, 76, 77, 78, 79]) {
        final bytes = Uint8List(256);
        _windowsDirectoryRecord(bytes, 0, 'a', next: next);
        _windowsDirectoryRecord(bytes, next, 'b');
        expect(
          () => WindowsDirectoryPage(bytes).appendNames([]),
          _windowsDirectoryError('Invalid native build directory offset'),
          reason: 'next offset with residue ${next % 8}',
        );
      }
    });

    test('rejects overlapping and out-of-bounds next records', () {
      for (final next in [64, 264]) {
        final bytes = Uint8List(256);
        _windowsDirectoryRecord(bytes, 0, 'a', next: next);
        expect(
          () => WindowsDirectoryPage(bytes).appendNames([]),
          _windowsDirectoryError('Invalid native build directory offset'),
          reason: 'next offset $next',
        );
      }
    });

    test('validates Windows components before following the next record', () {
      for (final name in ['a/b', r'a\b', 'a:b', '\x00']) {
        final bytes = Uint8List(256);
        _windowsDirectoryRecord(bytes, 0, name, next: 264);
        expect(
          () => WindowsDirectoryPage(bytes).appendNames([]),
          throwsA(isA<ArgumentError>()),
          reason: 'Windows component $name',
        );
      }
    });
  });

  test(
    'Windows snapshot enumeration clears empty and multipage workspaces',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      for (final count in [0, 850]) {
        final snapshot = SnapshotDirectory.create(fixture.root);
        addTearDown(snapshot.close);
        for (var index = 0; index < count; index++) {
          File('${snapshot.directory.path}/file-$index.txt')
              .createSync(exclusive: true);
        }
        snapshot.close();
        expect(snapshot.directory.existsSync(), isFalse);
      }
      expect(
        File('${fixture.root.path}/asset.txt').readAsStringSync(),
        'original',
      );
    },
    skip: !Platform.isWindows,
  );

  test(
    'native refresh preserves distinct source names beginning with U+FEFF',
    () async {
      const plain = 'assets/case.txt';
      const prefixed = 'assets/\uFEFFcase.txt';
      const twicePrefixed = 'assets/\uFEFF\uFEFFcase.txt';
      const contents = {
        plain: 'plain asset',
        prefixed: 'prefixed asset',
        twicePrefixed: 'twice prefixed asset',
        'assets/%EF%BB%BFcase.txt': 'literal URI escape',
        'assets/mid\uFEFFcase-%中文😀.txt': 'embedded U+FEFF',
      };
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      await Directory('${fixture.root.path}/assets').create();
      for (final MapEntry(:key, :value) in contents.entries) {
        final file = File('${fixture.root.path}/$key');
        await file.create(exclusive: true);
        await file.writeAsString(value);
      }
      for (final MapEntry(:key, :value) in contents.entries) {
        expect(await File('${fixture.root.path}/$key').readAsString(), value);
      }
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      for (final MapEntry(:key, :value) in contents.entries) {
        expect(
          await File('${build.directory.path}/$key').readAsString(),
          value,
        );
      }
      final source = File('${fixture.root.path}/$prefixed');
      final plainAsset = File('${build.directory.path}/$plain');
      final prefixedAsset = File('${build.directory.path}/$prefixed');
      final twicePrefixedAsset = File('${build.directory.path}/$twicePrefixed');

      final cacheTime = DateTime.utc(2000, 1, 1);
      await plainAsset.setLastModified(cacheTime);
      await source.delete();
      await build.refresh();
      expect((await plainAsset.lastModified()).toUtc(), cacheTime);
      expect(await prefixedAsset.exists(), isFalse);
      expect(await plainAsset.readAsString(), 'plain asset');
      expect(await twicePrefixedAsset.readAsString(), 'twice prefixed asset');

      await source.writeAsString('replacement asset');
      await build.refresh();
      expect(await prefixedAsset.readAsString(), 'replacement asset');
      expect(await plainAsset.readAsString(), 'plain asset');
      expect(await twicePrefixedAsset.readAsString(), 'twice prefixed asset');
      await build.close();
      expect(await build.directory.exists(), isFalse);
    },
  );

  test(
    'snapshot source filter preserves escaped native name identity',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      const anchor = '.luxo-snapshot-0123456789abcdef0123456789abcdef';
      const excludedDirectories = ['.git', anchor];
      const includedDirectories = [
        '\uFEFF.git',
        '\uFEFF$anchor',
        'nested/$anchor',
        '$anchor-extra',
      ];
      for (final path in [...excludedDirectories, ...includedDirectories]) {
        final asset = File('${fixture.root.path}/$path/asset-%中文😀.txt');
        await asset.create(recursive: true, exclusive: true);
        await asset.writeAsString('contents:$path');
      }
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      for (final path in excludedDirectories) {
        expect(
          await Directory('${build.directory.path}/$path').exists(),
          isFalse,
        );
      }
      for (final path in includedDirectories) {
        expect(
          await File('${build.directory.path}/$path/asset-%中文😀.txt')
              .readAsString(),
          'contents:$path',
        );
      }
    },
  );

  test('snapshot workspace uses the exact project folder', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final root = await Directory('${fixture.root.path}/\uFEFF项目-%😀').create();
    final sibling = await Directory('${fixture.root.path}/项目-%😀').create();
    final config = File('${root.path}/.dart_tool/package_config.json');
    await config.create(recursive: true);
    await config.writeAsString(
      jsonEncode({
        'configVersion': 2,
        'packages': [
          {
            'name': 'marked_project',
            'rootUri': root.uri.toString(),
            'packageUri': 'lib/',
            'languageVersion': '3.13',
          },
        ],
      }),
    );
    await File('${root.path}/asset.txt').writeAsString('owned root');
    final source = File('${root.path}/lib/asset.g.dart');
    await source.create(recursive: true);
    await source.writeAsString("const value = 'owned package';");
    final build = await SelectionBuild.prepare(root);
    expect(build.directory.parent.uri, Directory('${root.path}/.tmp').uri);
    addTearDown(build.close);
    expect(
      await File('${build.directory.path}/asset.txt').readAsString(),
      'owned root',
    );
    expect(await sibling.list().toList(), isEmpty);

    final snapshotName = build.directory.uri.pathSegments
        .where((part) => part.isNotEmpty)
        .last;
    expect(snapshotName, matches(r'^luxo-selection-[0-9a-f]{32}$'));
    final lookalike = File(
      '${sibling.path}/.tmp/$snapshotName/lib/asset.g.dart',
    );
    await lookalike.create(recursive: true, exclusive: true);
    await lookalike.writeAsString("const value = 'wrong package';");
    final probe = File('${fixture.root.path}/package_probe.dart');
    await probe.writeAsString('''
import 'package:marked_project/asset.g.dart';
void main() => print(value);
''');
    // Keep the config file location unmarked so this exercises its root URI.
    final packages = await File(
      '${build.directory.path}/.dart_tool/package_config.json',
    ).copy('${fixture.root.path}/probe-packages.json');
    final result = await Process.run(Platform.resolvedExecutable, [
      '--packages=${packages.path}',
      probe.path,
    ], workingDirectory: fixture.root.path);
    expect(result.exitCode, 0, reason: '${result.stderr}');
    expect((result.stdout as String).trim(), 'owned package');
    await build.close();
    expect(await build.directory.exists(), isFalse);
  });

  test(
    'snapshot refresh checks links using the exact marked asset path',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final preserved = File('${build.directory.path}/asset.txt');
      final link = Link('${build.directory.path}/\uFEFFcache.txt');
      await link.create(preserved.path);
      await File('${fixture.root.path}/\uFEFFcache.txt')
          .writeAsString('marked asset');
      await expectLater(
        build.refresh(),
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            contains('Build output contains a symlink'),
          ),
        ),
      );
      expect(await preserved.readAsString(), 'original');
      await link.delete();
      await build.refresh();
      expect(await File(link.path).readAsString(), 'marked asset');
    },
    skip: Platform.isWindows,
  );

  test('generated aggregate sources retain fields over real HTTP', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    final selections = <String>[];
    final serving = _serveCollections(server, selections);
    final source = _aggregateMain.replaceAll(
      'ENDPOINT',
      'http://127.0.0.1:${server.port}/luvia',
    );
    SelectFixture? fixture;
    SelectionBuild? build;
    try {
      fixture = await _collectionFixture(source);
      build = await SelectionBuild.prepare(fixture.root);
      await fixture.runDart([
        'lib/main.dart',
      ], workingDirectory: build.directory.path);
      expect(selections, List.filled(8, 'id,name'));
      expect(
        await File('${fixture.root.path}/lib/main.dart').readAsString(),
        source,
      );
    } finally {
      await build?.close();
      await fixture?.close();
      await server.close(force: true);
      await serving;
    }
  });

  test(
    'generated SDK override and explicit opaque selection preserve behavior',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final selections = <String>[];
      final serving = _serveCollections(server, selections);
      final source = _opaqueSelectionMain.replaceAll(
        'ENDPOINT',
        'http://127.0.0.1:${server.port}/luvia',
      );
      SelectFixture? fixture;
      SelectionBuild? build;
      try {
        fixture = await _collectionFixture(source);
        build = await SelectionBuild.prepare(fixture.root);
        await fixture.runDart([
          'lib/main.dart',
        ], workingDirectory: build.directory.path);
        expect(selections, ['name', 'id,name']);
        expect(
          await File('${fixture.root.path}/lib/main.dart').readAsString(),
          source,
        );
      } finally {
        await build?.close();
        await fixture?.close();
        await server.close(force: true);
        await serving;
      }
    },
  );

  for (final expression in [
    'print(users.first.displayName)',
    'final read = users.first.label; print(read())',
    'print(users.first.alias.value)',
    'consume([users.first])',
    "consume({'user': users.first})",
    'consume((user: users.first,))',
    'consume(() => users.first)',
    r'print("${users.first}")',
    'throw users.first',
    'final rows = <User?>[null]; rows[0] = users.first',
    'stored = users.first',
    'final holder = Holder(); holder.user = users.first',
  ]) {
    test('generated build rejects opaque model member: $expression', () async {
      final fixture = await _collectionFixture('''
import 'package:luxo_client/luxo_client.dart';
import 'src/luxo/client.dart';
import 'src/luxo/types.dart';
void consume(Object value) { print(value); }
User? stored;
class Holder { User? user; }
extension Labels on User {
  String get displayName => name.value;
  Selected<String> get alias => name;
  String label() => name.value;
}
Future<void> inspect(LuxoClient client) async {
  final users = await client.searchUsers();
  print(users.first.id.value);
  $expression;
}
''');
      try {
        await expectLater(
          SelectionBuild.prepare(fixture.root),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              contains('Cannot infer selection'),
            ),
          ),
        );
      } finally {
        await fixture.close();
      }
    });
  }

  test(
    'generated collection results send every field consumed downstream',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final selections = <String>[];
      final serving = _serveCollections(server, selections);
      final source = _collectionMain.replaceAll(
        'ENDPOINT',
        'http://127.0.0.1:${server.port}/luvia',
      );
      SelectFixture? fixture;
      SelectionBuild? build;
      try {
        fixture = await _collectionFixture(source);
        build = await SelectionBuild.prepare(fixture.root);
        await fixture.runDart([
          'lib/main.dart',
        ], workingDirectory: build.directory.path);
        expect(selections, [...List.filled(6, 'id,name'), 'name']);
        expect(
          await File('${fixture.root.path}/lib/main.dart').readAsString(),
          source,
        );
      } finally {
        await build?.close();
        await fixture?.close();
        await server.close(force: true);
        await serving;
      }
    },
  );

  for (final expression in [
    'users.where(matches).map((user) => user.id.value).toList()',
    'users.first.id.value.toString() + users.first.map()',
    'users.where((user) => user.id.value.toString() == "1").map((user) => user).first.name.value',
  ]) {
    test('collection builds reject untraceable fields: $expression', () async {
      final fixture = await _collectionFixture('''
import 'src/luxo/client.dart';
import 'src/luxo/types.dart';
bool matches(User user) => user.name.value.isNotEmpty;
extension Label on User { String map() => name.value; }
Future<void> inspect(LuxoClient client) async {
  final users = await client.searchUsers();
  print($expression);
}
''');
      try {
        await expectLater(
          SelectionBuild.prepare(fixture.root),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              contains('Cannot infer selection'),
            ),
          ),
        );
      } finally {
        await fixture.close();
      }
    });
  }

  test(
    'generated stream callback wrappers survive the build overlay',
    () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final serving = _serveWrappedStream(server);
      final source = _wrappedStreamMain.replaceAll(
        'ENDPOINT',
        'ws://127.0.0.1:${server.port}/luvia',
      );
      SelectFixture? fixture;
      SelectionBuild? build;
      try {
        fixture = await SelectFixture.create(
          {'lib/main.dart': source},
          prepare: (root) =>
              generateSelectionClient(root, schema: _streamSchema),
        );
        build = await SelectionBuild.prepare(fixture.root);
        Future<void> serverMustRemainActive() async {
          await serving;
          throw StateError('stream server stopped before the client');
        }

        await Future.any([
          fixture.runDart([
            'lib/main.dart',
          ], workingDirectory: build.directory.path),
          serverMustRemainActive(),
        ]);
        expect(
          await File('${fixture.root.path}/lib/main.dart').readAsString(),
          source,
        );
      } finally {
        await build?.close();
        await fixture?.close();
        await server.close(force: true);
        await serving;
      }
    },
  );
  test(
    'Flutter generated plugin links are excluded from source snapshots',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      SelectionBuild? build;
      try {
        for (final path in [
          'ios/.symlinks',
          'macos/Pods',
          'linux/flutter/ephemeral',
          'windows/flutter/ephemeral/.plugin_symlinks',
        ]) {
          final directory = Directory('${fixture.root.path}/$path');
          await directory.create(recursive: true);
          await Link('${directory.path}/plugin').create(fixture.root.path);
        }
        build = await SelectionBuild.prepare(fixture.root);
        expect(
          await File('${build.directory.path}/asset.txt').readAsString(),
          'original',
        );
        expect(
          await Directory('${build.directory.path}/ios/.symlinks').exists(),
          isFalse,
        );
      } finally {
        await build?.close();
        await fixture.close();
      }
    },
  );
  for (final usePart in [false, true]) {
    test('hidden client types receive plan imports (part: $usePart)', () async {
      const client = r'''import 'package:luxo_client/luxo_client.dart';
class User(final Selected<int> id);
class LuxoClient {
  static PreparedSelection $prepareSelection(String text) => PreparedSelection(text);
  Future<User> getUser(int id, {String? select, PreparedSelection? $selectionPlan}) async {
    if ($selectionPlan == null || $selectionPlan.text != select) throw StateError('missing plan');
    return User(Selected.value(id));
  }
}

LuxoClient makeClient() => LuxoClient();
''';
      const main = "import 'factory.dart' show makeClient; part 'calls.dart';";
      const calls = r'''part of 'main.dart';
final $luxoSelectionClient0 = 42;
Future<void> main() async {
  final user = await makeClient().getUser(1);
  if (user.id.value != 1) throw StateError('wrong result');
  final next = await makeClient().getUser(2);
  if (next.id.value != 2) throw StateError('wrong second result');
}
''';
      final sources = {
        'lib/main.dart': usePart
            ? main
            : "import 'factory.dart' show makeClient;" +
                  calls.replaceFirst("part of 'main.dart';", ''),
        if (usePart) 'lib/calls.dart': calls,
      };
      final fixture = await SelectFixture.create({
        'lib/src/luxo/client.dart': client,
        'lib/factory.dart': "export 'src/luxo/client.dart' show makeClient;",
        ...sources,
      });
      SelectionBuild? build;
      try {
        build = await SelectionBuild.prepare(fixture.root);
        await fixture.runDart([
          'lib/main.dart',
        ], workingDirectory: build.directory.path);
        final root = await File('${build.directory.path}/lib/main.dart')
            .readAsString();
        expect(
          RegExp(r'as \$luxoSelectionClient0_').allMatches(root).length,
          1,
        );
        for (final entry in sources.entries) {
          expect(
            await File('${fixture.root.path}/${entry.key}').readAsString(),
            entry.value,
          );
          final staged = await File('${build.directory.path}/${entry.key}')
              .readAsString();
          expect(staged.split('\n').length, entry.value.split('\n').length);
        }
        await build.refresh();
        await fixture.runDart([
          'lib/main.dart',
        ], workingDirectory: build.directory.path);
      } finally {
        await build?.close();
        await fixture.close();
      }
    });
  }
  test(
    'release output rejects overwrites and escapes before creating directories',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      final outside = await Directory('../../.tmp')
          .createTemp('dart-output-boundary-');
      SelectionBuild? build;
      try {
        build = await SelectionBuild.prepare(fixture.root);
        for (final path in [
          '',
          '../escape',
          '/escape',
          'file:///escape',
          'out?query',
          'out#fragment',
        ]) {
          await expectLater(build.prepareOutput(path), throwsArgumentError);
        }
        await expectLater(build.prepareOutput('asset.txt'), throwsStateError);
        await Link('${fixture.root.path}/linked').create(outside.absolute.path);
        await expectLater(
          build.prepareOutput('linked/new/app'),
          throwsArgumentError,
        );
        expect(await Directory('${outside.path}/new').exists(), isFalse);
        final destination = await build.prepareOutput('.tmp/output/app');
        expect(await destination.destination.exists(), isFalse);
        expect(await destination.destination.parent.exists(), isTrue);
        expect(
          await File('${fixture.root.path}/asset.txt').readAsString(),
          'original',
        );
      } finally {
        await build?.close();
        await fixture.close();
        await outside.delete(recursive: true);
      }
    },
  );
  test('a missing Darwin snapshot ACL requires ENOENT', () {
    const path = 'build-snapshot';
    expect(() => requireDarwinSnapshotACLAbsent(path, 2), returnsNormally);
    for (final error in [0, 3, 5, 12, 13]) {
      expect(
        () => requireDarwinSnapshotACLAbsent(path, error),
        throwsA(
          isA<FileSystemException>()
              .having(
                (failure) => failure.message,
                'message',
                'Cannot inspect build directory ACL',
              )
              .having((failure) => failure.path, 'path', path)
              .having((failure) => failure.osError?.errorCode, 'errno', error),
        ),
      );
    }
  });

  test('Darwin ACL policy refuses unknown tags, flag values and grants', () {
    expect(classifyDarwinSnapshotACLTag(1), DarwinSnapshotACLTag.allow);
    expect(classifyDarwinSnapshotACLTag(2), DarwinSnapshotACLTag.deny);
    for (final tag in [0, 3, 4, 0xff]) {
      expect(classifyDarwinSnapshotACLTag(tag), DarwinSnapshotACLTag.unknown);
    }

    expect(decodeDarwinSnapshotACLFlag(0), isFalse);
    expect(decodeDarwinSnapshotACLFlag(1), isTrue);
    for (final value in [-1, 2, 0xff]) {
      expect(decodeDarwinSnapshotACLFlag(value), isNull);
    }

    const readAttributes = 1 << 7;
    const list = 1 << 1;
    const writeAttributes = 1 << 8;
    const unknown = 1 << 30;
    for (final private in [false, true]) {
      for (final permissions in [0, readAttributes]) {
        expect(
          classifyDarwinSnapshotACLGrant(permissions, private: private),
          DarwinSnapshotACLGrant.allow,
        );
      }
      for (final permissions in [writeAttributes, readAttributes | unknown]) {
        expect(
          classifyDarwinSnapshotACLGrant(permissions, private: private),
          DarwinSnapshotACLGrant.deny,
        );
      }
    }
    expect(
      classifyDarwinSnapshotACLGrant(readAttributes | list, private: false),
      DarwinSnapshotACLGrant.requireNoInheritance,
    );
    expect(
      classifyDarwinSnapshotACLGrant(readAttributes | list, private: true),
      DarwinSnapshotACLGrant.deny,
    );
  });

  test('failed prepare cleans its snapshot and can retry', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final source = File('${fixture.root.path}/lib/main.dart');
    const invalid = "void main() { final int value = 'wrong'; print(value); }";
    await source.writeAsString(invalid);
    await expectLater(
      SelectionBuild.prepare(fixture.root),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          contains('Invalid source lib/main.dart'),
        ),
      ),
    );
    expect(await source.readAsString(), invalid);
    final scratch = Directory('${fixture.root.path}/.tmp');
    expect(await scratch.list().toList(), isEmpty);

    await source.writeAsString(_minimal['lib/main.dart']!);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    expect(
      await File('${build.directory.path}/asset.txt').readAsString(),
      'original',
    );
    await build.close();
    await build.close();
    expect(await scratch.list().toList(), isEmpty);
  });

  test(
    'failed prepare keeps both errors when scratch cleanup is blocked',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0770');
      try {
        await expectLater(
          IOOverrides.runWithIOOverrides(
            () => SelectionBuild.prepare(fixture.root),
            _SourceGraphUnavailable(
              '${fixture.root.path}/.dart_tool/package_graph.json',
              beforeFailure: () => _setMode(scratch, '0550'),
            ),
          ),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              allOf(
                contains('Source graph is unavailable'),
                contains('Cannot move build output'),
              ),
            ),
          ),
        );
      } finally {
        await _setMode(scratch, '0770');
      }

      final retained = (await scratch.list().toList()).single.path;
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      expect(build.directory.path, isNot(retained));
      await build.close();
      expect((await scratch.list().toList()).single.path, retained);
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
    },
    skip: Platform.isWindows,
  );

  for (final (name, removeStagedFile, removeStagedParent) in const [
    ('snapshot refresh retires a present managed file', false, false),
    ('snapshot refresh retires an already absent managed file', true, false),
    (
      'snapshot refresh retires a file whose staging parent is absent',
      true,
      true,
    ),
  ]) {
    test(name, () async {
      const relative = 'assets/retired.txt';
      final fixture = await SelectFixture.create({
        ..._minimal,
        relative: 'retired',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File.fromUri(build.directory.uri.resolve(relative));
      expect(await staged.readAsString(), 'retired');
      if (removeStagedFile) await staged.delete();
      if (removeStagedParent) await staged.parent.delete();
      await File.fromUri(fixture.root.uri.resolve(relative)).delete();
      final compilerNote = File('${build.directory.path}/compiler-note.txt');
      await compilerNote.writeAsString('compiler state');
      await build.refresh();
      expect(await staged.exists(), isFalse);
      expect(await staged.parent.exists(), !removeStagedParent);
      expect(await compilerNote.readAsString(), 'compiler state');
      expect(
        await File('${build.directory.path}/lib/main.dart').readAsString(),
        'void main() {}',
      );
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
      await build.close();
      await build.close();
      expect(await build.directory.exists(), isFalse);
    });
  }

  test(
    'snapshot refresh retries retirement after a staging permission error',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        markTestSkipped('requires an unprivileged user');
        return;
      }
      const relative = 'assets/retired.txt';
      final fixture = await SelectFixture.create({
        ..._minimal,
        relative: 'retired',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File.fromUri(build.directory.uri.resolve(relative));
      await File.fromUri(fixture.root.uri.resolve(relative)).delete();
      await _setMode(staged.parent, '0000');
      try {
        await expectLater(
          build.refresh(),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot open build directory',
                )
                .having((error) => error.path, 'path', staged.parent.path)
                .having((error) => error.osError?.errorCode, 'errno', 13),
          ),
        );
      } finally {
        await _setMode(staged.parent, '0700');
      }
      expect(await staged.readAsString(), 'retired');
      await build.refresh();
      expect(await staged.exists(), isFalse);
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
      await build.close();
      expect(await build.directory.exists(), isFalse);
    },
    skip: Platform.isWindows,
  );

  test('snapshot refresh can retry after a read-only staged file rejects replacement', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final staged = File('${build.directory.path}/asset.txt');
    await File('${fixture.root.path}/asset.txt').writeAsString('updated');
    final setReadOnly = await Process.run('attrib.exe', ['+r', staged.path]);
    expect(setReadOnly.exitCode, 0, reason: '${setReadOnly.stderr}');
    try {
      await expectLater(
        build.refresh(),
        throwsA(
          isA<FileSystemException>().having(
            (error) => error.message,
            'message',
            'Cannot replace build output',
          ),
        ),
      );
      expect(await staged.readAsString(), 'original');
      expect(
        await build.directory
            .list()
            .where(
              (entry) => entry.uri.pathSegments.last.startsWith('.luxo-write-'),
            )
            .toList(),
        isEmpty,
      );
    } finally {
      final clearReadOnly = await Process.run('attrib.exe', [
        '-r',
        staged.path,
      ]);
      expect(clearReadOnly.exitCode, 0, reason: '${clearReadOnly.stderr}');
    }
    await build.refresh();
    expect(await staged.readAsString(), 'updated');
    await build.close();
    expect(await build.directory.exists(), isFalse);
  }, skip: !Platform.isWindows);

  test('snapshot rollback accepts a temporary file already removed', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final snapshot = SnapshotDirectory.create(fixture.root);
    addTearDown(snapshot.close);
    const relative = 'asset.txt';
    final staged = File.fromUri(snapshot.directory.uri.resolve(relative));
    snapshot.writeIfChanged(relative, utf8.encode('original'));
    final missingInput = File.fromUri(fixture.root.uri.resolve('missing.txt'));
    FileSystemException? readFailure;
    final bytes = _DeferredSnapshotByte(() {
      final temporary = snapshot.directory
          .listSync(followLinks: false)
          .whereType<File>()
          .singleWhere(
            (entry) => entry.uri.pathSegments.last.startsWith('.luxo-write-'),
          );
      _deleteOpenSnapshotFixture(temporary);
      try {
        return missingInput.readAsBytesSync().single;
      } on FileSystemException catch (error) {
        readFailure = error;
        rethrow;
      }
    });

    expect(
      () => snapshot.writeIfChanged(relative, bytes),
      throwsA(
        isA<FileSystemException>()
            .having((error) => error.path, 'missing input', missingInput.path)
            .having(
              (error) => identical(error, readFailure),
              'original error',
              isTrue,
            ),
      ),
    );
    expect(staged.readAsStringSync(), 'original');
    expect(snapshot.directory.listSync(), hasLength(1));

    snapshot.writeIfChanged(relative, utf8.encode('updated'));
    expect(staged.readAsStringSync(), 'updated');
    snapshot.close();
    expect(snapshot.directory.existsSync(), isFalse);
  });

  test(
    'snapshot refresh retries a Windows read blocked by a byte-range lock',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File.fromUri(build.directory.uri.resolve('asset.txt'));
      final source = File.fromUri(fixture.root.uri.resolve('asset.txt'));
      Future<Set<String>> roster() => build.directory
          .list(followLinks: false)
          .map((entry) => entry.path)
          .toSet();
      final before = await roster();
      await source.writeAsString('updated');
      final locked = await staged.open(mode: FileMode.append);
      try {
        await locked.lock(FileLock.exclusive, 0, 1);
        try {
          await expectLater(
            build.refresh(),
            throwsA(
              isA<FileSystemException>()
                  .having(
                    (error) => error.message,
                    'operation',
                    'Cannot transfer build output',
                  )
                  .having(
                    (error) => error.osError?.errorCode,
                    'Win32 error',
                    33,
                  ),
            ),
          );
          await locked.setPosition(0);
          expect(await locked.read(8), utf8.encode('original'));
          expect(await roster(), before);
        } finally {
          await locked.unlock(0, 1);
        }
      } finally {
        await locked.close();
      }
      await build.refresh();
      expect(await staged.readAsString(), 'updated');
      expect(await roster(), before);
      await build.close();
      expect(await build.directory.exists(), isFalse);
      expect(await source.readAsString(), 'updated');
    },
    skip: !Platform.isWindows,
  );

  test(
    'snapshot refresh removes its temporary write after Darwin rename fails',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File.fromUri(build.directory.uri.resolve('asset.txt'));
      final source = File.fromUri(fixture.root.uri.resolve('asset.txt'));
      final before = await build.directory
          .list()
          .map((entry) => entry.path)
          .toSet();
      await source.writeAsString('updated');

      Future<void> setImmutable(String flag) async {
        final result = await Process.run('chflags', [flag, staged.path]);
        expect(result.exitCode, 0, reason: '${result.stderr}');
      }

      await setImmutable('uchg');
      try {
        await expectLater(
          build.refresh(),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot move build output',
                )
                .having((error) => error.osError?.errorCode, 'errno', 1),
          ),
        );
        expect(await staged.readAsString(), 'original');
        expect(
          await build.directory.list().map((entry) => entry.path).toSet(),
          before,
        );
      } finally {
        await setImmutable('nouchg');
      }
      await build.refresh();
      expect(await staged.readAsString(), 'updated');
      await build.close();
      expect(await build.directory.exists(), isFalse);
      expect(await source.readAsString(), 'updated');
    },
    skip: !Platform.isMacOS,
  );

  test(
    'snapshot write retains its original error when temporary cleanup fails',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        markTestSkipped('requires an unprivileged user');
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final snapshot = SnapshotDirectory.create(fixture.root);
      addTearDown(snapshot.close);
      snapshot.writeIfChanged('assets/keep.txt', [1]);
      final directory = Directory.fromUri(
        snapshot.directory.uri.resolve('assets/'),
      );
      final failure = StateError('write input failed');
      final bytes = _DeferredSnapshotByte(() {
        final result = Process.runSync('chmod', ['0500', directory.path]);
        expect(result.exitCode, 0, reason: '${result.stderr}');
        throw failure;
      });

      try {
        snapshot.writeIfChanged('assets/new.txt', bytes);
        fail('expected original write and temporary cleanup failures');
      } on SnapshotCleanupException catch (error, stack) {
        expect(error.cause, same(failure));
        expect(error.cleanupError, isA<FileSystemException>());
        expect(
          error.path,
          startsWith(directory.uri.resolve('.luxo-write-').toFilePath()),
        );
        expect(stack.toString(), contains('_DeferredSnapshotByte.[]'));
      } finally {
        await _setMode(directory, '0700');
      }
      expect(
        await File.fromUri(directory.uri.resolve('new.txt')).exists(),
        isFalse,
      );
      expect(
        await File.fromUri(directory.uri.resolve('keep.txt')).readAsBytes(),
        [1],
      );
      snapshot.close();
      expect(await snapshot.directory.exists(), isFalse);
    },
    skip: !Platform.isLinux && !Platform.isMacOS,
  );

  test(
    'snapshot close preserves recovery entries after their parent is moved',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        markTestSkipped('requires an unprivileged user');
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final snapshot = SnapshotDirectory.create(fixture.root);
      addTearDown(snapshot.releaseHandles);
      snapshot.writeIfChanged('assets/shape/item.txt', [1]);
      final parent = Directory.fromUri(
        snapshot.directory.uri.resolve('assets/'),
      );
      final bytes = _DeferredSnapshotByte(() {
        final result = Process.runSync('chmod', ['0500', parent.path]);
        expect(result.exitCode, 0, reason: '${result.stderr}');
        throw StateError('staging failed');
      });
      try {
        expect(
          () => snapshot.reconcileShapes({'assets/shape': bytes}),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              contains('Could not recover build shape'),
            ),
          ),
        );
      } finally {
        await _setMode(parent, '0700');
      }
      final moved = await parent.rename(
        snapshot.directory.uri.resolve('detached').toFilePath(),
      );
      final recovery = moved
          .listSync()
          .where(
            (entry) => entry.uri.pathSegments.last.startsWith('.luxo-shape-'),
          )
          .single;
      expect(
        snapshot.close,
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            contains(recovery.uri.pathSegments.last),
          ),
        ),
      );
      expect(snapshot.isClosed, isTrue);
      expect(snapshot.requireVisible, throwsStateError);
      expect(
        await File.fromUri(moved.uri.resolve('shape/item.txt')).readAsBytes(),
        [1],
      );
      expect(
        await FileSystemEntity.type(recovery.path),
        FileSystemEntityType.file,
      );
      snapshot.close();
    },
    skip: !Platform.isLinux && !Platform.isMacOS,
  );

  test(
    'snapshot resolves many case-only sibling names in one refresh',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final snapshot = SnapshotDirectory.create(fixture.root);
      addTearDown(snapshot.close);
      final prepared = <String, List<int>>{};
      for (var index = 0; index < 128; index++) {
        snapshot.writeIfChanged('assets/Item$index.txt', [index]);
        prepared['assets/item$index.txt'] = [index + 1];
      }
      if (!File.fromUri(snapshot.directory.uri.resolve('assets/item0.txt'))
          .existsSync()) {
        markTestSkipped('requires a case-insensitive volume');
        return;
      }
      final outputs = snapshot.reconcileShapes(prepared);
      expect(outputs.length, prepared.length);
      expect(outputs.keys, contains('assets/Item0.txt'));
      for (final entry in outputs.entries) {
        snapshot.writeIfChanged(entry.key, entry.value);
      }
      snapshot.retireMissing(outputs);
      for (var index = 0; index < 128; index++) {
        expect(
          File.fromUri(snapshot.directory.uri.resolve('assets/item$index.txt'))
              .readAsBytesSync(),
          [index + 1],
        );
      }
    },
  );

  test('snapshot cleanup preserves native POSIX name bytes', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final snapshot = SnapshotDirectory.create(fixture.root);
    addTearDown(snapshot.releaseHandles);
    final native = DynamicLibrary.process();
    final malloc = native
        .lookupFunction<
          Pointer<Uint8> Function(Size),
          Pointer<Uint8> Function(int)
        >('malloc');
    final free = native
        .lookupFunction<
          Void Function(Pointer<Uint8>),
          void Function(Pointer<Uint8>)
        >('free');
    final mkdir = native
        .lookupFunction<
          Int Function(Pointer<Uint8>, Uint32),
          int Function(Pointer<Uint8>, int)
        >('mkdir');
    final bytes = [
      ...utf8.encode('${snapshot.directory.path}/native-'),
      0x80,
      0,
    ];
    final path = malloc(bytes.length);
    expect(path, isNot(nullptr));
    try {
      path.asTypedList(bytes.length).setAll(0, bytes);
      expect(mkdir(path, 0x1c0), 0);
    } finally {
      free(path);
    }
    snapshot.writeIfChanged('native-\uFFFD/keep.txt', [1]);
    snapshot.close();
    expect(await snapshot.directory.exists(), isFalse);
  }, skip: !Platform.isLinux);

  for (final denyRoot in [true, false]) {
    final deniedName = denyRoot ? 'root' : 'child';
    test(
      'snapshot close retries when POSIX cannot open the $deniedName directory',
      () async {
        if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
          markTestSkipped('requires an unprivileged user');
          return;
        }
        const asset = 'assets/staged.txt';
        final fixture = await SelectFixture.create({
          ..._minimal,
          asset: 'staged',
        });
        addTearDown(fixture.close);
        final build = await SelectionBuild.prepare(fixture.root);
        addTearDown(build.close);
        final scratch = build.directory.parent;
        Directory denied(Directory root) =>
            denyRoot ? root : Directory.fromUri(root.uri.resolve('assets/'));

        await _setMode(denied(build.directory), '0000');
        late final Directory retained;
        try {
          await expectLater(
            build.close(),
            throwsA(
              isA<FileSystemException>()
                  .having(
                    (error) => error.message,
                    'message',
                    'Cannot open build directory',
                  )
                  .having((error) => error.osError?.errorCode, 'errno', 13),
            ),
          );
          expect(await build.directory.exists(), denyRoot);
          retained = (await scratch.list(followLinks: false).toList())
              .whereType<Directory>()
              .single;
          if (!denyRoot) {
            expect(
              SnapshotDirectory.isProjectAnchorName(
                retained.uri.pathSegments.where((part) => part.isNotEmpty).last,
              ),
              isTrue,
            );
          }
        } finally {
          for (final entry
              in (await scratch.list(followLinks: false).toList())
                  .whereType<Directory>()) {
            await _setMode(denied(entry), '0700');
          }
        }

        expect(
          await File.fromUri(retained.uri.resolve(asset)).readAsString(),
          'staged',
        );
        await build.close();
        expect(await scratch.list().toList(), isEmpty);
        expect(
          await File.fromUri(fixture.root.uri.resolve(asset)).readAsString(),
          'staged',
        );
      },
      skip: !Platform.isMacOS && !Platform.isLinux,
    );
  }

  test(
    'snapshot close retries after a Windows read-only file denies deletion',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File.fromUri(build.directory.uri.resolve('asset.txt'));
      final source = File.fromUri(fixture.root.uri.resolve('asset.txt'));

      await _setWindowsReadOnly(staged, true);
      try {
        await expectLater(
          build.close(),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot remove build output',
                )
                .having(
                  (error) => error.osError,
                  'native error',
                  isA<OSError>(),
                ),
          ),
        );
        expect(await staged.readAsString(), 'original');
        expect(build.requireWorkspace, throwsStateError);
        expect(build.prepareArtifact, throwsStateError);
        await expectLater(
          build.prepareOutput('closed-output/app'),
          throwsStateError,
        );
        await expectLater(build.refresh(), throwsStateError);
        expect(
          await Directory('${fixture.root.path}/closed-output').exists(),
          isFalse,
        );
      } finally {
        if (await staged.exists()) await _setWindowsReadOnly(staged, false);
      }

      await build.close();
      expect(await build.directory.exists(), isFalse);
      expect(await source.readAsString(), 'original');
    },
    skip: !Platform.isWindows,
  );

  test('snapshot refresh rejects a Windows junction and can retry', () async {
    const relative = 'assets/entry.txt';
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);

    final source = File.fromUri(fixture.root.uri.resolve(relative));
    await source.parent.create();
    await source.writeAsString('source entry');
    final staged = File.fromUri(build.directory.uri.resolve(relative));
    final junction = staged.parent;
    final target = await Directory.fromUri(
      fixture.root.uri.resolve('.tmp/junction-target'),
    ).create();
    final sentinel = await File.fromUri(target.uri.resolve('entry.txt'))
        .writeAsString('target entry');

    expect(await junction.exists(), isFalse);
    try {
      await _updateWindowsFixtureJunction(junction, target, create: true);
      expect(
        await FileSystemEntity.identical(staged.path, sentinel.path),
        isTrue,
      );
      await expectLater(
        build.refresh(),
        throwsA(
          anyOf(
            isA<StateError>().having(
              (error) => error.message,
              'junction attributes',
              allOf(
                startsWith('Build directory is a link or has the wrong type: '),
                endsWith(r'\assets'),
              ),
            ),
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'component open',
                  'Cannot prepare output component',
                )
                .having((error) => error.path, 'component', 'assets')
                .having((error) => error.osError, 'OS error', isNotNull),
          ),
        ),
      );
      expect(await sentinel.readAsString(), 'target entry');
      expect(
        await FileSystemEntity.identical(staged.path, sentinel.path),
        isTrue,
      );
    } finally {
      await _updateWindowsFixtureJunction(junction, target, create: false);
    }

    expect(await junction.exists(), isFalse);
    await build.refresh();
    expect(await staged.readAsString(), 'source entry');
    expect(
      await FileSystemEntity.identical(staged.path, sentinel.path),
      isFalse,
    );
    await build.close();
    expect(await build.directory.exists(), isFalse);
    expect(await source.readAsString(), 'source entry');
    expect(await sentinel.readAsString(), 'target entry');
  }, skip: !Platform.isWindows);

  test(
    'snapshot prepare retries after initial scratch creation is denied',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        markTestSkipped('requires an unprivileged user');
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = Directory('${fixture.root.path}/.tmp');
      expect(await scratch.exists(), isFalse);
      await _setMode(fixture.root, '0500');
      try {
        await expectLater(
          SelectionBuild.prepare(fixture.root),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot create build directory',
                )
                .having((error) => error.path, 'path', scratch.path)
                .having((error) => error.osError?.errorCode, 'errno', 13),
          ),
        );
      } finally {
        await _setMode(fixture.root, '0700');
      }
      expect(await scratch.exists(), isFalse);
      expect(
        await fixture.root
            .list()
            .where(
              (entry) => SnapshotDirectory.isProjectAnchorName(
                entry.uri.pathSegments
                    .where((segment) => segment.isNotEmpty)
                    .last,
              ),
            )
            .toList(),
        isEmpty,
      );
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      await build.close();
      expect(await scratch.list().toList(), isEmpty);
    },
    skip: Platform.isWindows,
  );

  test(
    'snapshot prepare retries after Windows denies scratch subdirectories',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}\\.tmp').create();
      const everyone = '*S-1-1-0';
      final deny = await Process.run('icacls.exe', [
        scratch.path,
        '/deny',
        '$everyone:(AD)',
      ]);
      try {
        expect(deny.exitCode, 0, reason: '${deny.stdout}${deny.stderr}');
        await expectLater(
          SelectionBuild.prepare(fixture.root),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot prepare output component',
                )
                .having(
                  (error) => error.path,
                  'component',
                  startsWith('luxo-selection-'),
                )
                .having((error) => error.osError?.errorCode, 'win32', 5),
          ),
        );
        expect(await scratch.list().toList(), isEmpty);
      } finally {
        final restore = await Process.run('icacls.exe', [
          scratch.path,
          '/remove:d',
          everyone,
        ]);
        expect(
          restore.exitCode,
          0,
          reason: '${restore.stdout}${restore.stderr}',
        );
      }
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      expect(
        await File('${build.directory.path}\\asset.txt').readAsString(),
        'original',
      );
      await build.close();
      expect(await scratch.list().toList(), isEmpty);
    },
    skip: !Platform.isWindows,
  );

  for (final fileToDirectory in [true, false]) {
    final shape = fileToDirectory ? 'file to directory' : 'directory to file';
    test('snapshot refresh replaces a managed $shape', () async {
      final fixture = await SelectFixture.create({
        ..._minimal,
        (fileToDirectory ? 'assets/shape' : 'assets/shape/item.txt'): 'before',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final snapshotPath = build.directory.path;
      final name = '${fixture.root.path}/assets/shape';

      if (fileToDirectory) {
        await File(name).delete();
        await Directory('$name/descendants').create(recursive: true);
        await File('$name/descendants/item.txt').writeAsString('after');
      } else {
        await File('$name/item.txt').delete();
        await Directory(name).delete();
        await File(name).writeAsString('after');
      }
      await build.refresh();

      final path = '${build.directory.path}/assets/shape';
      expect(build.directory.path, snapshotPath);
      expect(
        await File(fileToDirectory ? '$path/descendants/item.txt' : path)
            .readAsString(),
        'after',
      );
      await build.refresh();
      await build.close();
      expect(await build.directory.exists(), isFalse);
    });

    test(
      'snapshot refresh can retry a managed $shape after staging is denied',
      () async {
        if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
          markTestSkipped('requires an unprivileged user');
          return;
        }
        final fixture = await SelectFixture.create({
          ..._minimal,
          (fileToDirectory ? 'assets/shape' : 'assets/shape/item.txt'):
              'before',
        });
        addTearDown(fixture.close);
        final build = await SelectionBuild.prepare(fixture.root);
        addTearDown(build.close);
        final name = '${fixture.root.path}/assets/shape';
        final assets = Directory('${build.directory.path}/assets');
        final staged = '${assets.path}/shape';
        if (fileToDirectory) {
          await File(name).delete();
          await Directory(name).create();
          await File('$name/item.txt').writeAsString('after');
        } else {
          await File('$name/item.txt').delete();
          await Directory(name).delete();
          await File(name).writeAsString('after');
        }

        await _setMode(assets, '0500');
        try {
          await expectLater(
            build.refresh(),
            throwsA(
              isA<FileSystemException>().having(
                (error) => error.osError?.errorCode,
                'errno',
                13,
              ),
            ),
          );
          final before = File(fileToDirectory ? staged : '$staged/item.txt');
          expect(await before.readAsString(), 'before');
          expect((await assets.list().toList()).single.path, staged);
        } finally {
          await _setMode(assets, '0700');
        }

        await build.refresh();
        final after = File(fileToDirectory ? '$staged/item.txt' : staged);
        expect(await after.readAsString(), 'after');
      },
      skip: Platform.isWindows,
    );
  }

  test('snapshot refresh retries a Windows directory rename after its child closes', () async {
    const relative = 'assets/shape';
    final fixture = await SelectFixture.create({
      ..._minimal,
      '$relative/item.txt': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final snapshotPath = build.directory.path;
    final source = Directory('${fixture.root.path}/$relative');
    final staged = Directory('$snapshotPath/$relative');
    final oldChild = File('${staged.path}/item.txt');
    await source.delete(recursive: true);
    await File(source.path).writeAsString('after');

    final reader = await oldChild.open();
    try {
      expect(await reader.read(6), utf8.encode('before'));
      await expectLater(
        build.refresh(),
        throwsA(
          isA<FileSystemException>()
              .having(
                (error) => error.message,
                'operation',
                'Cannot move build output',
              )
              .having((error) => error.osError?.errorCode, 'Win32 error', 5),
        ),
      );
      expect(await oldChild.readAsString(), 'before');
      expect(await staged.parent.list().toList(), hasLength(1));
      expect(await File(source.path).readAsString(), 'after');
    } finally {
      await reader.close();
    }

    await build.refresh();
    expect(build.directory.path, snapshotPath);
    expect(await File(staged.path).readAsString(), 'after');
    expect(await staged.parent.list().toList(), hasLength(1));
    await build.close();
    expect(await build.directory.exists(), isFalse);
    expect(await File(source.path).readAsString(), 'after');
  }, skip: !Platform.isWindows);

  test('snapshot refresh replaces an empty managed directory', () async {
    const relative = 'assets/shape';
    final fixture = await SelectFixture.create({
      ..._minimal,
      '$relative/item.txt': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final source = '${fixture.root.path}/$relative';
    final staged = '${build.directory.path}/$relative';
    await File('$source/item.txt').delete();
    await build.refresh();
    expect(await Directory(staged).list().toList(), isEmpty);
    await Directory(source).delete();
    await File(source).writeAsString('after');

    await build.refresh();
    expect(await File(staged).readAsString(), 'after');
  });

  for (final fileToDirectory in [true, false]) {
    final shape = fileToDirectory ? 'file to directory' : 'directory to file';
    test('snapshot refresh resolves actual spelling for $shape', () async {
      final fixture = await SelectFixture.create({
        ..._minimal,
        (fileToDirectory ? 'Assets/Shape' : 'Assets/Shape/item.txt'): 'before',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final source = '${fixture.root.path}/Assets';
      final staged = '${build.directory.path}/Assets';
      final sensitive =
          await FileSystemEntity.type('$source/shape', followLinks: false) ==
          FileSystemEntityType.notFound;
      if (!sensitive) {
        if (fileToDirectory) {
          await File('$source/Shape').delete();
        } else {
          await File('$source/Shape/item.txt').delete();
          await Directory('$source/Shape').delete();
        }
      }
      if (fileToDirectory) {
        await Directory('$source/shape').create();
        await File('$source/shape/item.txt').writeAsString('after');
      } else {
        await File('$source/shape').writeAsString('after');
      }

      await build.refresh();
      await build.refresh();
      final path = fileToDirectory ? '$staged/shape/item.txt' : '$staged/shape';
      expect(await File(path).readAsString(), 'after');
      final names = (await Directory(staged).list().toList())
          .map(
            (entry) => entry.uri.pathSegments.where((p) => p.isNotEmpty).last,
          )
          .toSet();
      expect(names, sensitive ? {'Shape', 'shape'} : {'shape'});
      if (sensitive) {
        final previous = fileToDirectory
            ? '$staged/Shape'
            : '$staged/Shape/item.txt';
        expect(await File(previous).readAsString(), 'before');
      }
    });
  }

  test('snapshot refresh retains files under an aliased parent', () async {
    final fixture = await SelectFixture.create({
      ..._minimal,
      'Assets/Nested/Name.txt': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final source = fixture.root.path;
    final staged = build.directory.path;
    final moved = await Directory('$source/Assets').rename('$source/moving');
    await moved.rename('$source/assets');
    final nested = await Directory('$source/assets/Nested')
        .rename('$source/assets/moving');
    await nested.rename('$source/assets/nested');
    await File('$source/assets/nested/Name.txt').delete();
    await File('$source/assets/nested/name.txt').writeAsString('after');

    await build.refresh();
    expect(
      await File('$staged/assets/nested/name.txt').readAsString(),
      'after',
    );
    await build.refresh();
    expect(
      await File('$staged/assets/nested/name.txt').readAsString(),
      'after',
    );
  });

  test('snapshot refresh preserves an ambiguous hard-linked alias', () async {
    final fixture = await SelectFixture.create({
      ..._minimal,
      'assets/Shape': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final source = '${fixture.root.path}/assets';
    final staged = '${build.directory.path}/assets';
    if (await FileSystemEntity.type('$source/shape', followLinks: false) ==
        FileSystemEntityType.notFound) {
      markTestSkipped('requires native case aliases');
      return;
    }
    await _createHardLink('$staged/Shape', '$staged/other');
    expect(
      await FileSystemEntity.identical('$staged/Shape', '$staged/other'),
      isTrue,
    );
    await File('$source/Shape').delete();
    await Directory('$source/shape').create();
    await File('$source/shape/item.txt').writeAsString('after');

    await expectLater(
      build.refresh(),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          contains('Cannot replace build shape with unowned content'),
        ),
      ),
    );
    expect(
      await Directory(staged)
          .list(followLinks: false)
          .map((entry) => entry.uri.pathSegments.last)
          .toList(),
      unorderedEquals(['Shape', 'other']),
    );
    expect(await File('$staged/Shape').readAsString(), 'before');
    expect(await File('$staged/other').readAsString(), 'before');
    expect(
      await FileSystemEntity.identical('$staged/Shape', '$staged/other'),
      isTrue,
    );
    await File('$staged/other').delete();
    final target = '${fixture.root.path}/asset.txt';
    final link = Platform.isWindows
        ? null
        : await Link('$staged/reference').create(target);
    await build.refresh();
    expect(await File('$staged/shape/item.txt').readAsString(), 'after');
    expect(await File('$source/shape/item.txt').readAsString(), 'after');
    if (link != null) expect(await link.target(), target);
    expect(await File(target).readAsString(), 'original');
  });

  for (final removeParent in [false, true]) {
    final missing = removeParent
        ? 'a missing shape parent'
        : 'absent managed shapes';
    test('snapshot refresh recreates $missing', () async {
      final fixture = await SelectFixture.create({
        ..._minimal,
        'assets/ordinary-file': 'first',
        'assets/ordinary-directory/child.txt': 'second',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final source = '${fixture.root.path}/assets';
      final staged = '${build.directory.path}/assets';
      await File('$source/ordinary-file').delete();
      await Directory('$source/ordinary-file').create();
      await File('$source/ordinary-file/child.txt')
          .writeAsString('new directory');
      await Directory('$source/ordinary-directory').delete(recursive: true);
      await File('$source/ordinary-directory').writeAsString('new file');
      if (removeParent) {
        await Directory(staged).delete(recursive: true);
      } else {
        await File('$staged/ordinary-file').delete();
        await Directory('$staged/ordinary-directory').delete(recursive: true);
      }

      await build.refresh();
      expect(
        await File('$staged/ordinary-file/child.txt').readAsString(),
        'new directory',
      );
      expect(
        await File('$staged/ordinary-directory').readAsString(),
        'new file',
      );
    });
  }

  for (final outsideDirectory in [false, true]) {
    final kind = outsideDirectory ? 'directory' : 'file';
    test('snapshot refresh preserves an unowned staged $kind', () async {
      const relative = 'assets/shape';
      final fixture = await SelectFixture.create({
        ..._minimal,
        '$relative/item.txt': 'before',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final source = '${fixture.root.path}/$relative';
      final staged = '${build.directory.path}/$relative';
      final extra = '$staged/unowned';
      final outside = outsideDirectory
          ? await Directory(extra).create()
          : await File(extra).writeAsString('local output');
      await File('$source/item.txt').delete();
      await Directory(source).delete();
      await File(source).writeAsString('after');

      await expectLater(
        build.refresh(),
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            contains('unowned content'),
          ),
        ),
      );
      expect(await File('$staged/item.txt').readAsString(), 'before');
      if (outside is File) {
        expect(await outside.readAsString(), 'local output');
      } else {
        expect(await outside.exists(), isTrue);
      }

      await outside.delete();
      await build.refresh();
      expect(await File(staged).readAsString(), 'after');
    });
  }

  test('snapshot refresh preserves a replaced managed file', () async {
    const relative = 'assets/shape';
    final fixture = await SelectFixture.create({
      ..._minimal,
      '$relative/item.txt': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final source = '${fixture.root.path}/$relative';
    final staged = '${build.directory.path}/$relative';
    final saved = await File('$staged/item.txt')
        .rename('${build.directory.path}/previous.txt');
    final outside = await File('$staged/item.txt')
        .writeAsString('local output');
    await File('$source/item.txt').delete();
    await Directory(source).delete();
    await File(source).writeAsString('after');

    await expectLater(
      build.refresh(),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          contains('unowned content'),
        ),
      ),
    );
    expect(await outside.readAsString(), 'local output');
    expect(await saved.readAsString(), 'before');

    await outside.delete();
    await build.refresh();
    expect(await File(staged).readAsString(), 'after');
    expect(await saved.readAsString(), 'before');
  });

  test(
    'snapshot refresh preserves a link in a formerly managed slot',
    () async {
      const relative = 'assets/shape';
      final fixture = await SelectFixture.create({
        ..._minimal,
        '$relative/item.txt': 'before',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final source = '${fixture.root.path}/$relative';
      final staged = '${build.directory.path}/$relative';
      final target = '${fixture.root.path}/asset.txt';
      await File('$staged/item.txt').delete();
      final link = await Link('$staged/item.txt').create(target);
      await File('$source/item.txt').delete();
      await Directory(source).delete();
      await File(source).writeAsString('after');

      await expectLater(build.refresh(), throwsA(isA<StateError>()));
      expect(await link.target(), target);
      expect(await File(target).readAsString(), 'original');

      await link.delete();
      await build.refresh();
      expect(await File(staged).readAsString(), 'after');
    },
    skip: Platform.isWindows,
  );

  test('snapshot refresh preserves a replaced managed directory', () async {
    const relative = 'assets/shape';
    final fixture = await SelectFixture.create({
      ..._minimal,
      '$relative/item.txt': 'before',
    });
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final source = '${fixture.root.path}/$relative';
    final staged = '${build.directory.path}/$relative';
    final saved = await Directory(staged)
        .rename('${build.directory.path}/previous');
    final outside = await Directory(staged).create();
    await File('$staged/local.txt').writeAsString('local output');
    await File('$source/item.txt').delete();
    await Directory(source).delete();
    await File(source).writeAsString('after');

    await expectLater(build.refresh(), throwsA(isA<StateError>()));
    expect(await File('$staged/local.txt').readAsString(), 'local output');
    expect(await File('${saved.path}/item.txt').readAsString(), 'before');
    await File('$staged/local.txt').delete();
    await outside.delete();

    await build.refresh();
    expect(await File(staged).readAsString(), 'after');
    expect(await File('${saved.path}/item.txt').readAsString(), 'before');
  });

  test(
    'snapshot refresh can retry after source graph preparation fails',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final staged = File('${build.directory.path}/asset.txt');
      await File('${fixture.root.path}/asset.txt').writeAsString('updated');
      await expectLater(
        IOOverrides.runWithIOOverrides(
          build.refresh,
          _SourceGraphUnavailable(
            '${fixture.root.path}/.dart_tool/package_graph.json',
          ),
        ),
        throwsA(isA<FileSystemException>()),
      );
      expect(await staged.readAsString(), 'original');
      await build.refresh();
      expect(await staged.readAsString(), 'updated');
    },
  );

  test('snapshot refresh retains a zero-length asset', () async {
    final fixture = await SelectFixture.create({..._minimal, 'asset.txt': ''});
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final original = File('${fixture.root.path}/asset.txt');
    final staged = File('${build.directory.path}/asset.txt');

    expect(await staged.length(), 0);
    await original.writeAsString('updated');
    await build.refresh();
    expect(await staged.readAsString(), 'updated');
    await original.writeAsString('');
    await build.refresh();
    expect(await staged.length(), 0);
    await build.close();
    expect(await build.directory.exists(), isFalse);
    expect(await original.length(), 0);
  });

  test('snapshot publishes its own staged artifact', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final target = await build.prepareOutput('.tmp/release/owned');
    expect(
      () => build.publishArtifact(target),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          'Build artifact was not prepared',
        ),
      ),
    );
    final staged = build.prepareArtifact();
    expect(
      build.prepareArtifact,
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          'Build artifact was already prepared',
        ),
      ),
    );
    expect(
      () => build.publishArtifact(target),
      throwsA(
        isA<FileSystemException>().having(
          (error) => error.osError?.errorCode,
          'OS error code',
          2,
        ),
      ),
    );
    expect(await target.destination.exists(), isFalse);
    final wrongType = await Directory(staged.path).create();
    try {
      expect(
        () => build.publishArtifact(target),
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            startsWith('Build output is not a regular file: '),
          ),
        ),
      );
      expect(await wrongType.exists(), isTrue);
      expect(await target.destination.exists(), isFalse);
    } finally {
      await wrongType.delete();
    }
    final payload = utf8.encode('ordinary compiler output');
    await staged.writeAsBytes(payload);
    build.publishArtifact(target);
    await build.close();
    await build.close();
    expect(await build.directory.exists(), isFalse);
    expect(await target.destination.readAsBytes(), payload);
  });

  test('shared project accepts its private build scratch directory', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final updated = await Process.run('chmod', ['0775', fixture.root.path]);
    expect(updated.exitCode, 0, reason: '${updated.stderr}');
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    await build.refresh();
    await build.close();
    expect(await build.directory.exists(), isFalse);
  }, skip: Platform.isWindows);

  test('snapshot scratch accepts a sticky shared directory', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final scratch = await Directory('${fixture.root.path}/.tmp').create();
    final updated = await Process.run('chmod', ['1770', scratch.path]);
    expect(updated.exitCode, 0, reason: '${updated.stderr}');
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    await build.refresh();
    await build.close();
    expect(await scratch.list().toList(), isEmpty);
  }, skip: Platform.isWindows);

  test('trusted project retains a shared scratch workspace', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final scratch = await Directory('${fixture.root.path}/.tmp').create();
    await _setMode(scratch, '0770');
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    expect(build.directory.parent.path, scratch.path);
    expect(
      await File('${build.directory.path}/asset.txt').readAsString(),
      'original',
    );

    await File('${fixture.root.path}/asset.txt').delete();
    await File('${fixture.root.path}/new.txt').writeAsString('fresh');
    await build.refresh();
    expect(await File('${build.directory.path}/asset.txt').exists(), isFalse);
    expect(
      await File('${build.directory.path}/new.txt').readAsString(),
      'fresh',
    );

    await build.close();
    await build.close();
    expect(await scratch.list().toList(), isEmpty);
    expect(
      (await fixture.root.list().toList()).where(
        (entry) =>
            entry.path.contains('luxo-selection-') ||
            entry.path.contains('.luxo-snapshot-'),
      ),
      isEmpty,
    );
  }, skip: Platform.isWindows);

  final splitDeviceProject =
      Platform.environment['LUXO_TEST_POSIX_SPLIT_DEVICE_PROJECT'];
  test(
    'snapshot rejects cross-device shared scratch and retries privately',
    () async {
      final project = Directory(splitDeviceProject!);
      final workspace = await Directory('../../.tmp').resolveSymbolicLinks();
      expect(project.parent.path, workspace);
      expect(await project.resolveSymbolicLinks(), project.path);
      final scratch = Directory.fromUri(project.uri.resolve('.tmp'));
      expect(
        await FileSystemEntity.type(scratch.path, followLinks: false),
        FileSystemEntityType.directory,
      );
      expect(
        await project
            .list(followLinks: false)
            .map((entry) => entry.path)
            .toList(),
        [scratch.path],
      );
      expect(await scratch.list(followLinks: false).toList(), isEmpty);

      final user = await Process.run('id', ['-u']);
      expect(user.exitCode, 0, reason: user.stderr.toString());
      final uid = int.parse(user.stdout.toString().trim());
      final projectInfo = await _linuxDirectoryIdentity(project);
      final scratchInfo = await _linuxDirectoryIdentity(scratch);
      expect(projectInfo.device, isNot(scratchInfo.device));
      expect(projectInfo.owner, uid);
      expect(scratchInfo.owner, uid);
      expect(projectInfo.mode & 0x12, 0, reason: 'Trust the project directory');
      expect(scratchInfo.mode & 0x12, isNot(0), reason: 'Use shared scratch');
      expect(scratchInfo.mode & 0x200, 0, reason: 'Scratch must not be sticky');
      await _expectCrossDeviceRename(project, scratch);

      final sentinel = File.fromUri(
        scratch.uri.resolve('split-device-note.txt'),
      );
      final asset = File.fromUri(project.uri.resolve('asset.txt'));
      final entry = File.fromUri(project.uri.resolve('lib/main.dart'));
      final config = File.fromUri(
        project.uri.resolve('.dart_tool/package_config.json'),
      );
      addTearDown(() async {
        for (final owned in [
          sentinel,
          asset,
          entry,
          entry.parent,
          config,
          config.parent,
        ]) {
          if (await owned.exists()) await owned.delete();
        }
        expect(
          await project
              .list(followLinks: false)
              .map((entry) => entry.path)
              .toList(),
          [scratch.path],
        );
        expect(await scratch.list(followLinks: false).toList(), isEmpty);
      });
      await SelectFixture.writeProject(project, _minimal);
      await sentinel.writeAsString('scratch entry');

      SelectionBuild? unexpected;
      try {
        await expectLater(
          SelectionBuild.prepare(project).then((build) => unexpected = build),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              'Build scratch and retirement directories are on different volumes',
            ),
          ),
        );
      } finally {
        await unexpected?.close();
      }
      expect(await asset.readAsString(), 'original');
      expect(await sentinel.readAsString(), 'scratch entry');
      expect(
        await scratch
            .list(followLinks: false)
            .map((entry) => entry.path)
            .toList(),
        [sentinel.path],
      );

      try {
        await _setMode(scratch, '0700');
        final build = await SelectionBuild.prepare(project);
        try {
          expect(
            (await _linuxDirectoryIdentity(build.directory)).device,
            scratchInfo.device,
          );
          expect(
            await File.fromUri(build.directory.uri.resolve('asset.txt'))
                .readAsString(),
            'original',
          );
        } finally {
          await build.close();
        }
        expect(await build.directory.exists(), isFalse);
      } finally {
        await _setMode(scratch, scratchInfo.mode.toRadixString(8));
      }

      expect(await asset.readAsString(), 'original');
      expect(await sentinel.readAsString(), 'scratch entry');
      expect(await _linuxDirectoryIdentity(project), projectInfo);
      expect(await _linuxDirectoryIdentity(scratch), scratchInfo);
      expect(
        await scratch
            .list(followLinks: false)
            .map((entry) => entry.path)
            .toList(),
        [sentinel.path],
      );
    },
    skip: !Platform.isLinux
        ? 'Requires the native Linux filesystem checks'
        : splitDeviceProject == null
        ? 'Set LUXO_TEST_POSIX_SPLIT_DEVICE_PROJECT to the pre-provisioned test project'
        : false,
  );

  test(
    'shared scratch restores retirement after an ordinary permission error',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0770');
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        return;
      }

      await _setMode(scratch, '0550');
      try {
        await expectLater(build.close(), throwsA(isA<FileSystemException>()));
        expect(await build.directory.exists(), isTrue);
      } finally {
        await _setMode(scratch, '0770');
      }
      await build.close();
      await build.close();
      expect(await scratch.list().toList(), isEmpty);
    },
    skip: Platform.isWindows,
  );

  test(
    'failed initial move clears only its empty private staging directory',
    () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0570');
      try {
        await expectLater(
          SelectionBuild.prepare(fixture.root),
          throwsA(
            isA<FileSystemException>().having(
              (error) => error.message,
              'message',
              'Cannot move build output',
            ),
          ),
        );
      } finally {
        await _setMode(scratch, '0770');
      }
      expect(await scratch.list().toList(), isEmpty);
      expect(
        (await fixture.root.list().toList()).where(
          (entry) => entry.path.contains('.luxo-snapshot-'),
        ),
        isEmpty,
      );
      final build = await SelectionBuild.prepare(fixture.root);
      await build.close();
    },
    skip: Platform.isWindows,
  );

  for (final shared in [false, true]) {
    final scratchMode = shared ? '0770' : '0700';
    test(
      '$scratchMode scratch accepts read-only and inherited deny ACLs',
      () async {
        final fixture = await SelectFixture.create(_minimal);
        addTearDown(fixture.close);
        final scratch = await Directory('${fixture.root.path}/.tmp').create();
        await _setMode(scratch, scratchMode);
        await _setMacBuildACLs(shared ? fixture.root : scratch);
        final build = await SelectionBuild.prepare(fixture.root);
        addTearDown(build.close);

        final snapshotACL = await Process.run('ls', [
          '-lde',
          build.directory.path,
        ]);
        expect(snapshotACL.exitCode, 0, reason: '${snapshotACL.stderr}');
        expect('${snapshotACL.stdout}', contains('inherited allow readattr'));
        expect(
          '${snapshotACL.stdout}',
          contains('inherited deny writeextattr'),
        );
        await File('${fixture.root.path}/asset.txt').delete();
        await File('${fixture.root.path}/current.txt').writeAsString('updated');
        await build.refresh();
        expect(
          await File('${build.directory.path}/asset.txt').exists(),
          isFalse,
        );
        expect(
          await File('${build.directory.path}/current.txt').readAsString(),
          'updated',
        );
        final payload = utf8.encode('ordinary compiler output');
        final target = await build.prepareOutput('.tmp/release/owned');
        await build.prepareArtifact().writeAsBytes(payload);
        build.publishArtifact(target);
        await build.close();
        await build.close();
        expect(await build.directory.exists(), isFalse);
        expect(await target.destination.readAsBytes(), payload);
      },
      skip: !Platform.isMacOS,
    );
  }

  test(
    'macOS ACL trust rejects possible mutating and inherited traversal grants',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0770');
      final who = await Process.run('id', ['-un']);
      expect(who.exitCode, 0, reason: '${who.stderr}');
      final owner = '${who.stdout}'.trim();
      for (final rights in [
        'add_file',
        'add_subdirectory',
        'delete',
        'delete_child',
        'writeattr',
        'writeextattr',
        'writesecurity',
        'chown',
        'list,directory_inherit,only_inherit',
        'search,file_inherit,only_inherit',
        'search,directory_inherit',
        'writeattr,directory_inherit,only_inherit',
        'writeextattr,file_inherit,only_inherit',
      ]) {
        await _setMacACL(fixture.root, 'user:$owner allow $rights');
        try {
          await expectLater(
            SelectionBuild.prepare(fixture.root),
            throwsStateError,
          );
        } finally {
          final removed = await Process.run('chmod', ['-N', fixture.root.path]);
          expect(removed.exitCode, 0, reason: '${removed.stderr}');
        }
        expect(await scratch.list().toList(), isEmpty);
        expect(
          (await fixture.root.list().toList()).where(
            (entry) => entry.path.contains('.luxo-snapshot-'),
          ),
          isEmpty,
        );
      }
      final build = await SelectionBuild.prepare(fixture.root);
      await build.close();
    },
    skip: !Platform.isMacOS,
  );

  test(
    'macOS snapshot creation rejects deferred ACL inheritance and can retry',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0770');
      await _setMacACL(fixture.root, 'everyone allow readattr');
      expect(_darwinDeferredAclFlag(fixture.root), 0);
      final original = fixture.root
          .listSync()
          .map((entry) => entry.path)
          .toSet();
      final baseline = SnapshotDirectory.create(fixture.root);
      addTearDown(baseline.close);
      baseline.close();
      expect(scratch.listSync(), isEmpty);

      try {
        expect(_darwinDeferredAclFlag(fixture.root, enable: true), 1);
        // Read a second acl_t from the filesystem to verify persistence.
        expect(_darwinDeferredAclFlag(fixture.root), 1);
        expect(
          () {
            final snapshot = SnapshotDirectory.create(fixture.root);
            addTearDown(snapshot.close);
          },
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              contains('Build directory cannot safely retire snapshots'),
            ),
          ),
        );
        expect(scratch.listSync(), isEmpty);
        expect(
          fixture.root.listSync().map((entry) => entry.path).toSet(),
          original,
        );
      } finally {
        expect(_darwinDeferredAclFlag(fixture.root, enable: false), 0);
        expect(_darwinDeferredAclFlag(fixture.root), 0);
      }

      final retry = SnapshotDirectory.create(fixture.root);
      addTearDown(retry.close);
      expect(retry.directory.existsSync(), isTrue);
      retry.close();
      retry.close();
      expect(scratch.listSync(), isEmpty);
      expect(
        fixture.root.listSync().map((entry) => entry.path).toSet(),
        original,
      );
    },
    skip: !Platform.isMacOS,
  );

  test(
    'snapshot rejects a project and scratch without a trusted anchor',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      await _setMode(fixture.root, '0770');
      final scratch = await Directory('${fixture.root.path}/.tmp').create();
      await _setMode(scratch, '0770');
      await expectLater(SelectionBuild.prepare(fixture.root), throwsStateError);
      expect(await scratch.list().toList(), isEmpty);
    },
    skip: Platform.isWindows,
  );

  test('build ownership accepts a trailing directory separator', () async {
    const asset = 'lib/路径 with space.dart';
    const contents = 'void extra() {}';
    final fixture = await SelectFixture.create({..._minimal, asset: contents});
    addTearDown(fixture.close);
    expect((await fixture.unit(asset)).content, contents);
    expect(fixture.sources[asset], contents);
    final source = _SourceDirectoryWithTrailingSeparator(fixture.root);
    final build = await SelectionBuild.prepare(source);
    addTearDown(build.close);
    final destination = await build.prepareOutput('build/release');
    expect(
      destination.destination.uri,
      fixture.root.uri.resolve('build/release'),
    );
    await build.close();
    expect(await build.directory.exists(), isFalse);
    expect(await fixture.root.exists(), isTrue);
  });
  test(
    'release publication preserves an output created after validation',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      SelectionBuild? build;
      try {
        build = await SelectionBuild.prepare(fixture.root);
        final artifact = File('${build.directory.path}/staged');
        await artifact.writeAsString('compiled executable');
        final destination = await build.prepareOutput('.tmp/release/应用');
        await destination.destination.writeAsString('another build');

        expect(
          () => publishBuildArtifact(artifact, destination),
          throwsStateError,
        );
        expect(await destination.destination.readAsString(), 'another build');
        expect(await artifact.readAsString(), 'compiled executable');

        final unused = await build.prepareOutput('.tmp/release/另一个应用');
        publishBuildArtifact(artifact, unused);
        await build.close();
        build = null;
        expect(await unused.destination.readAsString(), 'compiled executable');
      } finally {
        await build?.close();
        await fixture.close();
      }
    },
  );
  test(
    'build publication accepts an ordinary in-project temporary alias',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final release = Directory('${fixture.root.path}/.tmp/normal-release');
      await release.create(recursive: true);
      await Link('${fixture.root.path}/.tmp/release-alias')
          .create(release.path);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final output = await build.prepareOutput('.tmp/release-alias/nested/app');
      final artifact = File('${build.directory.path}/compiled');
      await artifact.writeAsString('normal build');
      publishBuildArtifact(artifact, output);
      await build.close();
      expect(
        await File('${release.path}/nested/app').readAsString(),
        'normal build',
      );
      expect(await build.directory.exists(), isFalse);
      expect(await fixture.root.exists(), isTrue);
    },
  );

  test(
    'POSIX close retires nested files and preserves a staged link target',
    () async {
      const folder = 'assets/\uFEFFnested-%中文😀';
      const marked = '$folder/\uFEFF\uFEFFstaged.txt';
      const plain = '$folder/staged.txt';
      final fixture = await SelectFixture.create({
        ..._minimal,
        'assets/nested/staged.txt': 'source bytes',
      });
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      final asset = File('${fixture.root.path}/asset.txt');
      await Directory('${build.directory.path}/$folder')
          .create(recursive: true);
      final markedFile = await File('${build.directory.path}/$marked')
          .create(exclusive: true);
      final plainFile = await File('${build.directory.path}/$plain')
          .create(exclusive: true);
      await markedFile.writeAsString('marked bytes');
      await plainFile.writeAsString('plain bytes');
      final hardLink = File('${fixture.root.path}/close-hard-link-keeper.txt');
      final linked = await Process.run('ln', [plainFile.path, hardLink.path]);
      expect(linked.exitCode, 0, reason: linked.stderr.toString());
      expect(
        await FileSystemEntity.identical(plainFile.path, hardLink.path),
        isTrue,
      );
      await Link('${build.directory.path}/$folder/\uFEFFtarget-😀')
          .create('${fixture.root.path}/assets/nested');

      await build.close();
      await build.close();

      expect(await build.directory.exists(), isFalse);
      expect(await build.directory.parent.list().toList(), isEmpty);
      expect(await asset.readAsString(), 'original');
      expect(await hardLink.readAsString(), 'plain bytes');
      expect(
        await File('${fixture.root.path}/assets/nested/staged.txt')
            .readAsString(),
        'source bytes',
      );
    },
    skip: Platform.isWindows,
  );

  for (final replaced in [false, true]) {
    test(replaced ? 'POSIX close refuses a replaced retirement name on retry' : 'POSIX close retries a marked directory after a native permission error', () async {
      if ((await Process.run('id', ['-u'])).stdout.toString().trim() == '0') {
        markTestSkipped('requires an unprivileged user');
        return;
      }
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      const name = 'nested/deeper/\uFEFFblocked-%中文😀';
      final blocked = await Directory('${build.directory.path}/$name')
          .create(recursive: true);
      await File('${blocked.path}/keep.txt').writeAsString('retry');
      final scratch = build.directory.parent;
      late final Directory retirement;
      await _setMode(blocked, '0000');
      try {
        await expectLater(
          build.close(),
          throwsA(
            isA<FileSystemException>()
                .having(
                  (error) => error.message,
                  'message',
                  'Cannot open build directory',
                )
                .having((error) => error.path, 'path', endsWith('/$name'))
                .having((error) => error.osError?.errorCode, 'errno', 13),
          ),
        );
        expect(await build.directory.exists(), isFalse);
        final entries = await scratch.list(followLinks: false).toList();
        expect(entries, hasLength(1));
        retirement = entries.single as Directory;
        final anchor = retirement.uri.pathSegments
            .where((part) => part.isNotEmpty)
            .last;
        expect(SnapshotDirectory.isProjectAnchorName(anchor), isTrue);
      } finally {
        await for (final entry in scratch.list(followLinks: false)) {
          final retry = Directory('${entry.path}/$name');
          if (entry is Directory && await retry.exists()) {
            await _setMode(retry, '0700');
            expect(
              await File('${retry.path}/keep.txt').readAsString(),
              'retry',
            );
          }
        }
      }
      if (replaced) {
        final moved = await retirement.rename('${fixture.root.path}/moved');
        await retirement.create();
        final sentinel = File('${retirement.path}/replacement.txt');
        await sentinel.writeAsString('replacement');

        await expectLater(
          build.close(),
          throwsA(
            isA<StateError>().having(
              (error) => error.message,
              'message',
              contains('Owned build directory moved before cleanup'),
            ),
          ),
        );
        await build.close();
        expect(await sentinel.readAsString(), 'replacement');
        expect(
          await File('${moved.path}/$name/keep.txt').readAsString(),
          'retry',
        );
      } else {
        await build.close();
        expect(await scratch.list().toList(), isEmpty);
      }
    }, skip: Platform.isWindows);
  }

  test('build close releases an unconsumed prepared output', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    build.requireWorkspace();
    final outputs = [
      await build.prepareOutput('.tmp/release/unconsumed'),
      await build.prepareOutput('root-app'),
    ];
    await build.close();
    for (final output in outputs) {
      expect(
        () =>
            publishBuildArtifact(File('${fixture.root.path}/missing'), output),
        throwsStateError,
      );
      expect(await output.destination.exists(), isFalse);
    }
    expect(
      build.requireWorkspace,
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          'Build snapshot is closing',
        ),
      ),
    );
    await expectLater(
      build.prepareOutput('closed-output/app'),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          'Build is closed',
        ),
      ),
    );
    expect(
      await Directory('${fixture.root.path}/closed-output').exists(),
      isFalse,
    );
    await build.close();
  });

  test('closing build rejects an in-flight output preparation', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final preparing = build.prepareOutput('.tmp/release/inflight');
    final rejected = expectLater(preparing, throwsStateError);
    await build.close();
    await rejected;
  });

  test('build rejects a client outside lib and cleans the snapshot', () async {
    final fixture = await SelectFixture.create({
      ..._minimal,
      'tool/client.dart': 'class Client {}',
    });
    addTearDown(fixture.close);
    final client = File('${fixture.root.path}/tool/client.dart');
    final scratch = Directory('${fixture.root.path}/.tmp');

    await expectLater(
      SelectionBuild.prepare(fixture.root, clientPath: 'tool/client.dart'),
      throwsA(
        isA<ArgumentError>().having(
          (error) => error.message,
          'message',
          'Client must be under lib/',
        ),
      ),
    );
    expect(await scratch.list().toList(), isEmpty);
    expect(await client.readAsString(), 'class Client {}');
  });

  test(
    'an unresolvable Dart path leaves the prior snapshot unchanged',
    () async {
      final fixture = await SelectFixture.create(_minimal);
      addTearDown(fixture.close);
      final build = await SelectionBuild.prepare(fixture.root);
      addTearDown(build.close);
      const unresolvedPath = 'lib/fragment%23name.dart';
      const resolvedPath = 'lib/fragment_name.dart';
      const contents = 'const value = 1;';
      final source = File.fromUri(fixture.root.uri.resolve(unresolvedPath));
      final staged = File.fromUri(build.directory.uri.resolve(unresolvedPath));
      final sourceAsset = File.fromUri(fixture.root.uri.resolve('asset.txt'));
      final stagedAsset = File.fromUri(
        build.directory.uri.resolve('asset.txt'),
      );
      await source.writeAsString(contents);
      await sourceAsset.writeAsString('updated');

      await expectLater(
        build.refresh(),
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            'Cannot resolve $unresolvedPath',
          ),
        ),
      );
      expect(await staged.exists(), isFalse);
      expect(await source.readAsString(), contents);
      expect(await stagedAsset.readAsString(), 'original');

      await source.rename(fixture.root.uri.resolve(resolvedPath).toFilePath());
      await build.refresh();
      final recovered = File.fromUri(build.directory.uri.resolve(resolvedPath));
      expect(await recovered.readAsString(), contents);
      expect(await stagedAsset.readAsString(), 'updated');
    },
  );

  test('build can retry after package config omits the project', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final config = File('${fixture.root.path}/.dart_tool/package_config.json');
    final original = await config.readAsString();
    final withoutProject = jsonDecode(original) as Map<String, dynamic>;
    final packages = (withoutProject['packages'] as List)
        .cast<Map<String, dynamic>>();
    packages.removeWhere(
      (package) =>
          config.uri.resolve(package['rootUri'] as String) == fixture.root.uri,
    );
    await config.writeAsString(jsonEncode(withoutProject));
    final scratch = Directory('${fixture.root.path}/.tmp');

    await expectLater(
      SelectionBuild.prepare(fixture.root),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          'Package config does not identify the source project',
        ),
      ),
    );
    expect(await scratch.list().toList(), isEmpty);

    await config.writeAsString(original);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    expect(
      await File('${build.directory.path}/asset.txt').readAsString(),
      'original',
    );
    await build.close();
    expect(await scratch.list().toList(), isEmpty);
  });

  test('build cannot close until an active refresh completes', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);

    final refresh = build.refresh();
    try {
      await expectLater(
        build.close(),
        throwsA(
          isA<StateError>().having(
            (error) => error.message,
            'message',
            'Cannot close while preparing a build',
          ),
        ),
      );
    } finally {
      await refresh;
    }
    build.requireWorkspace();
    await build.close();
    expect(await build.directory.exists(), isFalse);
  });

  test('build refuses to clean a replacement workspace', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);

    final snapshot = build.directory;
    final saved = Directory.fromUri(
      fixture.root.uri.resolve('.tmp/detached-selection-workspace'),
    );
    final detached = await snapshot.rename(saved.path);
    await snapshot.create();
    final existing = await File('${snapshot.path}/keep.txt')
        .writeAsString('unrelated output');
    expect(
      build.requireWorkspace,
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          startsWith('Build output was replaced:'),
        ),
      ),
    );
    await expectLater(
      build.close(),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          startsWith('Refusing to remove an unowned build directory:'),
        ),
      ),
    );
    expect(await existing.readAsString(), 'unrelated output');
    expect(await File('${detached.path}/asset.txt').readAsString(), 'original');
    expect(
      await File('${fixture.root.path}/asset.txt').readAsString(),
      'original',
    );
  });

  test('release publication reports a missing artifact error', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final artifact = File('${fixture.root.path}/missing-executable');
    final destination = await PreparedOutput.prepare(fixture.root, 'release');
    addTearDown(destination.close);

    expect(
      () => publishBuildArtifact(artifact, destination),
      throwsA(
        isA<FileSystemException>().having(
          (error) => error.osError?.errorCode,
          'OS error code',
          2,
        ),
      ),
    );
    expect(await destination.destination.exists(), isFalse);
  });
  test('source links and path traversal are rejected without touching outside files', () async {
    final fixture = await SelectFixture.create(_minimal);
    try {
      await expectLater(
        SelectionBuild.prepare(fixture.root, clientPath: '../escape.dart'),
        throwsArgumentError,
      );
      await Link('${fixture.root.path}/linked.txt')
          .create('${fixture.root.path}/asset.txt');
      await expectLater(SelectionBuild.prepare(fixture.root), throwsStateError);
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
    } finally {
      await fixture.close();
    }
  });

  test('build rejects a regular scratch file and can retry', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final scratch = File('${fixture.root.path}/.tmp');
    await scratch.writeAsString('existing project file');

    await expectLater(
      SelectionBuild.prepare(fixture.root),
      throwsA(
        Platform.isWindows
            ? isA<FileSystemException>()
            : isA<StateError>().having(
                (error) => error.message,
                'message',
                contains('wrong type'),
              ),
      ),
    );
    expect(await scratch.readAsString(), 'existing project file');

    await scratch.delete();
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    expect(await build.directory.exists(), isTrue);
    await build.close();
    expect(await Directory(scratch.path).list().toList(), isEmpty);
  });

  test('snapshot copies the package graph on prepare and refresh', () async {
    final fixture = await SelectFixture.create(_minimal);
    addTearDown(fixture.close);
    final graph = File('${fixture.root.path}/.dart_tool/package_graph.json');
    const original =
        '{"roots":["fixture"],"packages":[{"name":"fixture",'
        '"version":"0.0.0","dependencies":[],"devDependencies":[]}]}';
    await graph.writeAsString(original);
    final build = await SelectionBuild.prepare(fixture.root);
    addTearDown(build.close);
    final staged = File(
      '${build.directory.path}/.dart_tool/package_graph.json',
    );
    expect(await staged.readAsString(), original);

    const current = '$original\n';
    await graph.writeAsString(current);
    await build.refresh();
    expect(await staged.readAsString(), current);
    await build.close();
    expect(await graph.readAsString(), current);
  });

  test('refresh rejects replaced output links and removes only owned obsolete files', () async {
    final fixture = await SelectFixture.create(_minimal);
    SelectionBuild? build;
    try {
      build = await SelectionBuild.prepare(fixture.root);
      final staged = File('${build.directory.path}/asset.txt');
      await staged.delete();
      await Link(staged.path).create('${fixture.root.path}/asset.txt');
      await expectLater(build.refresh(), throwsStateError);
      expect(
        await File('${fixture.root.path}/asset.txt').readAsString(),
        'original',
      );
      await Link(staged.path).delete();
      await build.refresh();
      await File('${fixture.root.path}/asset.txt').delete();
      await build.refresh();
      expect(await staged.exists(), isFalse);
      await build.close();
      await expectLater(build.refresh(), throwsStateError);
    } finally {
      await build?.close();
      await fixture.close();
    }
  });
  test(
    'staged generated client sends per-call selections without changing source',
    () async {
      final elapsed = Stopwatch()..start();
      void phase(String name) => printOnFailure('$name: ${elapsed.elapsed}');
      final source = await File('test/fixtures/select_consumer.dart.txt')
          .readAsString();
      final fixture = await _generatedFixture(source);
      phase('fixture');
      SelectionBuild? build;
      try {
        build = await SelectionBuild.prepare(fixture.root);
        phase('prepare');
        final result = await Process.run(Platform.resolvedExecutable, [
          'bin/verify.dart',
        ], workingDirectory: build.directory.path);
        expect(
          result.exitCode,
          0,
          reason: '${result.stdout}\n${result.stderr}',
        );
        phase('execute');
        expect(
          await File('${fixture.root.path}/bin/verify.dart').readAsString(),
          source,
        );
        final staged = File('${build.directory.path}/lib/label.dart');
        expect(await staged.readAsString(), contains("select: 'name'"));
        final modified = await staged.lastModified();
        await build.refresh();
        phase('unchanged refresh');
        expect(
          await staged.lastModified(),
          modified,
          reason: 'unchanged outputs must preserve timestamps',
        );
        await File('${fixture.root.path}/lib/label.dart').writeAsString(
          fixture.sources['lib/label.dart']!.replaceAll(
            'user.name.value',
            'user.id.value.toString()',
          ),
        );
        await build.refresh();
        phase('changed refresh');
        expect(await staged.readAsString(), contains("select: 'id'"));
        final previous = await staged.readAsString();
        await File('${fixture.root.path}/lib/label.dart')
            .writeAsString('invalid Dart source');
        await expectLater(build.refresh(), throwsStateError);
        expect(
          await staged.readAsString(),
          previous,
          reason: 'failed builds must not publish transformed partial source',
        );
      } finally {
        await build?.close();
        await fixture.close();
      }
    },
  );
  test('CLI executes inferred selections without changing source', () async {
    final source = await File('test/fixtures/select_consumer.dart.txt')
        .readAsString();
    final fixture = await _generatedFixture(source);
    try {
      final cli = await Process.run(Platform.resolvedExecutable, [
        File('bin/build.dart').absolute.path,
        '--project',
        fixture.root.path,
        '--entry',
        'bin/verify.dart',
      ]);
      expect(cli.exitCode, 0, reason: '${cli.stdout}\n${cli.stderr}');
      expect(
        await File('${fixture.root.path}/bin/verify.dart').readAsString(),
        source,
      );
      final scratch = await Directory('${fixture.root.path}/.tmp')
          .list()
          .toList();
      expect(
        scratch.where((entry) => entry.path.contains('luxo-selection-')),
        isEmpty,
      );
    } finally {
      await fixture.close();
    }
  });
  test(
    'generated Binary calls reuse isolated plans and preserve manual selection',
    () async {
      final source = await File('test/fixtures/select_binary_consumer.dart.txt')
          .readAsString();
      final fixture = await _generatedFixture(source);
      SelectionBuild? build;
      try {
        build = await SelectionBuild.prepare(fixture.root);
        for (final arguments in [
          <String>[],
          ['--network'],
        ]) {
          final result = await Process.run(Platform.resolvedExecutable, [
            'bin/verify.dart',
            ...arguments,
          ], workingDirectory: build.directory.path);
          expect(
            result.exitCode,
            0,
            reason: '$arguments: ${result.stdout}\n${result.stderr}',
          );
        }
        expect(
          await File('${fixture.root.path}/bin/verify.dart').readAsString(),
          source,
        );
      } finally {
        await build?.close();
        await fixture.close();
      }
    },
  );
  test(
    'release compilation failure publishes no artifact and cleans the snapshot',
    () async {
      final fixture = await SelectFixture.create({
        'lib/main.dart': 'int readValue() => 1;',
      });
      try {
        final result = await Process.run(Platform.resolvedExecutable, [
          File('bin/build.dart').absolute.path,
          '--project',
          fixture.root.path,
          '--entry',
          'lib/main.dart',
          '--compile',
          'exe',
          '--output',
          '.tmp/release/failed',
        ]);
        expect(
          result.exitCode,
          isNot(0),
          reason: '${result.stdout}\n${result.stderr}',
        );
        expect(
          '${result.stdout}\n${result.stderr}',
          contains("No 'main' method found."),
        );
        expect(
          await File('${fixture.root.path}/.tmp/release/failed').exists(),
          isFalse,
        );
        final entries = await Directory('${fixture.root.path}/.tmp')
            .list()
            .toList();
        expect(
          entries.where((entry) => entry.path.contains('luxo-selection-')),
          isEmpty,
        );
      } finally {
        await fixture.close();
      }
    },
    timeout: const Timeout(Duration(seconds: 65)),
  );

  test(
    'AOT artifact retains call-site selections after snapshot cleanup',
    () async {
      final source = await File('test/fixtures/select_consumer.dart.txt')
          .readAsString();
      final fixture = await _generatedFixture(source);
      try {
        if (!Platform.isWindows) {
          final scratch = await Directory('${fixture.root.path}/.tmp')
              .create(recursive: true);
          await _setMode(scratch, '0770');
        }
        if (Platform.isMacOS) await _setMacBuildACLs(fixture.root);
        final output = Platform.isWindows
            ? '.tmp/release/verify.exe'
            : '.tmp/release/verify';
        final compiled = await Process.run(Platform.resolvedExecutable, [
          File('bin/build.dart').absolute.path,
          '--project',
          fixture.root.path,
          '--entry',
          'bin/verify.dart',
          '--compile',
          'exe',
          '--output',
          output,
        ]);
        expect(
          compiled.exitCode,
          0,
          reason: '${compiled.stdout}\n${compiled.stderr}',
        );
        final artifact = File.fromUri(fixture.root.uri.resolve(output));
        expect(await artifact.exists(), isTrue);
        final release = await Process.run(artifact.path, []);
        expect(
          release.exitCode,
          0,
          reason: '${release.stdout}\n${release.stderr}',
        );
        expect(
          await File('${fixture.root.path}/bin/verify.dart').readAsString(),
          source,
        );
        final scratch = await Directory('${fixture.root.path}/.tmp')
            .list()
            .toList();
        expect(
          scratch.where((entry) => entry.path.contains('luxo-selection-')),
          isEmpty,
        );
      } finally {
        await fixture.close();
      }
    },
    timeout: const Timeout(Duration(seconds: 65)),
  );
}

Future<void> _createHardLink(String target, String link) async {
  const create = r'''
$ErrorActionPreference = 'Stop'
New-Item -ItemType HardLink -Path $env:LUXO_TEST_HARD_LINK -Target $env:LUXO_TEST_HARD_LINK_TARGET | Out-Null
''';
  final result = Platform.isWindows
      ? await Process.run(
          'powershell.exe',
          ['-NoLogo', '-NoProfile', '-NonInteractive', '-Command', create],
          environment: {
            'LUXO_TEST_HARD_LINK': link,
            'LUXO_TEST_HARD_LINK_TARGET': target,
          },
        )
      : await Process.run('ln', [target, link]);
  expect(result.exitCode, 0, reason: '${result.stdout}\n${result.stderr}');
}

Future<void> _setWindowsReadOnly(File file, bool readOnly) async {
  final result = await Process.run('attrib.exe', [
    readOnly ? '+r' : '-r',
    file.path,
  ]);
  expect(result.exitCode, 0, reason: '${result.stderr}');
}

Future<void> _updateWindowsFixtureJunction(
  Directory junction,
  Directory target, {
  required bool create,
}) async {
  const add = r'''
$ErrorActionPreference = 'Stop'
New-Item -ItemType Junction -Path $env:LUXO_TEST_JUNCTION_PATH -Target $env:LUXO_TEST_JUNCTION_TARGET | Out-Null
$entry = Get-Item -LiteralPath $env:LUXO_TEST_JUNCTION_PATH
if ($entry.LinkType -ne 'Junction') { throw 'Fixture path is not a junction' }
''';
  const remove = r'''
$ErrorActionPreference = 'Stop'
if (Test-Path -LiteralPath $env:LUXO_TEST_JUNCTION_PATH) {
  $entry = Get-Item -LiteralPath $env:LUXO_TEST_JUNCTION_PATH
  if ($entry.LinkType -ne 'Junction') { throw 'Fixture path is not a junction' }
  [System.IO.Directory]::Delete($env:LUXO_TEST_JUNCTION_PATH, $false)
}
''';
  final operation = await Process.run(
    'powershell.exe',
    [
      '-NoLogo',
      '-NoProfile',
      '-NonInteractive',
      '-Command',
      create ? add : remove,
    ],
    environment: {
      'LUXO_TEST_JUNCTION_PATH': junction.path,
      'LUXO_TEST_JUNCTION_TARGET': target.path,
    },
  );
  expect(
    operation.exitCode,
    0,
    reason: '${operation.stdout}\n${operation.stderr}',
  );
}

void _deleteOpenSnapshotFixture(File file) {
  if (!Platform.isWindows) {
    file.deleteSync();
    return;
  }
  final runtime = DynamicLibrary.open('msvcrt.dll');
  final kernel = DynamicLibrary.open('kernel32.dll');
  final allocate = runtime
      .lookupFunction<
        Pointer<Uint16> Function(UintPtr, UintPtr),
        Pointer<Uint16> Function(int, int)
      >('calloc');
  final release = runtime
      .lookupFunction<
        Void Function(Pointer<Uint16>),
        void Function(Pointer<Uint16>)
      >('free');
  final delete = kernel
      .lookupFunction<
        Int32 Function(Pointer<Uint16>),
        int Function(Pointer<Uint16>)
      >('DeleteFileW');
  final lastError = kernel.lookupFunction<Uint32 Function(), int Function()>(
    'GetLastError',
  );
  final name = file.path.codeUnits;
  final path = allocate(name.length + 1, sizeOf<Uint16>());
  try {
    expect(path, isNot(nullptr));
    path.asTypedList(name.length).setAll(0, name);
    final deleted = delete(path);
    final error = deleted == 0 ? lastError() : 0;
    expect(deleted, isNonZero, reason: 'DeleteFileW failed with error $error');
  } finally {
    release(path);
  }
}

Future<void> _setMacACL(Directory path, String acl) async {
  final result = await Process.run('chmod', ['+a', acl, path.path]);
  expect(result.exitCode, 0, reason: '$acl: ${result.stderr}');
}

// chmod can modify ACL entries. Configure and read this ACL-wide flag through
// the documented Darwin SDK functions on the test's own directory.
int _darwinDeferredAclFlag(Directory directory, {bool? enable}) {
  const extended = 0x100; // ACL_TYPE_EXTENDED
  const deferInherit = 1; // ACL_FLAG_DEFER_INHERIT
  final utf = utf8.encode(directory.path);
  final path = _aclCalloc(utf.length + 1, 1).cast<Uint8>();
  final flagSet = _aclCalloc(1, sizeOf<Pointer<Void>>()).cast<Pointer<Void>>();
  Pointer<Void> acl = nullptr;
  try {
    expect(path, isNot(nullptr));
    expect(flagSet, isNot(nullptr));
    path.asTypedList(utf.length).setAll(0, utf);
    acl = _aclGetFile(path, extended);
    expect(acl, isNot(nullptr));
    expect(_aclGetFlagset(acl, flagSet), 0);
    if (enable != null) {
      final updateFlag = enable ? _aclAddFlag : _aclDeleteFlag;
      expect(updateFlag(flagSet.value, deferInherit), 0);
      expect(_aclSetFile(path, extended, acl), 0);
    }
    return _aclGetFlag(flagSet.value, deferInherit);
  } finally {
    if (acl != nullptr) _aclFree(acl);
    _aclRelease(flagSet.cast<Void>());
    _aclRelease(path.cast<Void>());
  }
}

@Native<Pointer<Void> Function(UintPtr, UintPtr)>(symbol: 'calloc')
external Pointer<Void> _aclCalloc(int count, int size);

@Native<Void Function(Pointer<Void>)>(symbol: 'free')
external void _aclRelease(Pointer<Void> pointer);

@Native<Pointer<Void> Function(Pointer<Uint8>, Int32)>(symbol: 'acl_get_file')
external Pointer<Void> _aclGetFile(Pointer<Uint8> path, int type);

@Native<Int32 Function(Pointer<Void>)>(symbol: 'acl_free')
external int _aclFree(Pointer<Void> acl);

@Native<Int32 Function(Pointer<Void>, Pointer<Pointer<Void>>)>(
  symbol: 'acl_get_flagset_np',
)
external int _aclGetFlagset(Pointer<Void> acl, Pointer<Pointer<Void>> flags);

@Native<Int32 Function(Pointer<Void>, Int32)>(symbol: 'acl_get_flag_np')
external int _aclGetFlag(Pointer<Void> flags, int flag);

@Native<Int32 Function(Pointer<Void>, Int32)>(symbol: 'acl_add_flag_np')
external int _aclAddFlag(Pointer<Void> flags, int flag);

@Native<Int32 Function(Pointer<Void>, Int32)>(symbol: 'acl_delete_flag_np')
external int _aclDeleteFlag(Pointer<Void> flags, int flag);

@Native<Int32 Function(Pointer<Uint8>, Int32, Pointer<Void>)>(
  symbol: 'acl_set_file',
)
external int _aclSetFile(Pointer<Uint8> path, int type, Pointer<Void> acl);

Future<void> _setMacBuildACLs(Directory project) async {
  await _setMacACL(project, 'everyone allow list,search,readattr,readsecurity');
  await _setMacACL(
    project,
    'everyone allow readattr,file_inherit,directory_inherit',
  );
  await _setMacACL(project, 'everyone deny writeextattr,directory_inherit');
}

Future<({int device, int inode, int owner, int mode})> _linuxDirectoryIdentity(
  Directory directory,
) async {
  final result = await Process.run('stat', [
    '-c',
    '%d %i %u %a',
    '--',
    directory.path,
  ]);
  expect(result.exitCode, 0, reason: result.stderr.toString());
  final fields = result.stdout.toString().trim().split(' ');
  expect(fields, hasLength(4));
  return (
    device: int.parse(fields[0]),
    inode: int.parse(fields[1]),
    owner: int.parse(fields[2]),
    mode: int.parse(fields[3], radix: 8),
  );
}

Future<void> _expectCrossDeviceRename(
  Directory project,
  Directory scratch,
) async {
  final original = await project.createTemp('split-device-');
  final name = original.path.substring(project.path.length + 1);
  final destination = Directory.fromUri(scratch.uri.resolve(name));
  try {
    expect(await destination.exists(), isFalse);
    await expectLater(
      original.rename(destination.path),
      throwsA(
        isA<FileSystemException>().having(
          (error) => error.osError?.errorCode,
          'EXDEV',
          18,
        ),
      ),
    );
    expect(await original.exists(), isTrue);
    expect(await destination.exists(), isFalse);
  } finally {
    // Remove only our empty probe, including if a surprising rename succeeded.
    final owned = await original.exists() ? original : destination;
    if (await owned.exists()) await owned.delete();
  }
}

Future<void> _setMode(Directory directory, String mode) async {
  final result = await Process.run('chmod', [mode, directory.path]);
  expect(result.exitCode, 0, reason: '${result.stderr}');
}

Future<SelectFixture> _collectionFixture(String source) => SelectFixture.create(
  {'lib/main.dart': source},
  prepare: (root) => generateSelectionClient(root, schema: _collectionSchema),
);

const _collectionSchema = <String, Object?>{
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
    'searchUsers': {
      'id': 1,
      'name': 'searchUsers',
      'module': 'user',
      'returnType': 'User',
      'returnList': true,
    },
  },
};

Future<void> _serveCollections(
  HttpServer server,
  List<String> selections,
) async {
  await for (final request in server) {
    final body = jsonDecode(
      await utf8.decoder.bind(request).join(),
    ) as Map<String, dynamic>;
    final select = body[r'$select'] as String? ?? '';
    selections.add(select);
    request.response.headers.contentType = ContentType.json;
    request.response.write(
      jsonEncode({
        'data': [
          {
            if (select.split(',').contains('id')) 'id': 1,
            if (select.split(',').contains('name')) 'name': 'Ada',
          },
        ],
      }),
    );
    await request.response.close();
  }
}

const _aggregateMain = r'''
import 'package:luxo_client/luxo_client.dart';
import 'src/luxo/client.dart';
import 'src/luxo/types.dart';
String consume(List<User> rows) => rows.first.name.value;
Future<String> list(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final rows = [user]; return rows.first.name.value;
}
Future<String> map(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final row = {'user': user}; return row['user']!.name.value;
}
Future<String> record(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final row = (user: user,); return row.user.name.value;
}
Future<String> nested(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final row = (items: [{'user': user}],); return row.items[0]['user']!.name.value;
}
Future<String> mapped(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final rows = [(user: user,)]; return rows.map((row) => row.user.name.value).single;
}
Future<String> manual(LuxoClient client) async {
  final user = (await client.searchUsers(select: 'id,name')).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  return consume([user]);
}
Future<String> interpolatedKey(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final key = 'user'; final row = {'$key': user}; return row['user']!.name.value;
}
Future<String> interpolatedIndex(LuxoClient client) async {
  final user = (await client.searchUsers()).first;
  if (user.id.value.toString() != '1') throw StateError('id');
  final key = 'user'; final row = {'user': user}; return row['$key']!.name.value;
}
Future<void> main() async {
  final client = LuxoClient.create('ENDPOINT');
  client.setMode(TransportMode.json);
  try {
    for (final read in [list, map, record, nested, mapped, manual, interpolatedKey, interpolatedIndex]) {
      if (await read(client) != 'Ada') throw StateError('lost aggregate field');
    }
  } finally { client.close(); }
}
''';

const _opaqueSelectionMain = r'''
import 'package:luxo_client/luxo_client.dart';
import 'src/luxo/client.dart';
import 'src/luxo/types.dart';
extension Labels on User {
  String get displayName => name.value;
  Selected<String> get alias => name;
  String label() => name.value;
}
class CustomClient extends LuxoClient {
  CustomClient(super.transport);
  Future<User> local({String? select}) async =>
      User(name: Selected.value(select ?? 'business'));
  @override Future<List<User>> searchUsers(
      {String? select, PreparedSelection? $selectionPlan}) =>
      super.searchUsers(select: select, $selectionPlan: $selectionPlan);
}
Future<void> main() async {
  final client = CustomClient(HttpTransport('ENDPOINT'));
  client.setMode(TransportMode.json);
  try {
    final inferred = await client.searchUsers();
    if (inferred.first.name.value != 'Ada') throw StateError('inherited API plan');
    final local = await client.local();
    if (local.name.value != 'business') throw StateError('ordinary method changed');
    final explicit = await client.searchUsers(select: 'id,name');
    final read = explicit.first.label;
    if (explicit.first.displayName != 'Ada' || explicit.first.alias.value != 'Ada' || read() != 'Ada') {
      throw StateError('explicit opaque access');
    }
  } finally { client.close(); }
}
''';

const _collectionMain = r'''
import 'package:luxo_client/luxo_client.dart';
import 'src/luxo/client.dart';
Future<String> filtered(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.where((user) => user.id.value.toString() == '1').map((user) => user.name.value).join(',');
}
Future<String> first(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.firstWhere((user) => user.id.value.toString() == '1').name.value;
}
Future<String> last(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.lastWhere((user) => user.id.value.toString() == '1').name.value;
}
Future<String> single(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.singleWhere((user) => user.id.value.toString() == '1').name.value;
}
Future<String> indexed(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.where((user) => user.id.value.toString() == '1').toList()[0].name.value;
}
Future<String> alias(LuxoClient client) async {
  final users = await client.searchUsers();
  final active = users.where((user) => user.id.value.toString() == '1');
  return active.first.name.value;
}
Future<String> scalars(LuxoClient client) async {
  final users = await client.searchUsers();
  return users.map((user) => user.name.value).where((name) => name.isNotEmpty).join(',');
}
Future<void> main() async {
  final client = LuxoClient.create('ENDPOINT');
  client.setMode(TransportMode.json);
  try {
    for (final read in [filtered, first, last, single, indexed, alias, scalars]) {
      if (await read(client) != 'Ada') throw StateError('collection result');
    }
  } finally { client.close(); }
}
''';

Future<SelectFixture> _generatedFixture(String source) => SelectFixture.create({
  'lib/label.dart': '''
import 'src/luxo/client.dart';
Future<String> label(LuxoClient client) async {
  final user = await client.getUser();
  return user.name.value;
}
''',
  'lib/identifier.dart': '''
import 'src/luxo/client.dart';
Future<String> identifier(LuxoClient client) async {
  final user = await client.getUser();
  return user.id.value.toString();
}
''',
  'bin/verify.dart': source,
}, prepare: generateSelectionClient);

const _streamSchema = <String, Object?>{
  'models': {
    'User': {
      'name': 'User',
      'usage': 'output',
      'fields': [
        {'id': 1, 'name': 'name', 'type': 'String'},
      ],
    },
    'Update': {
      'name': 'Update',
      'usage': 'output',
      'fields': [
        {'id': 1, 'name': 'id', 'type': 'Int'},
        {
          'id': 2,
          'name': 'user',
          'type': 'Model',
          'typeName': 'User',
          'relation': true,
        },
      ],
    },
  },
  'apis': {
    'updates': {
      'id': 1,
      'name': 'updates',
      'module': 'updates',
      'returnType': 'Update',
      'stream': true,
    },
  },
};

const _wrappedStreamMain = r'''
import 'dart:async';
import 'package:luxo_client/luxo_client.dart';
import 'src/luxo/client.dart';
import 'src/luxo/types.dart';
Future<void> main() async {
  final client = LuxoClient.create('ENDPOINT');
  client.setMode(TransportMode.json);
  final done = Completer<void>();
  String? value;
  Object? failure;
  try {
    final cancel = await client.subscribeUpdates(
      onData: (((Update update) { value = update.user.value.name.value; }) as void Function(Update))!,
      onError: (error) { failure = error; if (!done.isCompleted) done.complete(); },
      onDone: () { if (!done.isCompleted) done.complete(); },
    );
    await done.future.timeout(const Duration(seconds: 5));
    cancel();
    if (value != 'selected' || failure != null) throw StateError('lost selected relation: $failure / $value');
  } finally { client.close(); }
}
''';

Future<void> _serveWrappedStream(HttpServer server) async {
  await for (final request in server) {
    final socket = await WebSocketTransformer.upgrade(request);
    try {
      await for (final raw in socket) {
        final message = jsonDecode(raw as String) as Map<String, Object?>;
        expect(message[r'$sub'], 'updates');
        expect(message[r'$select'], 'user{name}');
        final id = message[r'$id'];
        socket.add(jsonEncode({r'$sub': id, 'ok': true}));
        socket.add(
          jsonEncode({
            r'$stream': id,
            'data': {
              'user': {'name': 'selected'},
            },
          }),
        );
        socket.add(jsonEncode({r'$end': id, 'ok': true}));
        break;
      }
    } finally {
      await socket.close();
    }
  }
}
