part of 'artifact_publish.dart';

int get _snapshotPosixCloexec => Platform.isMacOS ? 0x01000000 : 0x00080000;
bool get _snapshotLinuxArm =>
    Abi.current() == Abi.linuxArm64 || Abi.current() == Abi.linuxArm;
int get _snapshotPosixNoFollow =>
    Platform.isMacOS ? 0x100 : (_snapshotLinuxArm ? 0x8000 : 0x20000);
int get _snapshotPosixDirectory =>
    Platform.isMacOS ? 0x00100000 : (_snapshotLinuxArm ? 0x4000 : 0x10000);
int get _snapshotPosixNonblocking => Platform.isMacOS ? 4 : 0x800;
int get _snapshotPosixCreate => Platform.isMacOS ? 0x200 : 0x40;
int get _snapshotPosixExclusive => Platform.isMacOS ? 0x800 : 0x80;
int get _snapshotPosixSymlink => Platform.isMacOS ? 62 : 40;
bool _snapshotIsNonDirectory(int error) =>
    error == 20 || error == _snapshotPosixSymlink;

class _PosixSnapshotNode extends _SnapshotNode {
  final _PosixDirectory _directory;

  @override
  final bool created;

  _PosixSnapshotNode(this._directory, {this.created = false});

  static _PosixSnapshotNode open(Directory directory) =>
      _PosixSnapshotNode(_PosixDirectory.open(directory.absolute.path));

  @override
  String get path => _directory.path;

  @override
  (int, int, int) get identity {
    final stat = _directory._stat();
    return (stat.device, stat.inode, 0);
  }

  @override
  bool get protectsDirectoryNames {
    final stat = _directory._stat();
    final currentUserOwnsParent = stat.owner == _snapshotEffectiveUser();
    final sharedWrite = (stat.mode & 0x12) != 0;
    final sticky = (stat.mode & 0x200) != 0;
    // The owner of a sticky directory controls its own entries. A local
    // filesystem and trustworthy permission metadata are required either way.
    return currentUserOwnsParent &&
        (!sharedWrite || sticky) &&
        _hasLocalPermissions() &&
        (!Platform.isMacOS || _hasSafeDarwinACL(private: false));
  }

  @override
  void requirePrivateDirectory() {
    final stat = _directory._stat();
    if (stat.owner != _snapshotEffectiveUser() ||
        (stat.mode & 0x3f) != 0 ||
        !_hasLocalPermissions() ||
        (Platform.isMacOS && !_hasSafeDarwinACL(private: true))) {
      throw StateError('Build snapshot is not private: $path');
    }
  }

  bool _hasLocalPermissions() {
    final memory = _allocate(4096);
    try {
      final errno = _errnoLocation();
      if (_snapshotStatFs(_directory.fd, memory) != 0) {
        throw _fileError('Cannot inspect build volume', path, errno.value);
      }
      if (Platform.isMacOS) {
        // Darwin's 64-bit statfs has f_flags after f_fsid, f_owner and f_type.
        const local = 0x00001000;
        const ignoreOwnership = 0x00200000;
        final flags = (memory + 64).cast<Uint32>().value;
        if ((flags & (local | ignoreOwnership)) != local) return false;
        final fsType = (memory + 72).asTypedList(16);
        final end = fsType.indexOf(0);
        final name = String.fromCharCodes(
          fsType,
          0,
          end < 0 ? fsType.length : end,
        );
        return name == 'apfs' || name == 'hfs';
      }
      // Linux f_type is the first native long. POSIX ACLs on these local
      // filesystems are bounded by the group permission bits in st_mode.
      return switch (memory.cast<IntPtr>().value & 0xffffffff) {
        0x0000ef53 || // ext2/ext3/ext4
        0x58465342 || // xfs
        0x9123683e || // btrfs
        0x01021994 || // tmpfs
        0x794c7630 => true, // overlayfs
        _ => false,
      };
    } finally {
      _free(memory);
    }
  }

