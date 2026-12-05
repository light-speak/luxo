import 'measurement_phase.dart';

void main() {
  for (final frequency in [1, 1000000, 1000000000]) {
    for (final seconds in [0, 1, 9, 10, 120, 600]) {
      final ticks = seconds * frequency + frequency ~/ 3;
      final expected =
          (BigInt.from(ticks) *
                  BigInt.from(1000000000) ~/
                  BigInt.from(frequency))
              .toInt();
      if (ticksToNanoseconds(ticks, frequency) != expected) {
        throw StateError('incorrect conversion: $ticks / $frequency');
      }
    }
  }
  for (final input in [
    (-1, 1),
    (1, 0),
    (1, 1000000001),
    (0x7fffffffffffffff, 1),
  ]) {
    try {
      ticksToNanoseconds(input.$1, input.$2);
      throw StateError('invalid clock accepted');
    } on ArgumentError {
      // Invalid clock inputs must fail explicitly.
    }
  }
}
