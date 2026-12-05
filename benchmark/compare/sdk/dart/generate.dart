import 'dart:io';

import 'package:luxo_client/src/codegen.dart';

// Serve the exact benchmark schema to the public generator without modifying
// the measured server or exposing introspection on its production route.
Future<void> main(List<String> args) async {
  if (args.length != 2) {
    throw ArgumentError('Usage: generate.dart schema.json output-directory');
  }
  final bytes = await File(args[0]).readAsBytes();
  final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
  final serving = server.forEach((request) {
    if (request.method != 'GET' ||
        !request.uri.queryParameters.containsKey(r'$schema') ||
        request.headers.value('X-Introspection-Key') != 'benchmark') {
      request.response.statusCode = HttpStatus.forbidden;
    } else {
      request.response.headers.contentType = ContentType.json;
      request.response.add(bytes);
    }
    request.response.close();
  });
  try {
    await generate(
      endpoint: 'http://127.0.0.1:${server.port}/luvia',
      key: 'benchmark',
      outDir: args[1],
    );
  } finally {
    await server.close(force: true);
    await serving;
  }
}
