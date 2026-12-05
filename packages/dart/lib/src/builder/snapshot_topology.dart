part of 'artifact_publish.dart';

typedef _SnapshotID = (int, int, int);
typedef _SnapshotEntryIdentity = ({_SnapshotID id, bool directory});
typedef _ShapeConflict = ({String original, bool directory});

final class _ShapeEntry {
  final _SnapshotID identity;
  final Map<String, _ShapeEntry>? children;

  _ShapeEntry.file(this.identity) : children = null;
  _ShapeEntry.directory(this.identity) : children = {};
}

final class _ShapeDraft {
  final directories = <String, _ShapeDraft>{};
  final files = <String, List<int>>{};
}

final class _ShapeJournal {
  final String originalPath;
  final String targetPath;
  final _SnapshotID parent;
  final staged = _snapshotName('.luxo-shape-');
  final saved = _snapshotName('.luxo-shape-');
  _ShapeEntry? replacement;
  _ShapeEntry? original;
  bool restore = false;

  _ShapeJournal(this.originalPath, this.targetPath, this.parent);
}

final class _ShapeParentUnavailable extends StateError {
  final Object? cause;

  _ShapeParentUnavailable(
    String path,
    String original,
    String saved,
    String staged, [
    this.cause,
  ]) : super(
         'Cannot resume build shape for $original: the original parent in '
         '$path is unavailable. Recovery entries $saved and $staged were '
         'left in the original parent.${cause == null ? '' : ' Cause: $cause'}',
       );
}

extension SnapshotShapeReconciliation on SnapshotDirectory {
  /// Resolves managed file and directory conflicts before ordinary writes.
  Map<String, List<int>> reconcileShapes(Map<String, List<int>> prepared) {
    requireUsable();
    _resumeShape();
    if (_shapeFiles.isEmpty && _shapeDirectories.isEmpty) return prepared;
    if (prepared.keys.every(_shapeFiles.containsKey)) return prepared;
    final aliases = <String, String>{};
    final spellings = <_SnapshotID, _ShapeSpellingIndex>{};
    Map<String, List<int>>? resolved;
    for (final entry in prepared.entries) {
      if (_shapeFiles.containsKey(entry.key)) continue;
      final path = _shapePathOnDisk(entry.key, aliases, spellings);
      if (path == entry.key) continue;
      if ((resolved ?? prepared).containsKey(path)) {
        throw StateError('Source paths share a build snapshot name: $path');
      }
      (resolved ??= Map.of(prepared))
        ..remove(entry.key)
        ..[path] = entry.value;
    }
    final outputs = resolved ?? prepared;
    _requireDistinctAliases(outputs, aliases);
    final conflicts = _shapeConflicts(outputs, aliases);
    for (final conflict in conflicts.entries) {
      _replaceShape(conflict.key, conflict.value, outputs);
    }
    return outputs;
  }

  Map<String, _ShapeConflict> _shapeConflicts(
    Map<String, List<int>> outputs,
    Map<String, String> aliases,
  ) {
    final conflicts = <String, _ShapeConflict>{};
    for (final name in outputs.keys) {
      if (_shapeFiles.containsKey(name)) continue;
      final original = aliases[name] ?? name;
      if (_shapeDirectories.containsKey(original)) {
        conflicts[name] = (original: original, directory: true);
      }
      for (var split = name.lastIndexOf('/'); split > 0;) {
        final ancestor = name.substring(0, split);
        final previous = aliases[ancestor] ?? ancestor;
        if (_shapeFiles.containsKey(previous)) {
          conflicts[ancestor] = (original: previous, directory: false);
        }
        split = name.lastIndexOf('/', split - 1);
      }
    }
    return conflicts;
  }

