import 'dart:typed_data';

import 'package:test/test.dart';

import 'echo.dart';

void main() {
  test(
    'reject truncated and corrupted results instead of reporting throughput',
    () {
      final expected = Uint8List.fromList([7, 38, 69]);
      verifyPayload(Uint8List.fromList([7, 38, 69]), expected);
      expect(
        () => verifyPayload(Uint8List.fromList([7, 38]), expected),
        throwsStateError,
      );
      expect(
        () => verifyPayload(Uint8List.fromList([7, 38, 70]), expected),
        throwsStateError,
      );
    },
  );
}
