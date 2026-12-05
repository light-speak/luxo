import 'dart:async';
import 'dart:convert';
import 'dart:io';

Future<void> _expect(StreamIterator<String> lines, String expected) async {
  if (!await lines.moveNext().timeout(const Duration(seconds: 30)) ||
      lines.current != expected) {
    throw StateError('invalid benchmark phase response');
  }
}

// Control messages are outside the measured batch, not part of the SDK.
Future<T> measurePhase<T>(Future<T> Function() measure) async {
  final mode = Platform.environment['LUXO_BENCH_PHASE_CONTROL'];
  if (mode == null) return measure();
  if (mode != '1') throw StateError('invalid benchmark phase mode');
  final lines = StreamIterator(
    stdin.transform(utf8.decoder).transform(const LineSplitter()),
  );
  try {
    stdout.writeln('{"benchmark_phase":"ready"}');
    await stdout.flush();
    await _expect(lines, 'go');
    final result = await measure();
    stdout.writeln('{"benchmark_phase":"done"}');
    await stdout.flush();
    await _expect(lines, 'ack');
    return result;
  } finally {
    await lines.cancel();
  }
}

// Split whole seconds before scaling so long batches cannot overflow Int64.
int ticksToNanoseconds(int ticks, int frequency) {
  if (ticks < 0 || frequency <= 0 || frequency > 1000000000) {
    throw ArgumentError('invalid benchmark clock');
  }
  final seconds = ticks ~/ frequency;
  final fraction = (ticks % frequency) * 1000000000 ~/ frequency;
  if (seconds > (0x7fffffffffffffff - fraction) ~/ 1000000000) {
    throw ArgumentError('benchmark duration exceeds Int64 nanoseconds');
  }
  return seconds * 1000000000 + fraction;
}
