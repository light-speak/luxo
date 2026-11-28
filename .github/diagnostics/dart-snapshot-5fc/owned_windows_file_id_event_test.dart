import 'dart:io';

import 'package:test/test.dart';

import 'native_file_id_event/artifact_publish.dart';

void main() {
  test('FileIdInfo preserves the native error for an owned event', () {
    const label = 'owned unnamed file ID test event';
    final result = probeOwnedFileIdEvent(label);
    expect(result.nativeError, isPositive);
    expect(result.reported.message, 'Cannot identify build file');
    expect(result.reported.path, label);
    expect(result.reported.osError?.errorCode, result.nativeError);
    print('Observed Win32 FileIdInfo error ${result.nativeError}');
  }, skip: !Platform.isWindows);
}
