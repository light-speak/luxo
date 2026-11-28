import 'dart:io';

import 'package:test/test.dart';

import 'native_263/artifact_publish.dart';

void main() {
  test('clear resumes after a natively enumerated child disappears', () {
    final scratch = Directory('../../.tmp')..createSync(recursive: true);
    final parent = Directory(scratch.resolveSymbolicLinksSync());
    final project = parent.createTempSync('dart-ntfs-clear-');
    addTearDown(() => project.deleteSync(recursive: true));
    final outside = File.fromUri(project.uri.resolve('unchanged.txt'))
      ..writeAsStringSync('outside snapshot');

    final result = runVanishingEntryProbe(project);

    expect(
      result.enumerated,
      unorderedEquals(['vanished.txt', 'remaining.txt']),
    );
    expect(result.missingError, anyOf(2, 3));
    expect(result.remainingAfterDeletion, 'still here');
    expect(result.remainingAfterClear, isEmpty);
    expect(result.snapshotExistsAfterClose, isFalse);
    expect(outside.readAsStringSync(), 'outside snapshot');
    expect(Directory.fromUri(project.uri.resolve('.tmp/')).listSync(), isEmpty);
  }, skip: !Platform.isWindows);
}