  bool _hasSafeDarwinACL({required bool private}) {
    final errno = _errnoLocation();
    final acl = _snapshotGetACL(_directory.fd, 0x100); // ACL_TYPE_EXTENDED
    if (acl == nullptr) {
      requireDarwinSnapshotACLAbsent(path, errno.value);
      return true;
    }
    final arena = _NativeArena();
    try {
      final entry = arena
          .allocate(sizeOf<Pointer<Void>>())
          .cast<Pointer<Void>>();
      final flags = arena
          .allocate(sizeOf<Pointer<Void>>())
          .cast<Pointer<Void>>();
      final tag = arena.allocate(sizeOf<Int32>()).cast<Int32>();
      final permissions = arena.allocate(sizeOf<Uint64>()).cast<Uint64>();
      _readDarwinACLFlags(acl, flags);
      // Libc preserves the kernel ACL flags in addition to its public flag.
      const sdkDeferredInheritance = 1; // ACL_FLAG_DEFER_INHERIT
      const kernelDeferredInheritance = 1 << 16; // KAUTH_ACL_DEFER_INHERIT
      if (_hasDarwinACLFlag(flags.value, sdkDeferredInheritance) ||
          _hasDarwinACLFlag(flags.value, kernelDeferredInheritance)) {
        return false;
      }

      var position = 0; // ACL_FIRST_ENTRY
      while (_snapshotGetACLEntry(acl, position, entry) == 0) {
        position = -1; // ACL_NEXT_ENTRY
        if (_snapshotGetACLTag(entry.value, tag) != 0) {
          throw _fileError(
            'Cannot inspect build ACL entry kind',
            path,
            errno.value,
          );
        }
        switch (classifyDarwinSnapshotACLTag(tag.value)) {
          case DarwinSnapshotACLTag.deny:
            continue;
          case DarwinSnapshotACLTag.unknown:
            return false;
          case DarwinSnapshotACLTag.allow:
            break;
        }
        if (_snapshotGetACLPermissions(entry.value, permissions) != 0) {
          throw _fileError(
            'Cannot inspect build ACL permissions',
            path,
            errno.value,
          );
        }
        if (!_allowsDarwinSnapshot(
          permissions.value,
          entry.value,
          flags,
          private,
        )) {
          return false;
        }
      }
      // A valid ACL copied from the fd uses EINVAL at the end of this iterator.
      if (errno.value == 22) return true;
      throw _fileError('Cannot enumerate build ACL entries', path, errno.value);
    } finally {
      try {
        arena.close();
      } finally {
        _snapshotFreeACL(acl);
      }
    }
  }

  bool _allowsDarwinSnapshot(
    int permissions,
    Pointer<Void> entry,
    Pointer<Pointer<Void>> flags,
    bool private,
  ) {
    switch (classifyDarwinSnapshotACLGrant(permissions, private: private)) {
      case DarwinSnapshotACLGrant.allow:
        return true;
      case DarwinSnapshotACLGrant.deny:
        return false;
      case DarwinSnapshotACLGrant.requireNoInheritance:
        break;
    }

    _readDarwinACLFlags(entry, flags);
    const fileInherit = 1 << 5;
    const directoryInherit = 1 << 6;
    // Check grants before mkdir, including file-only grants propagated via a
    // directory. The new private child's actual ACL is checked separately.
    return !_hasDarwinACLFlag(flags.value, fileInherit) &&
        !_hasDarwinACLFlag(flags.value, directoryInherit);
  }

  void _readDarwinACLFlags(Pointer<Void> object, Pointer<Pointer<Void>> flags) {
    final errno = _errnoLocation();
    if (_snapshotGetACLFlags(object, flags) != 0) {
      throw _fileError(
        'Cannot inspect build ACL inheritance',
        path,
        errno.value,
      );
    }
  }

  bool _hasDarwinACLFlag(Pointer<Void> flags, int flag) {
    final errno = _errnoLocation();
    final value = decodeDarwinSnapshotACLFlag(_snapshotGetACLFlag(flags, flag));
    if (value != null) return value;
    throw _fileError(
      'Cannot inspect build ACL inheritance flag',
      path,
      errno.value,
    );
  }

