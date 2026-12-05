import 'measurement_phase.dart';

import 'dart:typed_data';

import 'package:grpc/grpc.dart';

import 'generated/echo.pbgrpc.dart';

import 'package:protobuf/well_known_types/google/protobuf/wrappers.pb.dart';

ClientChannel openChannel(Uri endpoint, List<int> certificate) {
  if (endpoint.scheme != 'https' ||
      endpoint.host.isEmpty ||
      endpoint.userInfo.isNotEmpty) {
    throw ArgumentError('verified HTTPS endpoint required');
  }
  return ClientChannel(
    endpoint.host,
    port: endpoint.port,
    options: ChannelOptions(
      credentials: ChannelCredentials.secure(certificates: certificate),
    ),
  );
}

Future<Map<String, Object>> runBatch(
  EchoClient client,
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
        final response = await client.call(
          BytesValue(value: payload),
          options: CallOptions(timeout: const Duration(seconds: 30)),
        );
        call.stop();
        verifyPayload(response.value, payload);
        if (measured)
          latencies[worker * calls + i] = ticksToNanoseconds(
            call.elapsedTicks,
            call.frequency,
          );
      }
    }),
  );
  batch.stop();
  return {
    'measurement_started_unix_ms': startedUnixMs,
    'measurement_finished_unix_ms': DateTime.now().millisecondsSinceEpoch,
    'elapsed_ns': ticksToNanoseconds(batch.elapsedTicks, batch.frequency),
    'latencies_ns': latencies,
    'verified_calls': concurrency * calls,
    'failed_calls': 0,
  };
}

void verifyPayload(List<int> actual, Uint8List expected) {
  if (actual.length != expected.length)
    throw StateError('response length mismatch');
  for (var i = 0; i < actual.length; i++) {
    if (actual[i] != expected[i]) throw StateError('response mismatch at $i');
  }
}
