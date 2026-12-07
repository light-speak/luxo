# Generate and verify API clients

Use the `luxo.schema.json` emitted by the same CLI and sources as the server. Find the SDK version in the app's manifest and lockfile. Use SDK generation and examples from that release. Use a schema snapshot for reproducible builds. For server introspection, use the configured introspection credential on the build side.

## TypeScript

Use the documented Vite plugin in an existing React or Vue app, or call its public generator directly in a Node build script. Resolve the schema and output directory from the app or Vite root.

```js
import { generateSDK } from '@luxojs/vite-plugin'

await generateSDK({
  schema: 'luxo.schema.json',
  outDir: 'generated',
}, import.meta.dirname)
```

Generate and import the typed API from `generated/client.ts`. Use `LuxoClient.create(url)` with the full `/luvia` API URL. This factory defaults to Binary in versions that document that setting. If the app constructs transports directly, select the mode and register the matching schema as documented by that SDK.

Supply an explicit typed `$select` for structured responses when consuming standalone generated code. For example, `client.readTicket({ ticketId, $select: 'id,title' })` requests two fields. The Vite plugin can automatically infer selections for supported usage patterns. Treat Luxo `Int` and `Duration` as `bigint` and check support for `Bytes` in the target runtime.

A change in projection can change the response shape. Check actual property presence and query/cache keys when combining partial responses or caching results. After regenerating, type-check the consumer and compare both a narrow and wider request against the actual gateway. If the purpose is to verify SQL projection, inspect SQL in a disposable environment using sanitized local logs.

## Other SDKs

Use the matching version of the [Dart SDK](https://github.com/light-speak/luxo/tree/main/packages/dart), [Kotlin SDK](https://github.com/light-speak/luxo/tree/main/packages/kotlin), or [Swift SDK](https://github.com/light-speak/luxo-swift). For Swift, find the SDK revision from the corresponding Luxo release documentation. Start with a generated client and explicit field selection. Add build-time inference where the application's toolchain and usage are supported.

## Diagnose a failed call

- HTTP 415 `BinaryTransportRequired` means the gateway requires Binary. Check the client mode and gateway policy before changing handlers.
- HTTP 401 means authentication is required or rejected. Check the transport's token and the API's auth subject first, then distinguish handler authorization from token expiry.
- A request can return HTTP 200 and still omit a field. Check the schema snapshot, selection, and decoded response before editing the database query.
- For streams, check the generated subscription API and actual lifecycle in the SDK version. Verify normal completion, cancellation and disconnect behavior in the client's target environment.