  @override
  _PosixSnapshotNode openDirectory(
    String name, {
    bool create = false,
    bool exclusive = false,
    bool deletable = false,
  }) {
    final native = _nativePath(name);
    final childPath = '$path/$name';
    try {
      final errno = _errnoLocation();
      var created = false;
      if (create) {
        created = _mkdirAt(_directory.fd, native, 0x1c0) == 0;
        if (!created) {
          final error = errno.value;
          if (exclusive || !_isExists(error)) {
            throw _fileError('Cannot create build directory', childPath, error);
          }
        }
      }
      try {
        return _PosixSnapshotNode(
          _openDirectory(native, childPath, errno),
          created: created,
        );
      } catch (error) {
        if (created && exclusive) {
          // Exclusive creation is only used relative to a protected parent.
          try {
            _remove(name, directory: true);
          } catch (cleanupError) {
            throw StateError(
              'Could not open build snapshot: $error; $cleanupError',
            );
          }
        }
        rethrow;
      }
    } finally {
      _free(native);
    }
  }

  _PosixDirectory _openDirectory(
    Pointer<Uint8> native,
    String childPath,
    Pointer<Int32> errno,
  ) => _PosixDirectory._(
    _openDirectoryDescriptor(_directory.fd, native, errno, childPath),
    childPath,
  );

  static int _openDirectoryDescriptor(
    int directory,
    Pointer<Uint8> native,
    Pointer<Int32> errno,
    String parentPath, [
    String? component,
  ]) {
    final fd = _openDirectoryAt(directory, native);
    if (fd >= 0) return fd;
    final error = errno.value;
    final childPath = _posixDiagnosticPath(parentPath, component);
    if (_snapshotIsNonDirectory(error)) {
      throw StateError(
        'Build directory is a link or has the wrong type: $childPath',
      );
    }
    throw _fileError('Cannot open build directory', childPath, error);
  }

  // The comparison needs a descriptor for this name only until both
  // identities have been checked. Neither identity is kept for later checks.
  @override
  bool ownsDirectory(String name, _SnapshotNode expected) {
    final int child;
    try {
      final native = _nativePath(name);
      try {
        final errno = _errnoLocation();
        child = _openDirectoryDescriptor(
          _directory.fd,
          native,
          errno,
          path,
          name,
        );
      } finally {
        _free(native);
      }
    } on FileSystemException catch (error) {
      if (_isMissing(error.osError?.errorCode)) return false;
      rethrow;
    } on StateError {
      return false;
    }
    try {
      final stat = _PosixDirectory._statDescriptor(child, path, name);
      return (stat.device, stat.inode, 0) == expected.identity;
    } finally {
      _PosixDirectory._closeDescriptor(child, path, name);
    }
  }

  static int _openDirectoryAt(int directory, Pointer<Uint8> native) => _openAt(
    directory,
    native,
    _snapshotPosixCloexec | _snapshotPosixDirectory | _snapshotPosixNoFollow,
  );

  @override
  _PosixSnapshotFile? readFile(String name, {bool deletable = false}) =>
      _openFile(name, null, false);

  @override
  _PosixSnapshotFile createFile(String name, int? mode) =>
      _openFile(name, mode, true)!;

  _PosixSnapshotFile? _openFile(String name, int? mode, bool create) {
    final childPath = '$path/$name';
    final native = _nativePath(name);
    try {
      final errno = _errnoLocation();
      final flags =
          _snapshotPosixCloexec |
          _snapshotPosixNoFollow |
          _snapshotPosixNonblocking;
      final fd = create
          ? _snapshotOpenCreate(
              _directory.fd,
              native,
              flags | _snapshotPosixCreate | _snapshotPosixExclusive | 1,
              0x1b6,
            )
          : _openAt(_directory.fd, native, flags);
      if (fd < 0) {
        final error = errno.value;
        if (!create && _isMissing(error)) return null;
        if (error == _snapshotPosixSymlink) {
          throw StateError('Build output contains a symlink: $childPath');
        }
        throw _fileError('Cannot open build output', childPath, error);
      }
      final descriptor = _PosixDirectory._(fd, childPath);
      try {
        final stat = descriptor._stat();
        if ((stat.mode & 0xf000) != 0x8000) {
          throw StateError('Build output is not a regular file: $childPath');
        }
        if (mode != null && _snapshotChmod(fd, mode & 0x1ff) != 0) {
          throw _fileError(
            'Cannot set build output permissions',
            childPath,
            errno.value,
          );
        }
        return _PosixSnapshotFile(descriptor, stat);
      } catch (_) {
        try {
          descriptor.close();
        } finally {
          if (create) _remove(name, directory: false, missingOkay: true);
        }
        rethrow;
      }
    } finally {
      _free(native);
    }
  }

