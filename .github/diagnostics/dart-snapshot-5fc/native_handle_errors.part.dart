part of 'artifact_publish.dart';

List<String> enumerateOwnedEntry(
  Directory project, {
  required bool regularFile,
}) {
  final parent = _WindowsSnapshotNode.open(project);
  try {
    if (!regularFile) {
      final directory = parent.openDirectory('entries');
      try {
        return directory._names();
      } finally {
        directory.close();
      }
    }
    final entry = parent._openEntry(
      'item.txt',
      _entryAccess | _snapshotWindowsRead,
    )!;
    try {
      // Confirm the same live regular-file handle can query its identity.
      _WindowsSnapshotNode._identityOf(entry, 'file');
      return _WindowsSnapshotNode(entry)._names();
    } finally {
      entry.close();
    }
  } finally {
    parent.close();
  }
}

void flushOwnedFile(Directory project, {required bool writable}) {
  final parent = _WindowsSnapshotNode.open(project);
  try {
    final file = (writable
        ? parent._openFile('item.txt', _entryAccess | _snapshotWindowsWrite)
        : parent.readFile('item.txt'))!;
    try {
      file.flush();
    } finally {
      file.close();
    }
  } finally {
    parent.close();
  }
}