  String _shapePathOnDisk(
    String requested,
    Map<String, String> aliases,
    Map<_SnapshotID, _ShapeSpellingIndex> spellings,
  ) {
    validateProjectRelativePath(requested);
    final parts = nativeFileUri(Uri.parse(requested)).pathSegments;
    final actual = <String>[];
    var parent = _root;
    try {
      for (var index = 0; index < parts.length; index++) {
        final name = parts[index];
        validateSnapshotComponent(name, windows: Platform.isWindows);
        final entry = parent.entryIdentity(name);
        if (entry == null) return _shapePath([...actual, ...parts.skip(index)]);
        final last = index == parts.length - 1;
        final requestedPath = _shapePath([...actual, name]);
        final exactParent =
            !last &&
            entry.directory &&
            _shapeDirectories[requestedPath] == entry.id;
        final spelling = exactParent
            ? name
            : spellings
                  .putIfAbsent(
                    parent.identity,
                    () => _ShapeSpellingIndex(parent),
                  )
                  .resolve(parent, name, entry);
        final existingPath = _shapePath([...actual, spelling]);
        if (entry.directory == last) {
          final known = entry.directory
              ? _shapeDirectories[existingPath]
              : _shapeFiles[existingPath];
          if (known != entry.id) _unmanagedShape(existingPath);
          if (spelling != name) aliases[requestedPath] = existingPath;
          return _shapePath([...actual, ...parts.skip(index)]);
        }
        actual.add(spelling);
        if (last) return existingPath;
        parent = _openShapeParent(parent, spelling, entry.id);
      }
      return requested;
    } finally {
      if (!identical(parent, _root)) parent.close();
    }
  }

  _SnapshotNode _openShapeParent(
    _SnapshotNode parent,
    String spelling,
    _SnapshotID identity,
  ) {
    final next = parent.openDirectory(spelling);
    try {
      if (next.identity != identity) _unmanagedShape(spelling);
      if (!identical(parent, _root)) parent.close();
      return next;
    } catch (_) {
      next.close();
      rethrow;
    }
  }

  void _replaceShape(
    String target,
    _ShapeConflict conflict,
    Map<String, List<int>> prepared,
  ) {
    final relative = conflict.original;
    var reachedParent = false;
    try {
      _withParent(relative, (parent, name) {
        reachedParent = true;
        parent.requirePrivateDirectory();
        final original = _captureShape(parent, name, relative);
        if (original == null) {
          _forgetShape(relative);
          return;
        }
        final journal = _ShapeJournal(relative, target, parent.identity);
        _shapeJournal = journal;
        try {
          _stageShape(parent, journal, conflict.directory, prepared);
          _installShape(parent, name, original, journal);
        } catch (error, stack) {
          try {
            _resumeShape();
          } catch (recovery) {
            throw StateError(
              'Could not recover build shape $relative: $error; $recovery',
            );
          }
          Error.throwWithStackTrace(error, stack);
        }
        _resumeShape();
      });
    } on FileSystemException catch (error) {
      if (reachedParent || !_isMissing(error.osError?.errorCode)) rethrow;
      _forgetShape(relative);
    }
  }

  _ShapeEntry? _captureShape(
    _SnapshotNode parent,
    String name,
    String relative,
  ) {
    final expected = _shapeDirectories[relative];
    if (expected == null) {
      final stored = _shapeFiles[relative];
      if (stored == null) _unmanagedShape(relative);
      final file = parent.readFile(name);
      try {
        if (file == null) return null;
        if (file.identity != stored) _unmanagedShape(relative);
        return _ShapeEntry.file(stored);
      } finally {
        file?.close();
      }
    }
    final directory = _openShapeDirectory(parent, name);
    if (directory == null) return null;
    try {
      if (directory.identity != expected) _unmanagedShape(relative);
      final entry = _ShapeEntry.directory(expected);
      for (final child in directory._names()) {
        final path = _shapeChild(relative, child);
        final captured = _captureShape(directory, child, path);
        if (captured != null) entry.children![child] = captured;
      }
      return entry;
    } finally {
      directory.close();
    }
  }

  void _stageShape(
    _SnapshotNode parent,
    _ShapeJournal journal,
    bool wasDirectory,
    Map<String, List<int>> prepared,
  ) {
    if (wasDirectory) {
      _stageShapeFile(
        parent,
        journal.staged,
        prepared[journal.targetPath]!,
        (entry) => journal.replacement = entry,
      );
      return;
    }
    final prefix = '${journal.targetPath}/';
    final draft = _ShapeDraft();
    for (final entry in prepared.entries) {
      if (!entry.key.startsWith(prefix)) continue;
      final parts = nativeFileUri(Uri.parse(entry.key.substring(prefix.length)))
          .pathSegments;
      var target = draft;
      for (final directory in parts.take(parts.length - 1)) {
        validateSnapshotComponent(directory, windows: Platform.isWindows);
        target = target.directories.putIfAbsent(directory, _ShapeDraft.new);
      }
      validateSnapshotComponent(parts.last, windows: Platform.isWindows);
      target.files[parts.last] = entry.value;
    }
    _stageShapeDirectory(
      parent,
      journal.staged,
      draft,
      (entry) => journal.replacement = entry,
    );
  }