  @override
  void renameFile(_SnapshotFile file, String from, String to) =>
      _moveName(from, this, to, noReplace: true);

  @override
  void installFile(_SnapshotFile file, String source, String target) {
    _moveName(source, this, target, noReplace: false);
  }

  @override
  int? publishFile(String source, _OutputDirectory target, String name) {
    final file = readFile(source);
    if (file == null) return 2;
    try {
      return _movePosix(
        _directory.fd,
        source,
        (target as _PosixDirectory).fd,
        name,
      );
    } finally {
      file.close();
    }
  }

  @override
  void removeFile(String name) {
    final file = readFile(name);
    if (file == null) return;
    try {
      removeOwnedFile(file, name);
    } finally {
      file.close();
    }
  }

  @override
  void removeOwnedFile(_SnapshotFile file, String name) =>
      _remove(name, directory: false, missingOkay: true);

  @override
  _SnapshotEntryIdentity? entryIdentity(String name) {
    final arena = _NativeArena();
    try {
      final text = arena.path(name);
      final memory = arena.allocate(256);
      final errno = _errnoLocation();
      final noFollow = Platform.isMacOS ? 0x20 : 0x100;
      if (_fstatAt(_directory.fd, text, memory, noFollow) != 0) {
        final error = errno.value;
        if (_isMissing(error)) return null;
        throw _fileError('Cannot inspect build entry', '$path/$name', error);
      }
      final stat = _PosixDirectory._readStat(memory);
      final kind = stat.mode & 0xf000;
      if (kind != 0x4000 && kind != 0x8000) return null;
      return (id: (stat.device, stat.inode, 0), directory: kind == 0x4000);
    } finally {
      arena.close();
    }
  }

  @override
  void clear() => _clearOnDevice(_directory.fd, path, identity.$1);

  static void _clearOnDevice(int directory, String path, int device) {
    // Finish reading and close the stream before unlinking any of its entries.
    final names = _namesAt(
      directory,
      path,
      (data, end) => Uint8List(end)..setRange(0, end, data),
    );
    for (final name in names) {
      // POSIX names are byte sequences. Decode only the diagnostic label.
      final native = _allocate(name.length + 1);
      try {
        native.asTypedList(name.length).setAll(0, name);
        native[name.length] = 0;
        final label = _nativeSnapshotName(
          name,
          name.length,
          allowMalformed: true,
        );
        final errno = _errnoLocation();
        final child = _openDirectoryAt(directory, native);
        if (child < 0) {
          final error = errno.value;
          if (_isMissing(error)) continue;
          if (!_snapshotIsNonDirectory(error)) {
            throw _fileError(
              'Cannot open build directory',
              '$path/$label',
              error,
            );
          }
          // Remove the entry itself. In particular, never descend through links.
          _unlink(
            directory,
            path,
            native,
            label,
            directory: false,
            missingOkay: true,
          );
          continue;
        }
        try {
          final childPath = '$path/$label';
          if (_PosixDirectory._statDescriptor(child, childPath).device !=
              device) {
            throw StateError(
              'Build cleanup encountered a different volume: $childPath',
            );
          }
          _clearOnDevice(child, childPath, device);
          _unlink(
            directory,
            path,
            native,
            label,
            directory: true,
            missingOkay: true,
          );
        } finally {
          _PosixDirectory._closeDescriptor(child, path, label);
        }
      } finally {
        _free(native);
      }
    }
  }

