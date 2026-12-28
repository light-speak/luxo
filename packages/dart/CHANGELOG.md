## 1.0.0-beta.3

- Generate clients from the matching lock v3-based server schema.
- Preserve explicit model primary-key metadata for generated relationship selectors.
- Align generated request arguments for omission, explicit nulls, and defaults.

## 1.0.0-beta.2

- Drain outstanding WebSocket calls when a gateway retires a connection.
- Support opt-in subscription recovery from application checkpoints. Ordinary calls are never replayed.

## 1.0.0-beta.1

- Align the first beta with the Luxo core and companion SDKs.
- Preserve exact Int64/Duration, nanosecond DateTime, and raw generic JSON numbers.
- Enforce finite Float, valid Unicode, explicit selection, and checked schema IDs.
- Add explicit unknown enum values and isolate stream decode failures and terminals.
- Require Dart 3.13+, including validated Native, JavaScript, and Wasm paths.

## 0.1.2

- Complete README with Luxo origin story, architecture diagram, comparison table
- Chinese documentation links

## 0.1.1

- Improved README with full documentation
- Updated package description

## 0.1.0

- Initial release
- HTTP + WebSocket transport with JSON and binary modes
- Binary codec (varint, svarint, fixed64, string, bool, bytes)
- Compile-time field tracking via `package:analyzer`
- Typed client code generation from schema introspection
- 401 auto-refresh with token callback
- WebSocket auto-reconnect with exponential backoff
- Request timeout support