  void _installShape(
    _SnapshotNode parent,
    String name,
    _ShapeEntry original,
    _ShapeJournal journal,
  ) {
    _renameShape(parent, name, journal.saved, original, () {
      journal.original = original;
      journal.restore = true;
    });
    _verifyShape(parent, journal.saved, original, allowMissing: false);
    final replacement = journal.replacement!;
    _verifyShape(parent, journal.staged, replacement, allowMissing: false);
    final target = nativeFileUri(Uri.parse(journal.targetPath))
        .pathSegments
        .last;
    _renameShape(parent, journal.staged, target, replacement, () {
      // The new name is already visible. Update the live manifest before
      // attempting retirement, which can still fail on a permission error.
      journal.replacement = null;
      journal.restore = false;
      _forgetShape(journal.originalPath);
      _rememberShape(journal.targetPath, replacement);
    });
  }

  void _resumeShape() {
    final journal = _shapeJournal;
    if (journal == null) return;
    _withParent(journal.originalPath, (parent, name) {
      if (parent.identity != journal.parent) {
        throw _unavailableShapeParent(journal);
      }
      parent.requirePrivateDirectory();
      if (journal.restore) {
        _renameShape(parent, journal.saved, name, journal.original!, () {
          journal.original = null;
          journal.restore = false;
        });
      }
      _removeShape(parent, journal.staged, journal.replacement);
      journal.replacement = null;
      _removeShape(parent, journal.saved, journal.original);
      journal.original = null;
      _shapeJournal = null;
    }, recovery: journal);
  }

  _ShapeParentUnavailable _unavailableShapeParent(
    _ShapeJournal journal, [
    Object? cause,
  ]) => _ShapeParentUnavailable(
    directory.path,
    journal.originalPath,
    journal.saved,
    journal.staged,
    cause,
  );

  void _forgetShape(String relative) {
    _shapeFiles.removeWhere((key, _) => _insideShape(relative, key));
    _shapeDirectories.removeWhere((key, _) => _insideShape(relative, key));
  }

  void _rememberShape(String relative, _ShapeEntry entry) {
    final children = entry.children;
    if (children == null) {
      _shapeFiles[relative] = entry.identity;
      return;
    }
    _shapeDirectories[relative] = entry.identity;
    for (final child in children.entries) {
      _rememberShape(_shapeChild(relative, child.key), child.value);
    }
  }
}

void _requireDistinctAliases(
  Map<String, List<int>> outputs,
  Map<String, String> aliases,
) {
  if (aliases.isEmpty) return;
  final originals = <String>{};
  for (final original in aliases.values) {
    if (!originals.add(original) || outputs.containsKey(original)) {
      throw StateError('Source paths share a build snapshot name: $original');
    }
  }
  for (final path in outputs.keys) {
    for (var split = path.lastIndexOf('/'); split > 0;) {
      final ancestor = path.substring(0, split);
      if (originals.contains(ancestor)) {
        throw StateError('Source paths share a build snapshot name: $ancestor');
      }
      split = path.lastIndexOf('/', split - 1);
    }
  }
}

String _shapePath(Iterable<String> parts) =>
    Uri(pathSegments: parts).toString();

final class _ShapeSpellingIndex {
  final Set<String> _names;
  Map<_SnapshotEntryIdentity, String?>? _aliases;

  _ShapeSpellingIndex(_SnapshotNode parent) : _names = parent._names().toSet();

  String resolve(
    _SnapshotNode parent,
    String requested,
    _SnapshotEntryIdentity entry,
  ) {
    if (_names.contains(requested)) return requested;
    final aliases = _aliases ??= _indexAliases(parent);
    final spelling = aliases[entry];
    if (spelling == null || parent.entryIdentity(spelling) != entry) {
      _unmanagedShape('${parent.path}/$requested');
    }
    return spelling;
  }

  Map<_SnapshotEntryIdentity, String?> _indexAliases(_SnapshotNode parent) {
    final aliases = <_SnapshotEntryIdentity, String?>{};
    for (final name in _names) {
      final entry = parent.entryIdentity(name);
      if (entry == null) continue;
      aliases[entry] = aliases.containsKey(entry) ? null : name;
    }
    return aliases;
  }
}

bool _insideShape(String root, String path) =>
    path == root || path.startsWith('$root/');

String _shapeChild(String parent, String name) =>
    '$parent/${Uri(pathSegments: [name])}';