  @override
  List<String> _names() => _namesAt(_directory.fd, path, (data, end) {
    final name = _nativeSnapshotName(data, end);
    validateSnapshotComponent(name, windows: false);
    return name;
  });

  static List<T> _namesAt<T>(
    int directory,
    String path,
    T Function(Uint8List, int) copy,
  ) {
    final name = _nativePath('.');
    final errno = _errnoLocation();
    final int readable;
    try {
      readable = _openDirectoryDescriptor(directory, name, errno, path);
    } finally {
      _free(name);
    }
    final stream = _snapshotOpenDirectoryStream(readable);
    if (stream == nullptr) {
      final error = errno.value;
      _PosixDirectory._closeDescriptor(readable, path);
      throw _fileError('Cannot enumerate build directory', path, error);
    }
    // fdopendir owns this descriptor from here on.
    try {
      final names = <T>[];
      while (true) {
        errno.value = 0;
        final entry = _snapshotReadDirectoryStream(stream);
        if (entry == nullptr) {
          if (errno.value != 0) {
            throw _fileError('Cannot read build directory', path, errno.value);
          }
          return names;
        }
        final recordSize = (entry + 16).cast<Uint16>().value;
        final nameOffset = Platform.isMacOS ? 21 : 19;
        if (recordSize <= nameOffset) {
          throw StateError('Invalid native build directory entry');
        }
        final data = (entry + nameOffset).asTypedList(recordSize - nameOffset);
        final end = data.indexOf(0);
        if (end <= 0) throw StateError('Invalid native build directory name');
        if (data[0] == 0x2e && (end == 1 || (end == 2 && data[1] == 0x2e))) {
          continue;
        }
        names.add(copy(data, end));
      }
    } finally {
      if (_snapshotCloseDirectoryStream(stream) != 0) {
        throw _fileError(
          'Cannot close build directory stream',
          path,
          errno.value,
        );
      }
    }
  }

  void _remove(
    String name, {
    required bool directory,
    bool missingOkay = false,
  }) {
    final native = _nativePath(name);
    try {
      _unlink(
        _directory.fd,
        path,
        native,
        name,
        directory: directory,
        missingOkay: missingOkay,
      );
    } finally {
      _free(native);
    }
  }

  static void _unlink(
    int parent,
    String path,
    Pointer<Uint8> native,
    String name, {
    required bool directory,
    required bool missingOkay,
  }) {
    final errno = _errnoLocation();
    final flags = directory ? (Platform.isMacOS ? 0x80 : 0x200) : 0;
    if (_snapshotUnlinkAt(parent, native, flags) != 0) {
      final error = errno.value;
      if (!missingOkay || !_isMissing(error)) {
        throw _fileError('Cannot remove build output', '$path/$name', error);
      }
    }
  }

  @override
  void removeRoot(_SnapshotNode parent, String name) =>
      (parent as _PosixSnapshotNode)._remove(name, directory: true);

  @override
  void moveDirectory(String from, _SnapshotNode parent, String to) =>
      _moveName(from, parent as _PosixSnapshotNode, to, noReplace: true);

  void _moveName(
    String from,
    _PosixSnapshotNode parent,
    String to, {
    required bool noReplace,
  }) {
    final arena = _NativeArena();
    try {
      final source = arena.path(from);
      final target = arena.path(to);
      final fromFd = _directory.fd;
      final toFd = parent._directory.fd;
      final errno = _errnoLocation();
      var result = -1;
      if (Platform.isMacOS) {
        // With no flags, renameatx_np has the same semantics as renameat.
        result = _darwinRenameAt(
          fromFd,
          source,
          toFd,
          target,
          noReplace ? _darwinExclusiveFlag : 0,
        );
      } else if (!noReplace) {
        result = _snapshotRenameAt(fromFd, source, toFd, target);
      } else {
        final rename = _renameNoReplace;
        if (rename == null)
          throw UnsupportedError('Safe snapshot retirement is unavailable');
        result = rename(fromFd, source, toFd, target, _renameNoReplaceFlag);
      }
      if (result != 0) {
        throw _fileError(
          'Cannot move build output',
          '$path/$from to ${parent.path}/$to',
          errno.value,
        );
      }
    } finally {
      arena.close();
    }
  }

