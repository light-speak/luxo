import 'dart:io';

import 'package:test/test.dart';

import 'native_handle_errors/artifact_publish.dart';

Directory createOwnedProject() {
  final scratch = Directory('../../.tmp')..createSync(recursive: true);
  final parent = Directory(scratch.resolveSymbolicLinksSync());
  final project = parent.createTempSync('dart-ntfs-handle-errors-');
  addTearDown(() => project.deleteSync(recursive: true));
  return project;
}

void main() {
  test(
    'directory enumeration reports the OS error for an owned regular file',
    () {
      final project = createOwnedProject();
      final item = File.fromUri(project.uri.resolve('item.txt'))
        ..writeAsStringSync('owned regular file');
      final entries = Directory.fromUri(project.uri.resolve('entries/'))
        ..createSync();
      File.fromUri(entries.uri.resolve('marker.txt'))
          .writeAsStringSync('child');

      expect(enumerateOwnedEntry(project, regularFile: false), ['marker.txt']);
      expect(
        () => enumerateOwnedEntry(project, regularFile: true),
        throwsA(
          isA<FileSystemException>()
              .having(
                (error) => error.message,
                'message',
                'Cannot enumerate build directory',
              )
              .having((error) => error.path, 'path', item.path)
              .having(
                (error) => error.osError?.errorCode,
                'Windows error',
                isIn([5, 87, 267]),
              ),
        ),
      );
      expect(enumerateOwnedEntry(project, regularFile: false), ['marker.txt']);
      expect(item.readAsStringSync(), 'owned regular file');
    },
    skip: !Platform.isWindows,
  );

  test('flush preserves access denied from an owned read-only file handle', () {
    final project = createOwnedProject();
    final item = File.fromUri(project.uri.resolve('item.txt'))
      ..writeAsStringSync('owned regular file');

    expect(
      () => flushOwnedFile(project, writable: false),
      throwsA(
        isA<FileSystemException>()
            .having(
              (error) => error.message,
              'message',
              'Cannot flush build output',
            )
            .having((error) => error.path, 'path', item.path)
            .having((error) => error.osError?.errorCode, 'Windows error', 5),
      ),
    );
    flushOwnedFile(project, writable: true);
    expect(item.readAsStringSync(), 'owned regular file');
  }, skip: !Platform.isWindows);
}