Never _unmanagedShape(String path) =>
    throw StateError('Cannot replace build shape with unowned content: $path');

_SnapshotNode? _openShapeDirectory(
  _SnapshotNode parent,
  String name, {
  bool deletable = false,
}) {
  try {
    return parent.openDirectory(name, deletable: deletable);
  } on FileSystemException catch (error) {
    if (_isMissing(error.osError?.errorCode)) return null;
    rethrow;
  }
}

void _stageShapeFile(
  _SnapshotNode parent,
  String name,
  List<int> bytes,
  void Function(_ShapeEntry) remember,
) {
  final file = parent.createFile(name, null);
  try {
    final _SnapshotID identity;
    try {
      identity = file.identity;
    } catch (_) {
      parent.removeOwnedFile(file, name);
      rethrow;
    }
    remember(_ShapeEntry.file(identity));
    file.writeAll(bytes);
  } finally {
    file.close();
  }
}

void _stageShapeDirectory(
  _SnapshotNode parent,
  String name,
  _ShapeDraft draft,
  void Function(_ShapeEntry) remember,
) {
  final directory = parent.openDirectory(name, create: true, exclusive: true);
  try {
    final _SnapshotID identity;
    try {
      identity = directory.identity;
    } catch (_) {
      directory.removeRoot(parent, name);
      rethrow;
    }
    final entry = _ShapeEntry.directory(identity);
    remember(entry);
    directory.requirePrivateDirectory();
    for (final child in draft.directories.entries) {
      _stageShapeDirectory(
        directory,
        child.key,
        child.value,
        (next) => entry.children![child.key] = next,
      );
    }
    for (final file in draft.files.entries) {
      _stageShapeFile(
        directory,
        file.key,
        file.value,
        (next) => entry.children![file.key] = next,
      );
    }
  } finally {
    directory.close();
  }
}

void _renameShape(
  _SnapshotNode parent,
  String from,
  String to,
  _ShapeEntry entry,
  void Function() moved,
) {
  if (entry.children == null) {
    final file = parent.readFile(from, deletable: true);
    try {
      if (file == null || file.identity != entry.identity)
        _unmanagedShape(from);
      parent.renameFile(file, from, to);
      moved();
    } finally {
      file?.close();
    }
    return;
  }
  final directory = parent.openDirectory(from, deletable: true);
  try {
    if (directory.identity != entry.identity) _unmanagedShape(from);
    parent.renameDirectory(directory, from, to);
    moved();
  } finally {
    directory.close();
  }
}

void _verifyShape(
  _SnapshotNode parent,
  String name,
  _ShapeEntry entry, {
  required bool allowMissing,
}) {
  final children = entry.children;
  if (children == null) {
    final file = parent.readFile(name);
    try {
      if (file == null) {
        if (!allowMissing) _unmanagedShape(name);
      } else if (file.identity != entry.identity) {
        _unmanagedShape(name);
      }
    } finally {
      file?.close();
    }
    return;
  }
  final directory = _openShapeDirectory(parent, name);
  if (directory == null) {
    if (!allowMissing) _unmanagedShape(name);
    return;
  }
  try {
    if (directory.identity != entry.identity) _unmanagedShape(name);
    final names = directory._names();
    if (!allowMissing && names.length != children.length) _unmanagedShape(name);
    for (final child in names) {
      final expected = children[child];
      if (expected == null) _unmanagedShape('${directory.path}/$child');
      _verifyShape(directory, child, expected, allowMissing: allowMissing);
    }
  } finally {
    directory.close();
  }
}

void _removeShape(_SnapshotNode parent, String name, _ShapeEntry? entry) {
  if (entry == null) return;
  _verifyShape(parent, name, entry, allowMissing: true);
  _unlinkShape(parent, name, entry);
}

void _unlinkShape(_SnapshotNode parent, String name, _ShapeEntry entry) {
  final children = entry.children;
  if (children == null) {
    final file = parent.readFile(name, deletable: true);
    if (file == null) return;
    try {
      if (file.identity != entry.identity) _unmanagedShape(name);
      parent.removeOwnedFile(file, name);
    } finally {
      file.close();
    }
    return;
  }
  final directory = _openShapeDirectory(parent, name, deletable: true);
  if (directory == null) return;
  try {
    if (directory.identity != entry.identity) _unmanagedShape(name);
    for (final child in children.entries) {
      _unlinkShape(directory, child.key, child.value);
    }
    directory.removeRoot(parent, name);
  } finally {
    directory.close();
  }
}
