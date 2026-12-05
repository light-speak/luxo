import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import '../lib/measurement_phase.dart';

import '../lib/client.dart';
import '../lib/generated/echo.pbgrpc.dart';

Future<void> main(List<String> args) async {
  if (args.length != 6) {
    throw ArgumentError(
      'endpoint certificate size concurrency calls-per-worker warmup-per-worker',
    );
  }
  final endpoint = Uri.parse(args[0]);
  final size = int.parse(args[2]);
  final concurrency = int.parse(args[3]);
  final calls = int.parse(args[4]);
  final warmup = int.parse(args[5]);
  if (size < 1 ||
      size > 1024 * 1024 ||
      concurrency < 1 ||
      concurrency > 16 ||
      calls < 1 ||
      warmup < 1) {
    throw ArgumentError('1..1MiB, 1..16 workers and positive counts required');
  }
  final channel = openChannel(endpoint, File(args[1]).readAsBytesSync());
  final client = EchoClient(channel);
  final payload = Uint8List.fromList(
    List.generate(size, (i) => (i * 31 + 7) & 255),
  );
  try {
    await runBatch(client, payload, concurrency, warmup, false);
    final result = await measurePhase(
      () => runBatch(client, payload, concurrency, calls, true),
    );
    print(
      jsonEncode({
        'implementation': 'grpc',
        'platform': Platform.operatingSystem,
        'runtime': Platform.version,
        'workload': 'echo-bytes',
        'payload_bytes': size,
        'transport': 'h2-tls',
        'connection_mode': 'warm',
        'concurrency': concurrency,
        'warmup_calls': concurrency * warmup,
        ...result,
      }),
    );
  } finally {
    await channel.shutdown();
  }
}
