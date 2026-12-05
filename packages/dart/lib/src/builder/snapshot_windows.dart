part of 'artifact_publish.dart';

const _snapshotWindowsDelete = 0x10000;
const _snapshotWindowsRead = 0x80000000;
const _snapshotWindowsWrite = 0x40000000;
const _snapshotWindowsReparse = 0x400;
const _snapshotWindowsList = 1;
const _snapshotWindowsFileId = 18;
const _snapshotWindowsFullDirectory = 2;
const _snapshotWindowsNoMoreFiles = -0x7ffffffa;
const _snapshotWindowsDisposition = 4;

late final _queryWindowsDirectory = _ntdll
    .lookupFunction<
      Int32 Function(
        Pointer<Void>,
        Pointer<Void>,
        Pointer<Void>,
        Pointer<Void>,
        Pointer<_IoStatusBlock>,
        Pointer<Uint8>,
        Uint32,
        Int32,
        Uint8,
        Pointer<_UnicodeString>,
        Uint8,
      ),
      int Function(
        Pointer<Void>,
        Pointer<Void>,
        Pointer<Void>,
        Pointer<Void>,
        Pointer<_IoStatusBlock>,
        Pointer<Uint8>,
        int,
        int,
        int,
        Pointer<_UnicodeString>,
        int,
      )
    >('NtQueryDirectoryFile');

class _WindowsSnapshotNode extends _SnapshotNode {
  final _WindowsDirectory _directory;

  @override
  final bool created;

  _WindowsSnapshotNode(this._directory, {this.created = false});

  static _WindowsSnapshotNode open(Directory directory) =>
      _WindowsSnapshotNode(_WindowsDirectory.open(directory.absolute.path));

  @override
  String get path => _directory.path;

  @override
  (int, int, int) get identity => _identityOf(_directory, 'directory');

  static (int, int, int) _identityOf(_WindowsDirectory entry, String kind) {
    final buffer = _allocate(24);
    try {
      final lastError = _windowsLastError;
      if (_getFileInformation(
            entry.handle,
            _snapshotWindowsFileId,
            buffer.cast(),
            24,
          ) ==
          0) {
        throw _fileError(
          'Cannot identify build $kind',
          entry.path,
          lastError(),
        );
      }
      final values = buffer.cast<Uint64>();
      if (values[1] == 0 && values[2] == 0) {
        throw FileSystemException('Build $kind has no file ID', entry.path);
      }
      return (values[0], values[1], values[2]);
    } finally {
      _free(buffer);
    }
  }

  @override
  bool get protectsDirectoryNames => true;

  @override
  void requirePrivateDirectory() {
    // FILE_CREATE supplies the handle to the newly created, exclusive object.
    // It never opens an existing directory with the same name.
  }

  @override
  _WindowsSnapshotNode openDirectory(
    String name, {
    bool create = false,
    bool exclusive = false,
    bool deletable = false,
  }) {
    final childPath = '$path\\$name';
    final access =
        _directoryAccess |
        _snapshotWindowsList |
        ((exclusive || deletable) ? _snapshotWindowsDelete : 0);
    Pointer<Void> handle;
    var created = false;
    if (create) {
      try {
        handle = _relativeWindowsOpen(
          _directory.handle,
          name,
          _fileCreate,
          reparse: true,
          access: access,
        );
        created = true;
      } on FileSystemException catch (error) {
        if (exclusive || !_isExists(error.osError?.errorCode)) rethrow;
        handle = _relativeWindowsOpen(
          _directory.handle,
          name,
          _fileOpen,
          reparse: true,
          access: access,
        );
      }
    } else {
      handle = _relativeWindowsOpen(
        _directory.handle,
        name,
        _fileOpen,
        reparse: true,
        access: access,
      );
    }
    final child = _WindowsDirectory._(handle, childPath);
    try {
      final attrs = child._attributes();
      if ((attrs & (_attributeDirectory | _snapshotWindowsReparse)) !=
          _attributeDirectory) {
        throw StateError(
          'Build directory is a link or has the wrong type: $childPath',
        );
      }
      return _WindowsSnapshotNode(child, created: created);
    } catch (_) {
      child.close();
      rethrow;
    }
  }

