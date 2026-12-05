import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'measurement_phase.dart';

Future<void> main(List<String> args) async {
  if (args.contains('child')) {
    print(jsonEncode(await measurePhase(() async => {'verified_calls': 1})));
    return;
  }
  if (await measurePhase(() async => 7) != 7)
    throw StateError('result changed');
  for (final reply in ['go', 'wrong', 'eof']) {
    final child = await Process.start(
      Platform.resolvedExecutable,
      [Platform.script.toFilePath(), 'child'],
      environment: {'LUXO_BENCH_PHASE_CONTROL': '1'},
    );
    final lines = StreamIterator(
      child.stdout.transform(utf8.decoder).transform(const LineSplitter()),
    );
    final errors = child.stderr.drain<void>();
    try {
      if (!await lines.moveNext().timeout(const Duration(seconds: 5)) ||
          jsonDecode(lines.current)['benchmark_phase'] != 'ready') {
        throw StateError('missing ready');
      }
      if (reply == 'eof') {
        await child.stdin.close();
      } else {
        child.stdin.writeln(reply);
        await child.stdin.flush();
      }
      if (reply == 'go') {
        if (!await lines.moveNext() ||
            jsonDecode(lines.current)['benchmark_phase'] != 'done') {
          throw StateError('missing done');
        }
        child.stdin.writeln('ack');
        await child.stdin.flush();
        if (!await lines.moveNext() ||
            jsonDecode(lines.current)['verified_calls'] != 1) {
          throw StateError('missing result');
        }
        await child.stdin.close();
      }
      final status = await child.exitCode.timeout(const Duration(seconds: 5));
      if ((status == 0) != (reply == 'go'))
        throw StateError('unexpected status');
    } finally {
      child.kill();
      await lines.cancel();
      await errors;
    }
  }
  print('Dart phase success, invalid reply, and EOF verified');
}
