import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'measurement_phase.dart';

import 'package:luxo_client/http2.dart';
import 'package:luxo_client/luxo_client.dart' as runtime;

import 'generated/client.dart';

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
  if (endpoint.scheme != 'https' ||
      size < 1 ||
      size > 1024 * 1024 ||
      concurrency < 1 ||
      concurrency > 16 ||
      calls < 1 ||
      warmup < 1) {
    throw ArgumentError(
      'HTTPS, 1..1MiB, 1..16 workers and positive counts required',
    );
  }
  final trust = SecurityContext(withTrustedRoots: false)
    ..setTrustedCertificates(args[1]);
  final transport = runtime.HttpTransport(
    args[0],
    client: LuxoHttp2Client(endpoint, securityContext: trust),
    options: const runtime.TransportOptions(mode: runtime.TransportMode.binary),
  );
  final client = LuxoClient(transport);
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
        'implementation': 'luxo',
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
    client.close();
  }
}

Future<Map<String, Object>> runBatch(
  LuxoClient client,
  Uint8List payload,
  int concurrency,
  int calls,
  bool measured,
) async {
  final latencies = List<int>.filled(measured ? concurrency * calls : 0, 0);
  final startedUnixMs = DateTime.now().millisecondsSinceEpoch;
  final batch = Stopwatch()..start();
  await Future.wait(
    List.generate(concurrency, (worker) async {
      for (var i = 0; i < calls; i++) {
        final call = Stopwatch()..start();
        final result = await client.echo(data: payload);
        call.stop();
        verifyPayload(result, payload);
        if (measured) {
          latencies[worker * calls + i] = ticksToNanoseconds(
            call.elapsedTicks,
            call.frequency,
          );
        }
      }
    }),
  );
  batch.stop();
  final finishedUnixMs = DateTime.now().millisecondsSinceEpoch;
  return {
    'measurement_started_unix_ms': startedUnixMs,
    'measurement_finished_unix_ms': finishedUnixMs,
    'elapsed_ns': ticksToNanoseconds(batch.elapsedTicks, batch.frequency),
    'latencies_ns': latencies,
    'verified_calls': concurrency * calls,
    'failed_calls': 0,
  };
}

void verifyPayload(Uint8List actual, Uint8List expected) {
  if (actual.length != expected.length)
    throw StateError('response length mismatch');
  for (var i = 0; i < actual.length; i++) {
    if (actual[i] != expected[i]) throw StateError('response mismatch at $i');
  }
}