  @override
  _WindowsSnapshotFile? readFile(String name, {bool deletable = false}) =>
      _openFile(
        name,
        deletable
            ? _synchronousDeleteAndReadAttributes
            : _entryAccess | _snapshotWindowsRead,
      );

  @override
  _WindowsSnapshotFile createFile(String name, int? mode) => _openFile(
    name,
    _entryAccess | _snapshotWindowsWrite | _snapshotWindowsDelete,
    create: true,
  )!;

  _WindowsSnapshotFile? _openFile(
    String name,
    int access, {
    bool create = false,
  }) {
    final child = _openEntry(name, access, create: create);
    if (child == null) return null;
    try {
      if ((child._attributes() &
              (_snapshotWindowsReparse | _attributeDirectory)) !=
          0) {
        throw StateError('Build output is not a regular file: ${child.path}');
      }
      return _WindowsSnapshotFile(child);
    } catch (_) {
      child.close();
      rethrow;
    }
  }

  _WindowsDirectory? _openEntry(
    String name,
    int access, {
    bool create = false,
  }) {
    try {
      final handle = _relativeWindowsOpen(
        _directory.handle,
        name,
        create ? _fileCreate : _fileOpen,
        directory: false,
        reparse: true,
        access: access,
      );
      return _WindowsDirectory._(handle, '$path\\$name');
    } on FileSystemException catch (error) {
      if (!create && _isMissing(error.osError?.errorCode)) return null;
      rethrow;
    }
  }

  @override
  void renameFile(_SnapshotFile file, String from, String to) =>
      _renameEntry((file as _WindowsSnapshotFile)._file, to);

  @override
  void renameDirectory(_SnapshotNode opened, String from, String to) =>
      _renameEntry((opened as _WindowsSnapshotNode)._directory, to);

  void _renameEntry(_WindowsDirectory source, String name) {
    final error = _renameWindowsHandle(source.handle, _directory.handle, name);
    if (error != null) {
      throw _fileError('Cannot move build output', source.path, error);
    }
  }

  @override
  void installFile(_SnapshotFile file, String source, String target) {
    final opened = (file as _WindowsSnapshotFile)._file;
    final error = _renameWindowsHandle(
      opened.handle,
      _directory.handle,
      target,
      replace: true,
    );
    if (error != null)
      throw _fileError('Cannot replace build output', '$path\\$target', error);
  }

  @override
  int? publishFile(String source, _OutputDirectory target, String name) {
    final file = _openFile(source, _synchronousDeleteAndReadAttributes);
    if (file == null) return 2;
    try {
      return _renameWindowsHandle(
        file._file.handle,
        (target as _WindowsDirectory).handle,
        name,
      );
    } finally {
      file.close();
    }
  }

  @override
  void removeOwnedFile(_SnapshotFile file, String name) =>
      _markDeleted((file as _WindowsSnapshotFile)._file);

  @override
  _SnapshotEntryIdentity? entryIdentity(String name) {
    final entry = _openEntry(name, _entryAccess);
    if (entry == null) return null;
    try {
      final attrs = entry._attributes();
      if ((attrs & _snapshotWindowsReparse) != 0) return null;
      return (
        id: _identityOf(entry, 'entry'),
        directory: (attrs & _attributeDirectory) != 0,
      );
    } finally {
      entry.close();
    }
  }

  @override
  void removeFile(String name) {
    final file = _openFile(name, _synchronousDeleteAndReadAttributes);
    if (file == null) return;
    try {
      _markDeleted(file._file);
    } finally {
      file.close();
    }
  }

  @override
  void clear() {
    for (final name in _names()) {
      final child = _openEntry(
        name,
        _synchronousDeleteAndReadAttributes | _snapshotWindowsList,
      );
      if (child == null) continue;
      try {
        final flags = child._attributes();
        if ((flags & (_attributeDirectory | _snapshotWindowsReparse)) ==
            _attributeDirectory) {
          _WindowsSnapshotNode(child).clear();
        }
        _markDeleted(child);
      } finally {
        child.close();
      }
    }
  }

