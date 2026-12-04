part of 'artifact_publish.dart';

const _snapshotArtifactName = 'luxo-release';
const _snapshotAnchorPrefix = '.luxo-snapshot-';
final _snapshotAnchorName = RegExp(r'^\.luxo-snapshot-[0-9a-f]{32}$');
final _snapshotRandom = Random.secure();

final class SnapshotCleanupException implements Exception {
  final String path;
  final Object cause;
  final Object cleanupError;

  const SnapshotCleanupException(this.path, this.cause, this.cleanupError);

  @override
  String toString() =>
      'Build output operation failed at $path: $cause. '
      'Cleanup error: $cleanupError';
}

String _snapshotName(String prefix) {
  const hex = '0123456789abcdef';
  final suffix = Uint8List(32);
  for (var start = 0; start < suffix.length; start += 8) {
    final word = _snapshotRandom.nextInt(1 << 32);
    for (var position = 0; position < 8; position++) {
      suffix[start + position] = hex.codeUnitAt(
        (word >> (28 - position * 4)) & 15,
      );
    }
  }
  return prefix + String.fromCharCodes(suffix);
}

/// A private snapshot whose file operations stay relative to opened directories.
class SnapshotDirectory {
  final Directory directory;
  final _SnapshotNode _parent;
  final _SnapshotNode _retirementParent;
  final _SnapshotNode _root;
  final _shapeDirectories = <String, _SnapshotID>{};
  final _shapeFiles = <String, _SnapshotID>{};
  _ShapeJournal? _shapeJournal;
  String _name;
  _SnapshotNode? _artifactParent;
  bool _retired = false;
  bool _cleanupStarted = false;
  bool _closed = false;

  SnapshotDirectory._(
    this.directory,
    this._parent,
    this._retirementParent,
    this._root,
    this._name,
  );

  static bool isProjectAnchorName(String name) =>
      _snapshotAnchorName.hasMatch(name);

  static SnapshotDirectory create(Directory project) {
    final projectHandle = _SnapshotNode.open(project);
    _SnapshotNode? parent;
    SnapshotDirectory? snapshot;
    try {
      parent = projectHandle.openDirectory('.tmp', create: true);
      final retirement = parent.protectsDirectoryNames ? parent : projectHandle;
      final needsAnchor = !identical(parent, retirement);
      if (needsAnchor) {
        retirement.requireRetirementParent();
        if (retirement.identity.$1 != parent.identity.$1) {
          throw StateError(
            'Build scratch and retirement directories are on different volumes',
          );
        }
      }
      final name = _snapshotName('luxo-selection-');
      final staging = needsAnchor ? _snapshotName(_snapshotAnchorPrefix) : name;
      final directory = Directory.fromUri(
        nativeFileUri(project.uri.resolve('.tmp/$name/')),
      );
      final root = _createRoot(retirement, staging, parent, name);
      snapshot = SnapshotDirectory._(directory, parent, retirement, root, name);
      return snapshot;
    } finally {
      try {
        if (snapshot == null) parent?.close();
      } finally {
        if (!identical(snapshot?._retirementParent, projectHandle)) {
          projectHandle.close();
        }
      }
    }
  }

  static _SnapshotNode _createRoot(
    _SnapshotNode stagingParent,
    String staging,
    _SnapshotNode visibleParent,
    String name,
  ) {
    final root = stagingParent.openDirectory(
      staging,
      create: true,
      exclusive: true,
    );
    try {
      root.requirePrivateDirectory();
      if (!identical(stagingParent, visibleParent)) {
        stagingParent.moveDirectory(staging, visibleParent, name);
      }
      return root;
    } catch (error) {
      try {
        stagingParent.requireRetirementParent();
        if (stagingParent.ownsDirectory(staging, root)) {
          // The directory is still empty. Never recurse after a failed create.
          root.removeRoot(stagingParent, staging);
        }
      } catch (cleanupError) {
        throw StateError(
          'Could not create build snapshot: $error; $cleanupError',
        );
      } finally {
        root.close();
      }
      rethrow;
    }
  }

