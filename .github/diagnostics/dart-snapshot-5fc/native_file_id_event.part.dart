part of 'artifact_publish.dart';

late final _createFileIdTestEvent = _kernel
    .lookupFunction<
      Pointer<Void> Function(Pointer<Void>, Int32, Int32, Pointer<Uint16>),
      Pointer<Void> Function(Pointer<Void>, int, int, Pointer<Uint16>)
    >('CreateEventW');

({int nativeError, FileSystemException reported}) probeOwnedFileIdEvent(
  String label,
) {
  final lastError = _windowsLastError;
  final handle = _createFileIdTestEvent(nullptr, 0, 0, nullptr);
  if (handle == nullptr) {
    throw _fileError('Cannot create test event', label, lastError());
  }
  try {
    final buffer = _allocate(24);
    try {
      final queried = _getFileInformation(
        handle,
        _snapshotWindowsFileId,
        buffer.cast(),
        24,
      );
      final nativeError = lastError();
      if (queried != 0 || nativeError == 0) {
        throw StateError('FileIdInfo did not return a native failure');
      }
      final entry = _WindowsDirectory._(handle, label);
      try {
        _WindowsSnapshotNode._identityOf(entry, 'file');
      } on FileSystemException catch (error) {
        return (nativeError: nativeError, reported: error);
      }
      throw StateError('FileIdInfo failure did not propagate');
    } finally {
      _free(buffer);
    }
  } finally {
    _closeWindows(handle, label);
  }
}
