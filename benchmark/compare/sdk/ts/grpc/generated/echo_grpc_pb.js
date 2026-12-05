// GENERATED CODE -- DO NOT EDIT!

'use strict';
var grpc = require('@grpc/grpc-js');
var google_protobuf_wrappers_pb = require('google-protobuf/google/protobuf/wrappers_pb.js');

function serialize_google_protobuf_BytesValue(arg) {
  if (!(arg instanceof google_protobuf_wrappers_pb.BytesValue)) {
    throw new Error('Expected argument of type google.protobuf.BytesValue');
  }
  return Buffer.from(arg.serializeBinary());
}

function deserialize_google_protobuf_BytesValue(buffer_arg) {
  return google_protobuf_wrappers_pb.BytesValue.deserializeBinary(new Uint8Array(buffer_arg));
}


// The same unary contract as the benchmark's registered Go service.
var EchoService = exports.EchoService = {
  call: {
    path: '/benchmark.Echo/Call',
    requestStream: false,
    responseStream: false,
    requestType: google_protobuf_wrappers_pb.BytesValue,
    responseType: google_protobuf_wrappers_pb.BytesValue,
    requestSerialize: serialize_google_protobuf_BytesValue,
    requestDeserialize: deserialize_google_protobuf_BytesValue,
    responseSerialize: serialize_google_protobuf_BytesValue,
    responseDeserialize: deserialize_google_protobuf_BytesValue,
  },
};

exports.EchoClient = grpc.makeGenericClientConstructor(EchoService, 'Echo');