  bool get isClosed => _closed;

  void requireUsable() {
    if (_cleanupStarted || _retired || _closed) {
      throw StateError('Build snapshot is closing');
    }
  }

  void requireVisible() {
    requireUsable();
    final visible = _SnapshotNode.open(directory);
    try {
      if (visible.identity != _root.identity ||
          !_parent.ownsDirectory(_name, _root)) {
        throw StateError('Build output was replaced: ${directory.path}');
      }
    } finally {
      visible.close();
    }
    final resolved = directory.resolveSymbolicLinksSync();
    if (resolved != directory.absolute.path &&
        Uri.directory(resolved) != directory.uri) {
      throw StateError('Build output was replaced: ${directory.path}');
    }
  }

  void writeIfChanged(String relative, List<int> bytes) {
    _withParent(relative, create: true, (parent, name) {
      final old = parent.readFile(name);
      int? mode;
      if (old != null) {
        try {
          if (old.hasBytes(bytes)) return;
          mode = old.mode;
        } finally {
          old.close();
        }
      }
      final temporary = _snapshotName('.luxo-write-');
      final file = parent.createFile(temporary, mode);
      var installed = false;
      try {
        final identity = file.identity;
        file.writeAll(bytes);
        parent.installFile(file, temporary, name);
        installed = true;
        _shapeFiles[relative] = identity;
      } catch (error, stack) {
        try {
          _finishSnapshotWrite(file, parent, temporary, installed);
        } catch (cleanupError) {
          Error.throwWithStackTrace(
            SnapshotCleanupException(
              '${parent.path}/$temporary',
              error,
              cleanupError,
            ),
            stack,
          );
        }
        rethrow;
      }
      _finishSnapshotWrite(file, parent, temporary, installed);
    });
  }

  void retireMissing(Map<String, List<int>> prepared) {
    requireUsable();
    final stale = _shapeFiles.keys.where((key) => !prepared.containsKey(key));
    for (final relative in stale.toList()) {
      _retire(relative, _shapeFiles[relative]!);
      _shapeFiles.remove(relative);
    }
  }

  void _retire(String relative, _SnapshotID expected) {
    try {
      _withParent(relative, (parent, name) {
        final file = parent.readFile(name, deletable: true);
        if (file == null) return;
        try {
          if (file.identity == expected) parent.removeOwnedFile(file, name);
        } finally {
          file.close();
        }
      });
    } on FileSystemException catch (error) {
      if (!_isMissing(error.osError?.errorCode)) rethrow;
    }
  }

  File prepareArtifact() {
    requireVisible();
    if (_artifactParent != null)
      throw StateError('Build artifact was already prepared');
    _artifactParent = _root.openDirectory('.tmp', create: true);
    return File.fromUri(
      nativeFileUri(directory.uri.resolve('.tmp/$_snapshotArtifactName')),
    );
  }

  void publishArtifact(PreparedOutput destination) {
    requireVisible();
    final parent = _artifactParent;
    if (parent == null) throw StateError('Build artifact was not prepared');
    destination._publishFrom(
      (target, name) => parent.publishFile(_snapshotArtifactName, target, name),
    );
  }

  void _withParent(
    String relative,
    void Function(_SnapshotNode, String) use, {
    bool create = false,
    _ShapeJournal? recovery,
  }) {
    requireUsable();
    final parts = _projectRelativeUri(relative).pathSegments;
    for (final part in parts) {
      validateSnapshotComponent(part, windows: Platform.isWindows);
    }
    var parent = _root;
    try {
      for (var index = 0; index < parts.length - 1; index++) {
        final next = _openSnapshotParent(
          parent,
          parts[index],
          create,
          recovery,
        );
        final previous = parent;
        parent = next;
        if (!identical(previous, _root)) previous.close();
        if (next.created) {
          final relative = Uri(pathSegments: parts.take(index + 1)).toString();
          _shapeDirectories[relative] = next.identity;
        }
      }
      use(parent, parts.last);
    } finally {
      if (!identical(parent, _root)) parent.close();
    }
  }

