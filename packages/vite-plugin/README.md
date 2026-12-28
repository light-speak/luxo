# @luxojs/vite-plugin

> Compile-time field tracking + code generation for Luxo

编译期字段追踪 + 代码生成 — 自动注入 $select，零冗余数据传输

## Install / 安装

Run these commands in an existing Vite app. For new projects with pnpm 11, review the build scripts required by your Vite version. The [standalone example](https://github.com/light-speak/luxo/blob/v1.0.0-beta.3/.agents/skills/luxo/references/quick-start.md#authenticated-example) uses Vite 7.3.2 and permits only the esbuild 0.27.7 postinstall script.

在现有的 Vite 应用中执行以下命令。新项目使用 pnpm 11 时，请核对所选 Vite 版本需要的构建脚本。[独立示例](https://github.com/light-speak/luxo/blob/v1.0.0-beta.3/.agents/skills/luxo/references/quick-start.md#authenticated-example) 使用 Vite 7.3.2，仅允许 esbuild 0.27.7 运行安装脚本。

```bash
pnpm add --save-exact @luxojs/client@1.0.0-beta.3
pnpm add --save-exact -D @luxojs/vite-plugin@1.0.0-beta.3 typescript@7.0.2
```

Requires Node.js `^22.18.0 || >=24.11.0` and TypeScript `7.0.2`. The native
compiler verifies generated SDK method declarations before Babel traces fields;
unrelated methods with the same name are left unchanged. Its semantic API is
currently unstable, so this beta pins the validated compiler version. Compiler
sessions exist only during builds; generated requests add no identity checks.

要求 Node.js `^22.18.0 || >=24.11.0`、TypeScript `7.0.2`。构建期先由原生
编译器核验生成SDK的方法声明，再用Babel追踪字段；普通同名方法不改写。语义API
当前仍属unstable导出，因此本beta绑定已验证的编译器版本。会话只在构建期存在，
生成请求不增加身份判断；Node.js门槛不等同于浏览器门槛。

## Vite Config / 配置

```ts
import { defineConfig } from 'vite'
import { luxo } from '@luxojs/vite-plugin'

export default defineConfig({
  plugins: [luxo({ schema: './luxo.schema.json' })],
})
```

Export `luxo.schema.json` from the Luxo project first. Both `schema` and `outDir`
(default `src/luxo`) resolve relative to Vite's `root`, not the shell's working
directory. For remote generation, set `endpoint` to the full `/luvia` URL,
such as `http://localhost:8080/luvia`, and set a nonempty `INTROSPECTION_KEY`
on the server. Supply the same key as the build-time `introspectionKey`.
The generator sends it in `X-Introspection-Key`. If both sources are configured,
a local file is an explicit fallback and produces a warning when used. With no
usable schema, the build fails instead of silently skipping generation and
field selection.

Both sources decode UTF-8 strictly before parsing JSON or writing generated files.
One document-leading BOM is accepted; U+FEFF/U+FFFD inside values is preserved.
Malformed encoding, invalid JSON, or a root without `models`/`apis` object maps
stops generation; these envelope checks are not a complete Schema semantic validator.
Endpoint query parameters are preserved, and discovery sets `$schema` exactly once.
A failed rebuild clears the active Schema instead of transforming with stale field
selections. File errors include the path and original cause. This work runs only
during generation, not on the application's request path.

先从 Luxo 项目导出 `luxo.schema.json`。`schema` 和 `outDir`（默认 `src/luxo`）
均相对于 Vite 的 `root`。也可配置 `endpoint`、`introspectionKey` 获取 Schema；
密钥只通过 `X-Introspection-Key` 请求头发送。两种来源同时配置时，本地文件是
显式备用来源，启用时会告警；没有可用 Schema 则构建失败，不静默跳过字段选择。

两种来源都先严格解码 UTF-8，再解析 JSON、写生成文件；接受一个文档前导 BOM，
保留值内的 U+FEFF/U+FFFD。坏编码、非法 JSON 或缺少 `models`/`apis` 对象映射
的顶层结构会阻断生成；这个边界检查不等于完整 Schema 语义校验。获取 Schema 时
保留 endpoint 原有查询参数，`$schema` 只设置一次。重建失败后清除活动 Schema，
不再用旧字段选择转换源码；文件错误保留路径与原始原因。以上只发生在生成期，
不进入应用请求热路径。

## Features / 功能

Each generated API uses a static encoder with typed parameters. When the plugin
injects a selection for a dynamic or spread argument, it can pass a parameter
view with getters. Custom transports must implement `GeneratedTransport.callGenerated`
and `subscribeGenerated`. Use the supplied encoder or read the named parameters
directly, since object spread and enumeration skip prototype getters.
Dynamic Schema-based calls have a separate entry point.

每个生成 API 使用静态编码器和类型化参数。插件为动态参数或展开参数补充字段选择时，
可以传入带 getter 的参数视图。手写 Transport 需实现 `GeneratedTransport.callGenerated`
和 `subscribeGenerated`，使用传入的编码器或按名称读取参数。展开和枚举对象会跳过
原型上的 getter。动态 Schema 调用有独立入口。

### Standalone SDK generation

For scripts that do not start Vite, use the same Schema loader and generator:

```js
import { generateSDK } from '@luxojs/vite-plugin'

await generateSDK({ schema: 'luxo.schema.json', outDir: 'sdk/src' }, import.meta.dirname)
```

The optional second argument is the project root (default: `process.cwd()`).
The function returns the loaded Schema and writes the five files listed under
[Code generation](#code-generation--代码生成). Keep those files together.
Errors reject the promise. No Vite server or API service is started.
This only generates the SDK: automatic `$select` injection still requires the
Vite plugin on application source. Other consumers must supply `$select` explicitly.

### Compile-time $select / 编译期字段选择

Save the example in `src/post.ts` with the default output directory.
It assumes `getPost` returns a non-null `Post`. Relations can be absent.

使用默认输出目录时，将示例放在 `src/post.ts`。这里 `getPost` 返回非空的 `Post`，
关联字段可能未加载。

```ts
// Source / 源代码
import { LuxoClient } from './luxo/client.js'

const client = LuxoClient.create('http://localhost:8080/luvia')
const post = await client.getPost({ id: 1n })
console.log(post.title)
console.log(post.user?.name)

// Compiled / 编译后（自动注入）
// Equivalent selection / 等效的字段选择
// await client.getPost({ id: 1n, $select: 'title,user{name}' })
```

### Nested field tracking / 嵌套字段追踪

```ts
post.comments?.forEach(c => {
  console.log(c.user?.avatar)  // → $select: "comments{user{avatar}}"
})
```

### Supported patterns / 支持的模式

- Direct: `user.name`
- Optional chain: `user?.name`
- Nested relations: `post.user?.name`
- Lambda params: `arr.forEach(item => item.field)`
- Variable alias: `const author = post.user; author.name`
- Paginated and list results: `page.items.map(user => user.name)`
- Stream callback payloads: `subscribeLiveUsers(params, user => user.name, observer)`
- Destructuring: `const { name, email } = await client.getUser({ id: 1n })`
- Spread tuples: `client.getUser(...args)` retain argument order, options and an explicit `$select`
- Parameter objects keep the original receiver for getters. An explicit selection wins. If a dynamic `$select` returns `undefined`, the plugin supplies the inferred selection without mutating the input.
- Type wrappers: `as`, `satisfies`, non-null assertions and parentheses preserve result and inline callback field tracking
- Source modules: `.ts`, `.tsx`, `.mts`, `.cts`; JSX is parsed only in `.tsx`
- Surrounding syntax: decorators, auto-accessors, const type parameters and resource declarations
- Conservative escape fallback: dynamic or externally consumed results receive an explicit safe projection
- Depth warning: nesting > 5 levels triggers compile-time warning

Unsupported or invalid source syntax reports its filename and stops the build;
it never silently disables analysis. These patterns do not imply whole-program
type analysis: escaping results use the explicit bounded projection described
below. Supply `$select` explicitly when a helper's field usage is not visible.

不支持或非法的源码语法会携带文件名报错并阻止构建。上述支持不等于全程序类型分析；
无法静态追踪的结果使用下述有界显式投影。辅助函数内的字段使用不可见时，请显式提供
`$select`。Luxo `Int`、`Duration` 参数使用 `bigint`，不要先转成 `Number`。
展开元组调用保留参数顺序、options、流回调和显式 `$select`；仅为首个参数补充自动选择，
不修改原元组或参数对象。不可见回调内的字段使用仍遵循有界显式投影规则。
传入参数对象时，getter 的 `this` 仍指向原对象。优先使用显式选择，动态参数的 `$select`
返回 `undefined` 时才补入推导结果。
订阅的 observer 不影响 onData 推断；内联回调的类型包裹同样保留字段选择。

### Code generation / 代码生成

Generates typed client from schema introspection:
- `types.ts` — Interfaces for all models, enums (union types), type declarations
- `schema.ts` — API schema for binary transport
- `requests.ts` — Request encoders for generated methods
- `queries.ts` — Typed filters and sorters for supported APIs
- `client.ts` — Typed methods with async/await

The generated `LuxoClient.create(url)` factory uses Binary for HTTP and WebSocket.
Pass `{ mode: 'json' }` to use JSON with a development gateway. Regenerate the
client to update its factory.

生成客户端的 `LuxoClient.create(url)` 默认使用 Binary，支持 HTTP 和 WebSocket。
要在开发环境使用 JSON，可传入 `{ mode: 'json' }`。重新生成客户端后工厂才会更新。

Calls without a manual `$select` expose the model's default projection:
persistent fields are required and unloaded relations remain optional. A manual
selection changes the return type to `Foo<true>`, preserving unselected,
selected-null, and selected-value as distinct states. Automatic selection is
also injected for generated stream subscriptions. If a result escapes static
analysis, the plugin emits a bounded explicit projection instead of relying on
implicit full-field behavior.

Generated Binary scalar and scalar-list responses check decoder errors and
trailing bytes before returning or calling a stream's `onData`. These checks
are emitted in the existing method/callback, without a runtime type-dispatch
layer or an additional decoding closure. Named enum returns remain enum types,
not selectable models. Regenerate clients to receive these fixes; upgrading the
runtime alone cannot replace previously generated method bodies.

生成的 Binary 标量及标量列表返回，在返回结果或调用流的 `onData` 前检查解码
错误和尾随字节。检查直接生成在原方法/回调内，不增加运行时类型分发或解码闭包。
命名枚举仍是枚举类型，不被当成可选字段的模型。需要重新生成客户端；仅更新 SDK
运行时不能替换已有的生成方法。

Generated JSON model/type lists require every element to contain at least one
known Schema field, including paginated `items`, nested lists and stream payloads.
Empty lists and selected nullable fields remain valid; unknown-only records,
non-object elements and sparse arrays are rejected before delivery. Generic
`JSON` values such as `{}` are not subject to model projection rules. Regenerate
clients to receive this validation; public API call signatures are unchanged.

生成的 JSON 模型/type 列表要求每条记录至少含一个 Schema 字段，覆盖分页 items、
嵌套列表和流。空列表、已选择的 null 字段仍合法；仅含未知字段、非对象或稀疏数组
会在交付前拒绝。通用 JSON 中的 `{}` 不受模型投影规则限制。客户端须重新生成，
公开 API 调用方式不变。

## Package verification / 包验证

`pnpm build` uses tsdown to bundle CJS/ESM JavaScript and the TypeScript 7 CLI to emit
declarations from implementation source. The package ships only `dist`, not a
second handwritten public declaration. `pnpm typecheck` checks source, tests
and build configuration with `skipLibCheck: false`. Node declarations are a
development-only dependency and do not enter the plugin's runtime bundle.

`pnpm build` 构建 CJS/ESM，并通过 TypeScript 7 CLI 从实现生成声明；发布包仅含
`dist`，不再维护重复的手写声明。`pnpm typecheck` 严格检查源码、测试与构建配置，
保留 `skipLibCheck: false`。Node 类型声明只用于开发检查，不进入插件运行代码。

`src/go-consumer.test.ts` compiles the shared `.luxo` interoperability fixture
into a real Go service, fetches live introspection and uses TS 7 to compile and
execute generated CJS/ESM clients. Both HTTP/WebSocket and JSON/Binary exercise
full-width Int/Duration, arrays, nullable/structured inputs, columnar results,
partial selection and native streams. Build `packages/client` first, then run
`pnpm exec vitest run src/go-consumer.test.ts` here. It also runs in `pnpm test`;
CI supplies the repository Go version and Node 26. Only one temporary loopback
service runs at a time and its generated files/server are cleaned afterward.
Pagination, multi-service routing, browsers and performance are separate gates.

`src/go-consumer.test.ts` 从共用 `.luxo` fixture 编译真实 Go 服务，读取在线
introspection，经 TS 7 编译并执行生成的 CJS/ESM 客户端。HTTP/WebSocket 与
JSON/Binary 均覆盖全宽 Int/Duration、数组、nullable/结构化输入、列式、部分选择
和 native 流。先构建 `packages/client`，再在本包运行上述命令；`pnpm test` 也会
执行，CI 配置仓库要求的 Go 和 Node 26。每次只启动一个临时回环服务，结束清理
服务及生成文件。分页、多服务、浏览器和性能仍需独立验收。

`src/int64-consumer.test.ts` additionally compiles and runs eleven scalar kinds,
single/list returns and stream callbacks as independent CJS/ESM consumers. The
malformed-payload cases use a controlled transport to verify truncation, invalid
UTF-8/Boolean/varint values and trailing bytes never reach user callbacks. They
do not substitute for live Go transport or device tests. Run the isolated native
completion-check benchmark with `LUXO_BENCH_SCALAR_COMPLETION=1 pnpm exec vitest run
src/int64-consumer.test.ts --disableConsoleIntercept`; it compares generated
callbacks with/without completion checks, not full network requests or the
separate cost of strict UTF-8 decoding.

该消费者测试另覆盖 11 类标量的单值、列表和流回调，实际通过 TS 7 编译并执行
CJS/ESM。坏消息用可控 transport 注入，验证截断、非法 UTF-8/Boolean/varint 和
尾随字节不会进入业务回调，不冒充真实 Go 或设备验收。上述原生基准仅对照生成
回调有无完成检查，不包含网络，也不抵扣严格 UTF-8 解码自身的成本。
