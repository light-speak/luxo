import 'dart:typed_data';

void validateSnapshotComponent(String name, {required bool windows}) {
  if (name.isEmpty ||
      name == '.' ||
      name == '..' ||
      name.contains('/') ||
      name.contains('\x00') ||
      (windows && (name.contains(':') || name.contains('\\')))) {
    throw ArgumentError('Invalid snapshot path component: $name');
  }
}

/// Bounded views of a FILE_FULL_DIR_INFORMATION buffer on a little-endian host.
/// The caller keeps the storage alive and can refill it between reads.
final class WindowsDirectoryPage {
  static const _nameOffset = 68;
  static const _nameLengthOffset = 60;
  static const _recordAlignment = 8;

  final ByteData _fields;
  final Uint16List _words;

  WindowsDirectoryPage(Uint8List storage)
    : _fields = ByteData.sublistView(storage),
      _words = Uint16List.view(
        storage.buffer,
        storage.offsetInBytes,
        storage.lengthInBytes ~/ Uint16List.bytesPerElement,
      );

  void appendNames(List<String> names, {int? bytesWritten}) {
    final pageLength = bytesWritten ?? _fields.lengthInBytes;
    if (pageLength < 0 || pageLength > _fields.lengthInBytes) {
      throw StateError('Invalid native directory byte count');
    }
    for (var offset = 0; ;) {
      final remaining = pageLength - offset;
      if (remaining < _nameOffset) {
        throw StateError('Invalid native directory entry');
      }
      final next = _fields.getUint32(offset, Endian.little);
      final length = _fields.getUint32(
        offset + _nameLengthOffset,
        Endian.little,
      );
      if (length == 0 || length.isOdd || length > remaining - _nameOffset) {
        throw StateError('Invalid native build directory name');
      }
      final start = (offset + _nameOffset) ~/ Uint16List.bytesPerElement;
      final name = String.fromCharCodes(
        _words,
        start,
        start + length ~/ Uint16List.bytesPerElement,
      );
      if (name != '.' && name != '..') {
        validateSnapshotComponent(name, windows: true);
        names.add(name);
      }
      if (next == 0) return;
      if (next < _nameOffset + length ||
          (next & (_recordAlignment - 1)) != 0 ||
          next > remaining) {
        throw StateError('Invalid native build directory offset');
      }
      offset += next;
    }
  }
}
