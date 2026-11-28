part of 'artifact_publish.dart';

(int, int, int)? _nextFileId;
int? _nextTransferError;

int _simulatedFileIdInfo(
  Pointer<Void> handle,
  int informationClass,
  Pointer<Void> output,
  int size,
) {
  if (handle != nullptr ||
      informationClass != _snapshotWindowsFileId ||
      output == nullptr ||
      size != 24) {
    throw StateError('Unexpected simulated FileIdInfo call');
  }
  final (volume, low, high) =
      _nextFileId ?? (throw StateError('Unexpected FileIdInfo query'));
  _nextFileId = null;
  final values = output.cast<Uint64>();
  values[0] = volume;
  values[1] = low;
  values[2] = high;
  return 1;
}

int _simulatedLastError() {
  final error =
      _nextTransferError ?? (throw StateError('Unexpected Win32 error lookup'));
  _nextTransferError = null;
  return error;
}

(int, int, int) probeSimulatedFileId((int, int, int) words, String path) {
  _nextFileId = words;
  try {
    final file = _WindowsDirectory._(nullptr, path);
    return _WindowsSnapshotNode._identityOf(file, 'file');
  } finally {
    _nextFileId = null;
  }
}

int _simulatedTransferFailure(
  Pointer<Void> handle,
  Pointer<Void> buffer,
  int size,
  Pointer<Uint32> transferred,
  Pointer<Void> overlapped,
) {
  if (handle != nullptr ||
      buffer != nullptr ||
      size != 0 ||
      transferred == nullptr ||
      overlapped != nullptr ||
      _nextTransferError == null) {
    throw StateError('Unexpected simulated Windows transfer');
  }
  return 0;
}

int probeSimulatedTransfer({
  required bool reading,
  required int nativeError,
  required String path,
}) {
  _nextTransferError = nativeError;
  try {
    final file = _WindowsSnapshotFile(_WindowsDirectory._(nullptr, path));
    return file._transfer(
      _simulatedTransferFailure,
      nullptr,
      0,
      reading: reading,
    );
  } finally {
    _nextTransferError = null;
  }
}
