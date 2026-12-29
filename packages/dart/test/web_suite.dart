@TestOn('node')
library;

import 'package:test/test.dart';

import 'codec_test.dart' as codec;
import 'codec_metadata_test.dart' as codec_metadata;
import 'codec_text_test.dart' as codec_text;
import 'error_response_test.dart' as error_response;
import 'http_protocol_test.dart' as http_protocol;
import 'int64_test.dart' as int64;
import 'int64_codec_test.dart' as int64_codec;
import 'int64_json_test.dart' as int64_json;
import 'json_parameters_test.dart' as json_parameters;
import 'socket_web_test.dart' as socket_web;
import 'uint64_test.dart' as uint64;
import 'unicode_test.dart' as unicode;

// Each imported main registers tests in its group. Put test options on a
// group or test so they apply when the file runs directly or through this suite.
void main() {
  group('codec', codec.main);
  group('codec_metadata', codec_metadata.main);
  group('codec_text', codec_text.main);
  group('error_response', error_response.main);
  group('http_protocol', http_protocol.main);
  group('int64', int64.main);
  group('int64_codec', int64_codec.main);
  group('int64_json', int64_json.main);
  group('json_parameters', json_parameters.main);
  group('socket_web', socket_web.main);
  group('uint64', uint64.main);
  group('unicode', unicode.main);
}