  @override
  void close() => _directory.close();
}

String _nativeSnapshotName(
  List<int> data,
  int end, {
  bool allowMalformed = false,
}) {
  var start = 0;
  while (start + 3 <= end &&
      data[start] == 0xef &&
      data[start + 1] == 0xbb &&
      data[start + 2] == 0xbf) {
    start += 3;
  }
  // A Unix dirent contains a literal name, not a UTF-8 stream signature.
  final decoder = allowMalformed
      ? const Utf8Decoder(allowMalformed: true)
      : utf8.decoder;
  final tail = decoder.convert(data, start, end);
  return start == 0 ? tail : '${'\uFEFF' * (start ~/ 3)}$tail';
}

enum DarwinSnapshotACLTag { allow, deny, unknown }

DarwinSnapshotACLTag classifyDarwinSnapshotACLTag(int tag) => switch (tag) {
  1 => DarwinSnapshotACLTag.allow, // ACL_EXTENDED_ALLOW
  2 => DarwinSnapshotACLTag.deny, // ACL_EXTENDED_DENY
  _ => DarwinSnapshotACLTag.unknown,
};

bool? decodeDarwinSnapshotACLFlag(int result) => switch (result) {
  0 => false,
  1 => true,
  _ => null,
};

enum DarwinSnapshotACLGrant { allow, deny, requireNoInheritance }

DarwinSnapshotACLGrant classifyDarwinSnapshotACLGrant(
  int permissions, {
  required bool private,
}) {
  // Basic stat metadata is already exposed by BSD directory lookup.
  const readAttributes = 1 << 7;
  if ((permissions & ~readAttributes) == 0) {
    return DarwinSnapshotACLGrant.allow;
  }
  // LIST_DIRECTORY, SEARCH, READ_EXTATTRIBUTES, READ_SECURITY, SYNCHRONIZE.
  const readOnly =
      readAttributes | (1 << 1) | (1 << 3) | (1 << 9) | (1 << 11) | (1 << 20);
  if (private || (permissions & ~readOnly) != 0) {
    return DarwinSnapshotACLGrant.deny;
  }
  return DarwinSnapshotACLGrant.requireNoInheritance;
}

/// Accepts only the absence result from reading an ACL on a held Darwin fd.
void requireDarwinSnapshotACLAbsent(String path, int error) {
  const darwinNoEntry = 2; // ENOENT
  if (error == darwinNoEntry) return;
  throw _fileError('Cannot inspect build directory ACL', path, error);
}

class _PosixSnapshotFile extends _SnapshotFile {
  final _PosixDirectory _file;
  final ({int device, int inode, int mode, int owner}) _stat;

  @override
  int get mode => _stat.mode;
  _PosixSnapshotFile(this._file, this._stat);

  @override
  _SnapshotID get identity => (_stat.device, _stat.inode, 0);

  @override
  int read(Pointer<Uint8> buffer, int size) =>
      _transfer(_snapshotRead, buffer, size);

  @override
  int write(Pointer<Uint8> buffer, int size) =>
      _transfer(_snapshotWrite, buffer, size);

  int _transfer(
    _SnapshotPosixTransfer transfer,
    Pointer<Uint8> buffer,
    int size,
  ) {
    final errno = _errnoLocation();
    while (true) {
      final count = transfer(_file.fd, buffer, size);
      if (count >= 0) return count;
      final error = errno.value;
      if (error != 4)
        throw _fileError('Cannot transfer build output', _file.path, error);
    }
  }

  @override
  void flush() {
    final errno = _errnoLocation();
    if (_snapshotSync(_file.fd) != 0) {
      throw _fileError('Cannot flush build output', _file.path, errno.value);
    }
  }

  @override
  void close() => _file.close();
}

typedef _SnapshotPosixTransfer = int Function(int, Pointer<Uint8>, int);
late final _snapshotRead = _libc
    .lookupFunction<
      IntPtr Function(Int32, Pointer<Uint8>, IntPtr),
      _SnapshotPosixTransfer
    >('read');
