import 'dart:io';

import 'package:test/test.dart';

import 'windows_abi_data/artifact_publish.dart';

void main() {
  test('simulated successful FileIdInfo rejects only an all-zero ID', () {
    const path = 'owned FileIdInfo data fixture';
    const serial = 0x0102030405060708;
    const zero = (serial, 0, 0);
    const lowOnly = (serial, 0x1122334455667788, 0);
    const highOnly = (serial, 0, 0x123456789abcdef0);

    expect(
      () => probeSimulatedFileId(zero, path),
      throwsA(
        isA<FileSystemException>()
            .having(
              (error) => error.message,
              'message',
              'Build file has no file ID',
            )
            .having((error) => error.path, 'path', path)
            .having((error) => error.osError, 'osError', isNull),
      ),
    );
    expect(probeSimulatedFileId(lowOnly, path), lowOnly);
    expect(probeSimulatedFileId(highOnly, path), highOnly);
  }, skip: !Platform.isWindows);

  test('simulated Windows transfer maps only read EOF to zero bytes', () {
    const path = 'owned Windows transfer result fixture';
    expect(
      probeSimulatedTransfer(reading: true, nativeError: 38, path: path),
      0,
    );
    for (final (reading, code) in [(false, 38), (true, 5)]) {
      expect(
        () => probeSimulatedTransfer(
          reading: reading,
          nativeError: code,
          path: path,
        ),
        throwsA(
          isA<FileSystemException>()
              .having(
                (error) => error.message,
                'message',
                'Cannot transfer build output',
              )
              .having((error) => error.path, 'path', path)
              .having(
                (error) => error.osError?.errorCode,
                'osError code',
                code,
              ),
        ),
      );
    }
  }, skip: !Platform.isWindows);
}
