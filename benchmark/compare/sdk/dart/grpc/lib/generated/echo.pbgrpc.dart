// This is a generated file - do not edit.
//
// Generated from echo.proto.

// @dart = 3.3

// ignore_for_file: annotate_overrides, camel_case_types, comment_references
// ignore_for_file: constant_identifier_names
// ignore_for_file: curly_braces_in_flow_control_structures
// ignore_for_file: deprecated_member_use_from_same_package, library_prefixes
// ignore_for_file: non_constant_identifier_names, prefer_relative_imports

import 'dart:async' as $async;
import 'dart:core' as $core;

import 'package:grpc/service_api.dart' as $grpc;
import 'package:protobuf/protobuf.dart' as $pb;
import 'package:protobuf/well_known_types/google/protobuf/wrappers.pb.dart'
    as $0;

export 'echo.pb.dart';

/// The same unary contract as the benchmark's registered Go service.
@$pb.GrpcServiceName('benchmark.Echo')
class EchoClient extends $grpc.Client {
  /// The hostname for this service.
  static const $core.String defaultHost = '';

  /// OAuth scopes needed for the client.
  static const $core.List<$core.String> oauthScopes = [
    '',
  ];

  EchoClient(super.channel, {super.options, super.interceptors});

  $grpc.ResponseFuture<$0.BytesValue> call(
    $0.BytesValue request, {
    $grpc.CallOptions? options,
  }) {
    return $createUnaryCall(_$call, request, options: options);
  }

  // method descriptors

  static final _$call = $grpc.ClientMethod<$0.BytesValue, $0.BytesValue>(
      '/benchmark.Echo/Call',
      ($0.BytesValue value) => value.writeToBuffer(),
      $0.BytesValue.fromBuffer);
}

@$pb.GrpcServiceName('benchmark.Echo')
abstract class EchoServiceBase extends $grpc.Service {
  $core.String get $name => 'benchmark.Echo';

  EchoServiceBase() {
    $addMethod($grpc.ServiceMethod<$0.BytesValue, $0.BytesValue>(
        'Call',
        call_Pre,
        false,
        false,
        ($core.List<$core.int> value) => $0.BytesValue.fromBuffer(value),
        ($0.BytesValue value) => value.writeToBuffer()));
  }

  $async.Future<$0.BytesValue> call_Pre(
      $grpc.ServiceCall $call, $async.Future<$0.BytesValue> $request) async {
    return call($call, await $request);
  }

  $async.Future<$0.BytesValue> call(
      $grpc.ServiceCall call, $0.BytesValue request);
}