late final _snapshotWrite = _libc
    .lookupFunction<
      IntPtr Function(Int32, Pointer<Uint8>, IntPtr),
      _SnapshotPosixTransfer
    >('write');
late final _snapshotSync = _libc
    .lookupFunction<Int32 Function(Int32), int Function(int)>('fsync');
late final _snapshotChmod = _libc
    .lookupFunction<Int32 Function(Int32, Uint32), int Function(int, int)>(
      'fchmod',
    );
late final _snapshotEffectiveUser = _libc
    .lookupFunction<Uint32 Function(), int Function()>('geteuid');
late final _snapshotOpenCreate = _libc
    .lookupFunction<
      Int32 Function(Int32, Pointer<Uint8>, Int32, VarArgs<(Uint32,)>),
      int Function(int, Pointer<Uint8>, int, int)
    >('openat');
late final _snapshotUnlinkAt = _libc
    .lookupFunction<
      Int32 Function(Int32, Pointer<Uint8>, Int32),
      int Function(int, Pointer<Uint8>, int)
    >('unlinkat');
late final _snapshotRenameAt = _libc
    .lookupFunction<
      Int32 Function(Int32, Pointer<Uint8>, Int32, Pointer<Uint8>),
      int Function(int, Pointer<Uint8>, int, Pointer<Uint8>)
    >('renameat');
late final _snapshotOpenDirectoryStream = _libc
    .lookupFunction<Pointer<Void> Function(Int32), Pointer<Void> Function(int)>(
      'fdopendir',
    );
late final _snapshotReadDirectoryStream = _libc
    .lookupFunction<
      Pointer<Uint8> Function(Pointer<Void>),
      Pointer<Uint8> Function(Pointer<Void>)
    >(
      Platform.isMacOS
          ? (_libc.providesSymbol('readdir\$INODE64')
                ? 'readdir\$INODE64'
                : 'readdir')
          : 'readdir64',
    );
late final _snapshotCloseDirectoryStream = _libc
    .lookupFunction<Int32 Function(Pointer<Void>), int Function(Pointer<Void>)>(
      'closedir',
    );

late final _snapshotStatFs = _libc
    .lookupFunction<
      Int32 Function(Int32, Pointer<Uint8>),
      int Function(int, Pointer<Uint8>)
    >(
      Platform.isMacOS && _libc.providesSymbol(r'fstatfs$INODE64')
          ? r'fstatfs$INODE64'
          : 'fstatfs',
    );
late final _snapshotGetACL = _libc
    .lookupFunction<
      Pointer<Void> Function(Int32, Int32),
      Pointer<Void> Function(int, int)
    >('acl_get_fd_np');
late final _snapshotFreeACL = _libc
    .lookupFunction<Int32 Function(Pointer<Void>), int Function(Pointer<Void>)>(
      'acl_free',
    );

late final _snapshotGetACLEntry = _libc
    .lookupFunction<
      Int32 Function(Pointer<Void>, Int32, Pointer<Pointer<Void>>),
      int Function(Pointer<Void>, int, Pointer<Pointer<Void>>)
    >('acl_get_entry');
late final _snapshotGetACLTag = _libc
    .lookupFunction<
      Int32 Function(Pointer<Void>, Pointer<Int32>),
      int Function(Pointer<Void>, Pointer<Int32>)
    >('acl_get_tag_type');
late final _snapshotGetACLPermissions = _libc
    .lookupFunction<
      Int32 Function(Pointer<Void>, Pointer<Uint64>),
      int Function(Pointer<Void>, Pointer<Uint64>)
    >('acl_get_permset_mask_np');
late final _snapshotGetACLFlags = _libc
    .lookupFunction<
      Int32 Function(Pointer<Void>, Pointer<Pointer<Void>>),
      int Function(Pointer<Void>, Pointer<Pointer<Void>>)
    >('acl_get_flagset_np');
late final _snapshotGetACLFlag = _libc
    .lookupFunction<
      Int32 Function(Pointer<Void>, Int32),
      int Function(Pointer<Void>, int)
    >('acl_get_flag_np');
