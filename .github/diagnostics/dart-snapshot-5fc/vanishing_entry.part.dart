part of 'artifact_publish.dart';

final class _VanishingEntryNode extends _WindowsSnapshotNode {
  final File vanished;
  final File remaining;
  List<String>? enumerated;
  int? missingError;
  String? remainingAfterDeletion;

  _VanishingEntryNode(super.directory, this.vanished, this.remaining);

  @override
  List<String> _names() {
    final names = super._names();
    if (enumerated != null ||
        !names.contains('vanished.txt') ||
        !names.contains('remaining.txt')) {
      throw StateError('Unexpected native directory enumeration: $names');
    }
    enumerated = List.unmodifiable(names);
    vanished.deleteSync();
    remainingAfterDeletion = remaining.readAsStringSync();
    try {
      final opened = _relativeWindowsOpen(
        _directory.handle,
        'vanished.txt',
        _fileOpen,
        directory: false,
        reparse: true,
        access: _synchronousDeleteAndReadAttributes | _snapshotWindowsList,
      );
      _WindowsDirectory._(opened, vanished.path).close();
      throw StateError('Deleted fixture file still opens');
    } on FileSystemException catch (error) {
      missingError = error.osError?.errorCode;
    }
    return names;
  }
}

({
  List<String> enumerated,
  int? missingError,
  String? remainingAfterDeletion,
  List<String> remainingAfterClear,
  bool snapshotExistsAfterClose,
})
runVanishingEntryProbe(Directory project) {
  if (!Platform.isWindows) throw UnsupportedError('Requires native Windows');
  final snapshot = SnapshotDirectory.create(project);
  late final _VanishingEntryNode probe;
  late final List<String> remainingAfterClear;
  try {
    final root = snapshot._root as _WindowsSnapshotNode;
    final vanished = File.fromUri(
      snapshot.directory.uri.resolve('vanished.txt'),
    )..writeAsStringSync('disappearing');
    final remaining = File.fromUri(
      snapshot.directory.uri.resolve('remaining.txt'),
    )..writeAsStringSync('still here');
    probe = _VanishingEntryNode(root._directory, vanished, remaining);
    probe.clear();
    remainingAfterClear = snapshot.directory
        .listSync(followLinks: false)
        .map((entry) => entry.path)
        .toList();
  } finally {
    try {
      snapshot.close();
    } finally {
      snapshot.releaseHandles();
    }
  }
  return (
    enumerated: probe.enumerated!,
    missingError: probe.missingError,
    remainingAfterDeletion: probe.remainingAfterDeletion,
    remainingAfterClear: remainingAfterClear,
    snapshotExistsAfterClose: snapshot.directory.existsSync(),
  );
}