  _SnapshotNode _openSnapshotParent(
    _SnapshotNode parent,
    String name,
    bool create,
    _ShapeJournal? recovery,
  ) {
    try {
      return parent.openDirectory(name, create: create);
    } on FileSystemException catch (error, stack) {
      if (recovery != null && _isMissing(error.osError?.errorCode)) {
        Error.throwWithStackTrace(
          _unavailableShapeParent(recovery, error),
          stack,
        );
      }
      rethrow;
    } on StateError catch (error, stack) {
      if (recovery != null && parent.entryIdentity(name)?.directory != true) {
        Error.throwWithStackTrace(
          _unavailableShapeParent(recovery, error),
          stack,
        );
      }
      rethrow;
    }
  }

  void close() {
    if (_closed) return;
    try {
      _resumeShape();
    } on _ShapeParentUnavailable catch (error, stack) {
      // Release the snapshot without removing any unverified recovery entries.
      try {
        releaseHandles();
      } catch (cleanupError) {
        Error.throwWithStackTrace(
          SnapshotCleanupException(directory.path, error, cleanupError),
          stack,
        );
      }
      rethrow;
    }
    _cleanupStarted = true;
    final artifactParent = _artifactParent;
    _artifactParent = null;
    artifactParent?.close();
    // Direct deletion by handle is available on Windows. POSIX needs a
    // private name so recursive cleanup never authorizes the exposed name.
    if (Platform.isWindows) {
      if (!_parent.ownsDirectory(_name, _root)) {
        releaseHandles();
        throw StateError(
          'Refusing to remove an unowned build directory: ${directory.path}',
        );
      }
      _root.clear();
      _root.removeRoot(_parent, _name);
    } else {
      _retirementParent.requireRetirementParent();
      _retireName();
      if (!_retirementParent.ownsDirectory(_name, _root)) {
        final recovery = '${_retirementParent.path}/$_name';
        releaseHandles();
        throw StateError(
          'Owned build directory moved before cleanup: $recovery',
        );
      }
      _root.clear();
      _retirementParent.requireRetirementParent();
      if (!_retirementParent.ownsDirectory(_name, _root)) {
        final recovery = '${_retirementParent.path}/$_name';
        releaseHandles();
        throw StateError(
          'Owned build directory moved during cleanup: $recovery',
        );
      }
      _root.removeRoot(_retirementParent, _name);
    }
    releaseHandles();
  }

  void _retireName() {
    if (_retired) return;
    if (!_parent.ownsDirectory(_name, _root)) {
      releaseHandles();
      throw StateError(
        'Refusing to remove an unowned build directory: ${directory.path}',
      );
    }
    final originalName = _name;
    final retired = _snapshotName(_snapshotAnchorPrefix);
    _parent.moveDirectory(_name, _retirementParent, retired);
    _name = retired;
    _retired = true;
    try {
      if (!_retirementParent.ownsDirectory(retired, _root)) {
        throw StateError(
          'Refusing to remove an unowned build directory: ${directory.path}',
        );
      }
    } catch (error) {
      try {
        _retirementParent.moveDirectory(retired, _parent, originalName);
      } catch (restoreError) {
        throw StateError(
          'Preserved unverified entry at ${_retirementParent.path}/$retired: '
          '$error; $restoreError',
        );
      } finally {
        releaseHandles();
      }
      rethrow;
    }
  }

  void releaseHandles() {
    if (_closed) return;
    _closed = true;
    final artifactParent = _artifactParent;
    _artifactParent = null;
    try {
      artifactParent?.close();
    } finally {
      try {
        _root.close();
      } finally {
        try {
          _parent.close();
        } finally {
          if (!identical(_parent, _retirementParent)) _retirementParent.close();
        }
      }
    }
  }
}

