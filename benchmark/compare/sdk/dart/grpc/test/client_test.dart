import 'dart:io';
import 'dart:typed_data';

import 'package:grpc/grpc.dart';
import 'package:test/test.dart';

import '../lib/client.dart';
import '../lib/generated/echo.pbgrpc.dart';

import 'package:protobuf/well_known_types/google/protobuf/wrappers.pb.dart';

class EchoService extends EchoServiceBase {
  bool corrupt = false;
  Duration? observedTimeout;

  @override
  Future<BytesValue> call(ServiceCall call, BytesValue request) async {
    observedTimeout = call.deadline?.difference(DateTime.now());
    return BytesValue(value: corrupt ? [0] : request.value);
  }
}

void main() {
  test('reject insecure endpoints and damaged response content', () {
    expect(
      () => openChannel(Uri.parse('http://localhost:8080'), []),
      throwsArgumentError,
    );
    expect(
      () => openChannel(Uri.parse('https://user:secret@localhost'), []),
      throwsArgumentError,
    );
    expect(
      () => verifyPayload([7, 39], Uint8List.fromList([7, 38])),
      throwsStateError,
    );
  });
  test('real TLS call carries deadline and rejects damaged payload', () async {
    final directory = Platform.environment['TEST_TLS_DIR'];
    if (directory == null) throw StateError('TEST_TLS_DIR is required');
    final service = EchoService();
    final server = Server.create(services: [service]);
    await server.serve(
      address: InternetAddress.loopbackIPv4,
      port: 0,
      security: ServerTlsCredentials(
        certificate: File('$directory/server.crt').readAsBytesSync(),
        privateKey: File('$directory/server.key').readAsBytesSync(),
      ),
    );
    final channel = openChannel(
      Uri.parse('https://localhost:${server.port}'),
      File('$directory/server.crt').readAsBytesSync(),
    );
    try {
      final client = EchoClient(channel);
      final payload = Uint8List.fromList([7, 38, 69]);
      final result = await runBatch(client, payload, 2, 3, true);
      expect(result['verified_calls'], 6);
      expect(result['failed_calls'], 0);
      expect((result['latencies_ns'] as List<int>).length, 6);
      expect(service.observedTimeout, isNotNull);
      expect(service.observedTimeout!.inSeconds, inInclusiveRange(27, 30));
      service.corrupt = true;
      await expectLater(
        runBatch(client, payload, 1, 1, true),
        throwsStateError,
      );
    } finally {
      await channel.shutdown();
      await server.shutdown();
    }
  });
}