  @override
  List<String> _names() {
    const bufferLength = 65536;
    final ioSize = sizeOf<_IoStatusBlock>();
    final memory = _allocate(ioSize + bufferLength);
    try {
      final io = memory.cast<_IoStatusBlock>();
      final buffer = memory + ioSize;
      final page = WindowsDirectoryPage(buffer.asTypedList(bufferLength));
      var restart = 1;
      final names = <String>[];
      while (true) {
        // This handle uses synchronous I/O. The status comes from the same
        // call as the records and survives any Dart FFI thread transition.
        final status = _queryWindowsDirectory(
          _directory.handle,
          nullptr,
          nullptr,
          nullptr,
          io,
          buffer,
          bufferLength,
          _snapshotWindowsFullDirectory,
          0,
          nullptr,
          restart,
        );
        if (status == _snapshotWindowsNoMoreFiles) return names;
        if (status != 0) {
          throw _fileError(
            'Cannot enumerate build directory',
            path,
            _ntStatusError(status),
          );
        }
        restart = 0;
        page.appendNames(names, bytesWritten: io.ref.information);
      }
    } finally {
      _free(memory);
    }
  }

  static void _markDeleted(_WindowsDirectory entry) {
    final deleted = _allocate(1);
    try {
      deleted.value = 1;
      final lastError = _windowsLastError;
      if (_snapshotSetFileInformation(
            entry.handle,
            _snapshotWindowsDisposition,
            deleted.cast(),
            1,
          ) ==
          0) {
        throw _fileError('Cannot remove build output', entry.path, lastError());
      }
    } finally {
      _free(deleted);
    }
  }

  @override
  void removeRoot(_SnapshotNode parent, String name) =>
      _markDeleted(_directory);

  @override
  void moveDirectory(String from, _SnapshotNode parent, String to) =>
      throw UnsupportedError('Windows cleanup uses directory handles');

  @override
  void close() => _directory.close();
}

class _WindowsSnapshotFile extends _SnapshotFile {
  final _WindowsDirectory _file;
  _WindowsSnapshotFile(this._file);

  @override
  (int, int, int) get identity =>
      _WindowsSnapshotNode._identityOf(_file, 'file');

  @override
  int? get mode => null;

  @override
  int read(Pointer<Uint8> buffer, int size) =>
      _transfer(_snapshotReadWindows, buffer, size, reading: true);

  @override
  int write(Pointer<Uint8> buffer, int size) =>
      _transfer(_snapshotWriteWindows, buffer, size);

  int _transfer(
    _SnapshotWindowsTransfer transfer,
    Pointer<Uint8> buffer,
    int size, {
    bool reading = false,
  }) {
    final transferred = _allocate(4).cast<Uint32>();
    try {
      final lastError = _windowsLastError;
      if (transfer(_file.handle, buffer.cast(), size, transferred, nullptr) ==
          0) {
        final error = lastError();
        if (reading && error == 38) return 0;
        throw _fileError('Cannot transfer build output', _file.path, error);
      }
      return transferred.value;
    } finally {
      _free(transferred.cast());
    }
  }

  @override
  void flush() {
    final lastError = _windowsLastError;
    if (_snapshotFlushWindows(_file.handle) == 0) {
      throw _fileError('Cannot flush build output', _file.path, lastError());
    }
  }

  @override
  void close() => _file.close();
}

typedef _SnapshotWindowsTransferNative = Int32 Function(
  Pointer<Void>,
  Pointer<Void>,
  Uint32,
  Pointer<Uint32>,
  Pointer<Void>,
);
typedef _SnapshotWindowsTransfer = int Function(
  Pointer<Void>,
  Pointer<Void>,
  int,
  Pointer<Uint32>,
  Pointer<Void>,
);
late final _snapshotReadWindows = _kernel
    .lookupFunction<_SnapshotWindowsTransferNative, _SnapshotWindowsTransfer>(
      'ReadFile',
    );
late final _snapshotWriteWindows = _kernel
    .lookupFunction<_SnapshotWindowsTransferNative, _SnapshotWindowsTransfer>(
      'WriteFile',
    );
late final _snapshotFlushWindows = _kernel
    .lookupFunction<Int32 Function(Pointer<Void>), int Function(Pointer<Void>)>(
      'FlushFileBuffers',
    );
late final _snapshotSetFileInformation = _kernel
    .lookupFunction<
      Int32 Function(Pointer<Void>, Int32, Pointer<Void>, Uint32),
      int Function(Pointer<Void>, int, Pointer<Void>, int)
    >('SetFileInformationByHandle');