void _finishSnapshotWrite(
  _SnapshotFile file,
  _SnapshotNode parent,
  String temporary,
  bool installed,
) {
  Object? closeError;
  StackTrace? closeStack;
  try {
    file.close();
  } catch (error, stack) {
    closeError = error;
    closeStack = stack;
  }
  if (!installed) {
    try {
      parent.removeFile(temporary);
    } catch (error) {
      if (closeError != null) {
        Error.throwWithStackTrace(
          SnapshotCleanupException(
            '${parent.path}/$temporary',
            closeError,
            error,
          ),
          closeStack!,
        );
      }
      rethrow;
    }
  }
  if (closeError != null) Error.throwWithStackTrace(closeError, closeStack!);
}

abstract class _SnapshotNode {
  static _SnapshotNode open(Directory directory) {
    if (Platform.isWindows) return _WindowsSnapshotNode.open(directory);
    if (Platform.isMacOS || Platform.isLinux)
      return _PosixSnapshotNode.open(directory);
    throw UnsupportedError('Owned build snapshots are unavailable');
  }

  String get path;
  bool get created;
  (int, int, int) get identity;
  bool get protectsDirectoryNames;
  void requireRetirementParent() {
    if (!protectsDirectoryNames) {
      throw StateError('Build directory cannot safely retire snapshots: $path');
    }
  }

  void requirePrivateDirectory();
  _SnapshotNode openDirectory(
    String name, {
    bool create = false,
    bool exclusive = false,
    bool deletable = false,
  });
  _SnapshotFile? readFile(String name, {bool deletable = false});
  _SnapshotFile createFile(String name, int? mode);
  void installFile(_SnapshotFile file, String source, String target);
  int? publishFile(String source, _OutputDirectory target, String name);
  void removeFile(String name);
  void removeOwnedFile(_SnapshotFile file, String name);
  _SnapshotEntryIdentity? entryIdentity(String name);
  void renameFile(_SnapshotFile file, String from, String to);
  void renameDirectory(_SnapshotNode opened, String from, String to) =>
      moveDirectory(from, this, to);
  List<String> _names();
  void clear();
  void removeRoot(_SnapshotNode parent, String name);
  void moveDirectory(String from, _SnapshotNode parent, String to);
  void close();

  bool ownsDirectory(String name, _SnapshotNode expected) {
    _SnapshotNode child;
    try {
      child = openDirectory(name);
    } on FileSystemException catch (error) {
      if (_isMissing(error.osError?.errorCode)) return false;
      rethrow;
    } on StateError {
      return false;
    }
    try {
      return child.identity == expected.identity;
    } finally {
      child.close();
    }
  }
}

abstract class _SnapshotFile {
  (int, int, int) get identity;
  int? get mode;
  void close();
  int read(Pointer<Uint8> buffer, int size);
  int write(Pointer<Uint8> buffer, int size);
  void flush();

  bool hasBytes(List<int> bytes) {
    final buffer = _allocate(min(bytes.length + 1, 65536));
    try {
      var offset = 0;
      while (true) {
        final remaining = bytes.length - offset;
        final count = read(buffer, min(remaining + 1, 65536));
        if (count == 0) return remaining == 0;
        if (count > remaining) return false;
        final chunk = buffer.asTypedList(count);
        for (var i = 0; i < count; i++) {
          if (chunk[i] != bytes[offset + i]) return false;
        }
        offset += count;
      }
    } finally {
      _free(buffer);
    }
  }

  void writeAll(List<int> bytes) {
    if (bytes.isEmpty) {
      flush();
      return;
    }
    final buffer = _allocate(min(bytes.length, 65536));
    try {
      for (var offset = 0; offset < bytes.length;) {
        final end = min(offset + 65536, bytes.length);
        final length = end - offset;
        buffer.asTypedList(length).setRange(0, length, bytes, offset);
        for (var written = 0; written < length;) {
          final count = write(buffer + written, length - written);
          if (count <= 0) throw StateError('Could not write build snapshot');
          written += count;
        }
        offset = end;
      }
      flush();
    } finally {
      _free(buffer);
    }
  }
}
