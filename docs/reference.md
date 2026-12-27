# Luxo reference

[Project overview](../README.md) · [简体中文](reference.zh.md)

This guide follows `main`. For features available in [v1.0.0-beta.2](https://github.com/light-speak/luxo/releases/tag/v1.0.0-beta.2), see the [versioned reference](https://github.com/light-speak/luxo/blob/v1.0.0-beta.2/docs/reference.md).

## Why "Luxo"?

The name combines the Latin `lux` (light) with `origin`. One `.luxo` source defines the database model, services, and clients.

## What is Luxo?

Luxo is a **schema-first compiled backend language and platform**. It compiles `.luxo` into Go services, database access, migrations, typed SDK metadata, and deployment entry points. Luvia exposes the same schema over JSON and Luxo Binary through HTTP, WebSocket, and native RPC.

Luxo is designed to unify workloads commonly split across REST, GraphQL, gRPC, an ORM, and handwritten client glue. PostgreSQL is the implemented database backend today; MySQL, SQLite, and MongoDB remain roadmap targets.

Generated SQL identifiers are quoted by the selected dialect during generation, including migrations and rollback SQL. Schema field names and scan labels remain unchanged; generated Go field constants contain SQL tokens and can be passed directly to query builders. Custom Go `lux.Dialect` implementations must provide `QuoteIdentifier(name string) string`, `ValidateIdentifier(name string) error`, `GeneratedIdentifier(name string) string`, `UniqueConstraintName(table, column string) string`, and `RenameUnique(table, oldColumn, newColumn string) string`. Explicit low-level SQL expressions remain caller-owned; do not quote those expressions as identifiers. This changes generated Go SQL tokens, not SDK wire identifiers. `codegen.GenerateMigrationSQL` returns `(up, down string, err error)` and rejects invalid metadata before emitting SQL; callers must propagate that error. `codegen.Diff` also returns `([]DiffOp, error)`. Raw PostgreSQL table/column names must fit 63 bytes; generated index/unique names use a deterministic UTF-8-safe prefix and hash suffix when needed. Rename planning preserves field identities through chains, cycles, and reuse of a vacated name; unsupported table identity or primary-key/serial changes require an explicit migration.

PostgreSQL stores `Duration` as whole-microsecond `INTERVAL`. Writes that cannot be preserved exactly return `pg.ErrDurationPrecision` before statement execution, including optional/list parameters and SQL-rewriter output. Generated Create/Update and transactions propagate the error; JSON/Binary `Duration` still uses the full signed Int64 nanosecond range. This does not migrate existing columns or round values automatically.

```luxo
enum Role { USER ADMIN }

model User @crud {
  id:       Int @serial
  name:     String @filterable
  email:    String @unique
  password: String @hidden @hash
  role:     Role = Role.USER
  avatar:   String?
  posts:    [Post] @by(id -> authorId)
}

model Post {
  id:       Int @serial
  authorId: Int @index
  title:    String
}
```

One source definition drives the generated server, database layer, migrations, schema, and SDK contracts.

## Why Not...

Luxo provides field selection down to SQL, generated clients, typed error handling, and deployment entry points from the same schema. The [language examples](#the-language) explain these features. The [architecture](#architecture) describes the generated components.

## Benchmarks

The [benchmark report](benchmarks.md) contains Go RPC, PostgreSQL, SDK, and browser results with test conditions and reproduction steps.

## The Language

Luxo is a backend programming language, not only a schema DSL. Its scalar types are `Int`, `Float`, `String`, `Boolean`, `DateTime`, `Duration`, `UUID`, `Decimal`, `Bytes`, and `JSON`; generic runtime types include `Result<T>`, `Channel<T>`, `Page<T>`, and `Cursor<T>`. Luxo compiles to Go.

DateTime preserves nanoseconds in both JSON and Binary. JSON requires timezone-bearing RFC3339 with at most nine fractional digits and UTC years 0000–9999. Binary carries floor Unix seconds plus unsigned nanoseconds. Excess precision and out-of-range values are rejected. Regenerate services and SDKs together. Database precision and performance have separate acceptance tests.

Use `time.now()` or `now()` for the current time and `today()` for midnight UTC.
`time.parse(str, layout)` uses Go time layouts and returns a `DateTime`. Parsing
uses UTC when the text has no zone and preserves explicit numeric offsets on
local values. Go layout parsing truncates excess fractional digits to
nanoseconds. The JSON and Binary DateTime range still applies at the transport
boundary. A parse failure returns `BadRequest`. `time.since(t)` and
`time.until(t)` return signed `Duration` values in nanoseconds and reject
unrepresentable differences.

On a `DateTime`, `format(layout)` uses its current location. `add(duration)`
and `sub(duration)` shift the instant, and `before(other)` and `after(other)`
compare instants. The `year`, `month`, `day`, `hour`, `minute`, `second`, and
`unix` properties return `Int`. `unix` measures seconds since the Unix epoch.
Use `?.` to access a member of a nullable value.

If the authenticated model stores a non-null `expiresAt: DateTime`, an API can
require `@auth(permission: { time.now().before(my.expiresAt) })`. The built-ins
`now()` and `today()` also work in permission checks. A user-defined function
with the same name cannot stand in for a built-in. The permission is denied
at expiry, on an invalid claim or if a time operation fails.
For an optional stored `reviewedAt: DateTime?`, `@visible(my.reviewedAt == null)`
shows the field only for an explicit null. A missing or malformed claim hides it.
Both conditions skip reads on short-circuited branches.

An `Int` can express a duration in `days`, `hours`, `minutes`, `seconds` or
`milliseconds`. For example, `stamp.add(7.days)` adds exactly 168 hours.
`stamp.add(n.days)` takes the same units from an integer variable.
Compare two non-null `Duration` values in business code, for example
`time.until(deadline) > 0.seconds`. SQL duration columns support equality
filters but no range comparisons.

PostgreSQL stores `DateTime` in native `timestamptz` at microsecond precision. Sub-microsecond digits are truncated at this storage boundary; generated Create/CreateMany results and later API reads contain the actual stored value. JSON/Binary transport still preserves nanoseconds. See [PostgreSQL date/time types](https://www.postgresql.org/docs/16/datatype-datetime.html).

### Field constraints

Use `email: String @unique` to keep one column unique. To let an account join several teams but each team only once, put `@unique` on the model.

```luxo
model Membership @unique(fields: [accountId, teamId]) {
  id: Int @id @auto
  accountId: Int
  teamId: Int
}
```

List at least two distinct stored scalar or enum fields. Relations, computed fields, lists and `@encrypt` fields cannot participate. PostgreSQL creates a unique constraint with a backing index in declaration order. A column stored as PostgreSQL `POINT` cannot participate in a primary key, a unique constraint or a default B-tree index.

An ordinary `@index(fields: [accountId, teamId])` allows duplicates. Use required fields when every pair must be unique. PostgreSQL permits repeated combinations containing `NULL` by default. Soft-deleted rows still count.

Run `luxo migrate diff`, review the SQL, apply it with `luxo migrate up`, then run `luxo migrate verify`. Existing duplicate pairs block the migration and leave the data intact. Resolve the duplicates before retrying.

Use `@search` on a `String` or `String?` field for full-text search. A list of strings cannot use this index.

Use `@auto` on `Int`, `UUID` or `UUID?` without an explicit default. For a string with a default, omit `@auto` so generated writes can validate the default value.

`@auto` generates a value. Declare the primary key with `@id` or `@serial`, even on a field called `id`. A key is required for positional `find` and `load` calls, cross-module extensions, and instance `update`, `delete` and `save`. Without a key you can still use named filters, create records, and request `@crud(only: [list, create])`. Review existing data for duplicate or null values before adding a key.

Writes with a limit or a positive offset also require a primary key. The compiler rejects known cases. The database adapter checks the final window, including offsets computed at runtime. Across modules, use `load` for reads and call a service in the owning module to make changes.

Bare `@crud` generates `get`, `list`, `create`, `update`, `delete` and `deleteMany`. Choose either `only:` or `except:` with unquoted operation names. To disable both deletion routes use `@crud(except: [delete, deleteMany])`. Invalid, repeated or unknown names stop compilation.

Luxo checks the value produced by `@beforeSave` before hashing or encryption. For example, if the hook changes `10` to `11`, `@range(0, 10)` rejects the write. The same rule applies to generated CRUD, custom Luxo writes, typed Go builders, `save()` and `createMany()`. An invalid row prevents the batch from being sent. Omitted defaults are checked when applied. An omitted update field is left alone, and explicit `null` skips scalar checks on a nullable field.

`@visible`, `@transform`, and `@beforeSave` can call functions defined in the same module. These expressions and their helpers run without an application context. Database queries, native functions, transactions, `await`, and event publication are rejected.

A nonempty list returns `Forbidden` (HTTP 403) when `@visible` excludes every selected field.

- `score: Int? @range(0, 100)` accepts both endpoints. Supply two ordered positional literals. Equal bounds are valid. `Int` requires integers, `Float` also accepts fractions and rejects NaN. A database-generated integer cannot have `@range`.
- `@notBlank` rejects whitespace-only text. `@minLength` and `@maxLength` count UTF-8 bytes. `@pattern` uses Go regular expressions. `@email` only checks for the presence of `@` and `.`.

These checks run in generated writes. They do not add database constraints, validate arbitrary `type` inputs or cover handwritten SQL. On models with write checks, use typed Go setters such as `SetScore`. Recreate the builder after an invalid assignment. A later setter cannot clear the error.

Declare single-column `@index`, `@unique`, and `@brin` on the stored field in the model's owning module. Fields inherited by a model retain those declarations. An `extend` field projects the existing field and cannot declare these indexes or constraints.

Use `code: String @varchar(26)` for a bounded text column and `traceId: UUID` for a native UUID column. The compiler rejects `@length` and `@uuid` on stored fields.

### Model relations

Luxo infers relation keys from model names and primary keys. Use `@by(localField -> targetField)` to choose the fields explicitly. The left field belongs to the model that declares the relation. The right field belongs to the target model. Both keys must be stored scalar fields of the same type (`Int`, `String`, or `UUID`).

```luxo
model User @noTime {
  id: Int @id
  posts: [Post] @by(id -> authorId)
}

model Post @noTime {
  id: Int @id
  authorId: Int
  author: User @by(authorId -> id)
}
```

When migrating an older declaration, rewrite `@by(id, authorId)` as `@by(authorId -> id)`. For an old list mapping such as `@by(authorId)`, spell out the declaring model’s primary key as the local field, for example `@by(id -> authorId)`.

To expose teams through a membership table, declare `teams: [Team] @via(memberships.team)` on `Account`. The [complete example](../editors/vscode/examples/membership/origin/main/membership.luxo) defines both relations. `memberships` is a list on `Account` and `team` is a single relation on `Membership`. Both must be public direct relations in the same module.

`@via` adds a selectable field without adding a column. Selecting it follows both hops and consumes two levels of relation depth. Missing targets are skipped. The example enforces one row per pair through `@unique`. Without that constraint, repeated links produce repeated entries. The list has no guaranteed order. Use the membership relation when the caller also needs the role or other data on the link.

In the same module, `extend` can add a relation or repeat a field with its original type. For an existing or inherited relation, omit `@by` or repeat the exact pair explicitly declared by its owner. Declare `@via`, stored columns and the primary key on the model itself.

Across modules, the gateway joins rows by the owning model's declared primary key, even when another column is called `id`. The key must be public and unchanged. A hidden, masked or transformed key cannot identify a row across services.

### Null Safety

```luxo
val user = User.find(id: 1)                   // User (auto-throws NotFound)
val maybe = User.where(name == "Lin").first() // User? (nullable)
val name = maybe?.name                        // safe access
val sure = maybe ?: throw error.not_found
```

`value ?: fallback` evaluates the fallback only when `value` is null. The same
rule applies to `value ?: throw error.NotFound`; a non-null `Boolean?` value
passes the guard even when it is `false`.

Use an explicit `if` for Boolean conditions. Rewrite `blocked !: throw ...`
as `if blocked { throw ... }` and `allowed ?: throw ...` as
`if !allowed { throw ... }` when `allowed` has type `Boolean`.

Group the intended operands when combining `?:` with `&&`, `||`, equality, ordering,
membership (`in`), or type tests (`is`). For example, use `(maybeEnabled ?: false) && hasAccess` or
`maybeEnabled ?: (enabled && hasAccess)`. Arithmetic keeps its usual precedence,
so `maybeCount ?: base + 1` uses `base + 1` as the fallback.

`?.let` runs the block only for a present value. The block sees a non-null
`it`. For example, a missing or invalid number below gives 10. A valid zero
reaches `clampInt` and gives 1.

```luxo
fn readLimit(raw: String?): Int {
  val number = raw?.let { convert.tryInt(it) } ?: 10
  return math.clampInt(number, 1, 100)
}
```

`convert.tryInt` and `convert.tryFloat` return `null` on conversion failure.
`convert.toInt` and `convert.toFloat` propagate the error. Use positional
arguments for `math`, `convert`, `json.valid` and `json.rawMessage`.

### Pattern Matching — `when`

`when` replaces if/else for multi-branch logic:

```luxo
val level = when(score) {
  in 90..100 -> "A"
  in 80..89  -> "B"
  else       -> "C"
}

when(result) {
  is Ok  -> result.value
  is Err -> throw result.error
}
```

A finite subject can be covered by explicit arms. Match both `true` and `false`
for `Boolean`, every enum constant for an enum, and every variant for a sealed
type. Cover `null` as well for a nullable subject. Dynamic patterns are
evaluated at runtime. Use `else` for the remaining cases, including open types
and `when` without a subject.

Conditions run in order until one matches. Put `else` last. The compiler
rejects repeated literal cases, including different spellings of the same
number. Parenthesized conditions and negative literals may start a new arm
on the next line after a bare value.

### Result Type + `?` Operator

Errors propagate with `?` — no try/catch, no async/await infection.

```luxo
fn loadUser(id: Int): Result<User> @native

api getUser(id: Int): User {
  loadUser(id)?                      // value → unwrap, error → propagate
}
```

`Result<T>` is the ABI for Go-backed native functions. Public APIs declare their payload type (`User` above); transport errors use the shared structured error envelope.

### Compiled Functions and Native Boundaries

The compiler rejects `middleware` declarations, including `middleware ... @native`.
Earlier previews accepted them without running the body. Put access checks on
the API with `@auth`. For other shared logic, call a function explicitly.

Ordinary functions are compiled into direct module-local Go methods. They can call other compiled functions or cross into a Go implementation through `@native`; neither path uses reflection or runtime name lookup.

```luxo
fn normalizeScore(score: Int, ceiling: Int = 100): Int {
  when(score) {
    in 0..ceiling -> score
    else -> ceiling
  }
}

fn verifyRelease(projectId: Int): Result<Boolean> @native
fn recordRelease(projectId: Int) @native

api releaseReady(projectId: Int, score: Int): Boolean {
  val normalized = normalizeScore(ceiling: 100, score: score)
  recordRelease(projectId)             // Go error is propagated automatically
  verifyRelease(projectId)? && normalized >= 80
}
```

Named arguments are matched to declarations at compile time. Defaults must be type-safe compile-time constants, and invalid names, duplicates, missing required values, or type mismatches stop generation during semantic analysis.
Value-returning native functions use `Result<T>` and explicit `?`; native functions without a value lower to Go `error` and propagate failures automatically.
Put `...values: T` last, without a default. Each argument has type `T` and the function body sees `values` as `[T]`. Use a non-null, non-list element type. Compiled and `@native` functions use the same Go variadic signature. Public APIs and `@service` functions take an explicit `[T]` to give the list a single parameter ID.

### Concurrency — No async/await Infection

Give each result of `await` its own name. If several names bind a single result, the compiler warns that the expression runs only once. Declarations inside the block do not add results.

```luxo
// Everything looks synchronous — Go runtime handles scheduling
val user = fetchUser(1)              // no await needed

// Concurrent execution — only when you want it
val (user, posts) = await {
  fetchUser(1)                       // run simultaneously
  fetchPosts(1)                      // run simultaneously
}

// Fire and forget
async {
  sendEmail(user.email, "Welcome!")
}

// Channels — compiles to Go channels
val ch = Channel<Int>(10)
ch <- 42                             // send
val value = <-ch                     // receive
```

### Transactions

`transaction { ... }` can run as a statement. When used as a value, end the block with an expression or `return expression`. Both yield a result to the caller after commit or, for a nested transaction, after the savepoint is released. An early `return` inside a value-producing transaction is a compile error. If the block or commit fails, the caller receives the error and no result.

Build a query inside the transaction that executes it. Pass values such as
`id` into the block, then call `Item.where(id: id)` there. A query builder
keeps its database connection context, so it cannot cross into a nested
transaction or an `async` block. Finish the query before returning a value
or using `yield`. Chain builder methods with `.`. Use `?.` on a nullable
result, as in `Item.where(id: id).first()?.id`.

### yield — For Loops as Expressions

```luxo
val found = for item in items {
  if item.special { yield item }     // exit loop with value
}
// found: Item? — yield's value, or null if not found
```

### Variables — `val` + `var`

```luxo
val name = "immutable"               // immutable (global + local)
var count = 0                        // mutable (local only)
count += 1
```

### Collection Operations

```luxo
val total = items.sumOf { it.price * it.quantity }
val active = users.filter { it.status == "active" }
val names = users.map { it.name }.joinToString(", ")
val vip = users.any { it.role == Role.VIP }
```

### Batch creation

```luxo
model Tag @noTime {
  id: Int @id @auto @serial
  name: String @unique
}

api addTags(records: [Tag]): [Tag] {
  return Tag.createMany(records)
}
```

Pass one list of model values. An empty list issues no SQL. The generated service prepares every row and the PostgreSQL adapter checks bind values such as duration precision and decimal range before the first write. A null row, failed preparation or bind validation, or a database constraint violation fails the entire batch.

On a PostgreSQL extended-protocol connection, Luxo uses one multi-row `INSERT` for up to 65,535 bound parameters. Larger batches use multiple statements in one transaction, or one savepoint inside an existing transaction. With 16 bound values per row, 4,096 rows split into 4,095 and 1. A failure in the last row rolls back the inserted rows from both statements. Statement-level triggers and immediate constraints apply to each statement. Sequence values allocated during an insert can still be consumed after rollback. Simple-protocol connections execute one multi-row `INSERT`.

An omitted field uses its declared default at insertion. An explicit `0`, `false`, empty string or permitted `null` keeps its value. Missing required fields fail the batch before the insert. The service supplies generated IDs and internal defaults. Supply required hidden fields in server code. When constructing a Go struct directly in native code, set every writable field because its zero values count as explicit.

### API Definition — Three Levels

Declare cache behavior explicitly in the project's `luxo.cache.json`:

```json
{"version":1,"policies":{"userPreview":{"mode":"ttl","ttl":"1m","scope":"private"}}}
```

Beta supports explicit TTL response caching, not automatic write invalidation.
TTL starts when an entry is filled; it does not bound the age of the underlying database snapshot.
Use uncached queries for decisions that require fresh data. Identity isolation is preserved;
an explicit backend, deployment namespace and bounded origin concurrency are required at startup.
The `invalidation` mode is rejected rather than silently converted to TTL.
The legacy `cache.BuildKey`, `BuildKeyRaw`, and `InvalidatePrefix` helpers have been removed.
Generated responses use the configured response-cache policy and its scoped key path;
custom application caches must define their own keys through the `cache.Cache` backend interface.

For this example, set `LUXO_CACHE_BACKEND=memory` before generation and put
the following declarations in `origin/main.luxo`. The `@withAuth` model
provides `user.createToken`. Before starting the service, configure
`JWT_SECRET` and the [cache environment](../pkg/lux/api/response_cache_env.go),
then register the Go implementation for `oauthLogin`.

```luxo
model User @withAuth(stores: [id]) {
  id: Int @id @auto
  name: String
  email: String @unique @hidden
  password: String @hidden @hash
}

type RegisterInput {
  name: String
  email: String
  password: String
}

type AuthResult {
  token: String
  user: User
}

error PasswordTooShort { code: 400 message: "error.password_too_short" }

// 1. Zero code — framework generates everything
api getUserById(id: Int): User @cache(policy: "userPreview")

// 2. With logic — write in Luxo
api register(input: RegisterInput): AuthResult {
  if input.password.length < 8 { throw PasswordTooShort }
  val user = User.create(name: input.name, email: input.email, password: input.password)
  val token = user.createToken(expires: 7d)
  AuthResult { token, user }         // shorthand — field name = variable name
}

// 3. Complex — write in Go
api oauthLogin(provider: String, code: String): AuthResult @native
```

### Modules — `use`

```luxo
use http                             // stdlib import
use common.{ Base, Page }           // destructured import
```

### Current User — `my`

Declare `@auth` on the model to protect its generated CRUD handlers. For
operation-specific authorization, give the API its own implementation and
declare `@auth` on that API. The compiler rejects a bodyless API's `@auth`
when the route uses the generated model handler. A name-derived API with its
own generated query handler may declare its own `@auth`.

A same-name declaration can add route settings such as `@rateLimit` to an
existing generated CRUD handler. Match the handler's parameter names, types,
nullability, and result type. Include required create parameters and use the
model's defaults. The fully generated update requires only its ID. Omitted
fields keep their stored values. On a same-name bodyless declaration, every
listed update parameter is required. A nullable parameter accepts explicit null.
Use `@paginate` when redeclaring a generated list route. A plain
`api listParcels(): [Parcel] @paginate` keeps the filters and sort keys
declared on `Parcel @crud`, including when you add `@rateLimit`. If Luxo can
infer the same list by name, it can supply the pagination too.

An independent query with its own `@scope`, `@auth` or `@cache` uses its own
handler and does not inherit CRUD filters or sorting. The compiler rejects
`@cache` on a declaration that can only use the automatic CRUD handler.
For a custom signature, update default or filter, provide an explicit
implementation. Name-derived handlers and their `@scope` declarations query
models owned by the API's service. To read a model projected from another
service through `extend`, write an explicit handler using an authorized
`Model.load(id)`. For other queries or writes, use an API or `@service`
function exposed by the owning service.

```luxo
api createPost(title: String): Post @auth {
  val post = Post.create(title: title, userId: my.id)
  post
}
```

### Events — `event` / `emit` / `on`

```luxo
type OrderSnapshot { id: Int }
event OrderCreated(order: OrderSnapshot, userId: Int) // typed event declaration

api placeOrder(id: Int): Order @auth {
  val order = Order.create(userId: my.id)
  emit OrderCreated(order: OrderSnapshot { id: order.id }, userId: my.id) // typed emit
  order
}

on OrderCreated { order ->                       // event listener
  "order created".i                              // .i = info log
}
```

Event payloads use explicit `type` snapshots, not database `model` or `extend`
types, including inside nested fields and lists. The publisher chooses which
fields belong to the event; changing a database model does not add event fields.
Structured snapshots support at most 64 nested `type` values on each path. The
first type is level one; the event envelope and list containers do not add levels.
In-memory publishing and wire encoding/decoding reject excessive depth, including
native cycles, with `event.ErrSnapshotDepth`; content is never truncated. Regenerate
event publishers and consumers together. Valid wire bytes remain unchanged.

### Debug Chain — `.d`

```luxo
val user = User.find(id: 1).d        // .d prints and returns self
```

When a query reads only some columns, model logs show `<unloaded>` for
columns the database did not return. A loaded `0`, `false`, or `null` prints
as its actual value. Protected fields stay `<redacted>`. Logging a model
does not add columns to the query.

### Computed relation fields

For a list relation `lines` with an integer `qty`, declare
`val total: Int get @sum(lines.qty)` on the parent model. Reading `row.total`
in a function loads the sum even if the client requests only `id`. Selecting
just a count skips other aggregates on the same relation. List reads group
the selected aggregates by relation key in SQL.

If you save `val before = row.total`, delete the last line and then return
both `before` and `row`, the scalar keeps its old value and the selected total
on the returned model is zero. This also applies inside a response type.
A literal that supplies all its computed values is an explicit snapshot.
Custom local load callbacks must return the requested storage fields,
including any local `@by` keys added to the selection. Luxo computes totals
on copies of the returned rows.

### Query order and row limits

A query filters and sorts the rows, skips `offset`, then keeps up to `limit`
rows. Either order of the two calls has the same effect for fixed values.
Use a unique sort key to make the selected rows predictable. Repeating a
limit or offset on a plain query replaces its previous value.

For scores 2, 3 and 5, `Job.orderBy(score.desc).offset(1).limit(1).sum(score)`
returns 3. Ordinary `count()`, `exists()` and numeric aggregates use the same
rows. A paginated API still reports the full filtered total.

Omitting `limit` leaves a read unbounded. `limit(0)` reads no rows. Negative
limits and offsets fail. An explicit limit on a write must be positive.

In PostgreSQL queries, `==` and `!=` compare stored `Bytes` using binary values
and stored `JSON` using JSONB equality. Named filters use the same equality rule.
An explicit `null` or absent nullable value uses `IS NULL` for equality and
`IS NOT NULL` for inequality. Empty bytes and a JSON document containing `null`
are stored values. SQL predicate comparisons on list fields are rejected.

For a stored `Boolean?`, `where(approved)` selects true and `where(!approved)`
selects false. Neither includes SQL NULL. Use `where(approved == null)` to
select missing values. In `where(score > minimum)` the column may be nullable,
but `minimum` must be non-null. A missing score does not match.

### Field Selection — All The Way Down

```
getUser(1) {
  name email
  posts { title comments { content user { name } } }
}
```

Write the query with `.first()`, `.all()` or a `find` method. The compiler
combines fields requested by the client with columns needed for backend
logic, primary keys and relationships. It does this separately for each
read, even when two reads share a query builder.

A `find` method evaluates its arguments once from left to right. On a reusable
builder, its filters, sort order, limit and offset also apply to subsequent
operations on that builder. The inferred columns apply only to the current read.

```luxo
model Article @noTime {
  id: Int @id
  title: String
  status: String
  scope published = where(status == "published")
}

api listArticles(): [Article] @scope(published)

api readArticle(id: Int): Article? {
  val article = Article.where(id: id).first()
  if article != null {
    if article.status == "published" { return article }
  }
  return null
}
```

If the client requests only `id` from `readArticle`, SQL reads `id` and `status`.
The client receives only `id` for a published article.

Remove `.select()` from ordinary reads. The editor can remove it when the
next operation keeps the same meaning. For a reusable builder, change
`val q = Article.select()` to `val q = Article.where()`. An explicit
`.select(name)` is also invalid. Grouped queries still use
`groupBy { ... }.select { ... }` to define the aggregate result. Client SDK
field selection is unchanged.

Passing a model to `@native` can require all its stored fields. The editor
warns because the compiler cannot inspect the native implementation. If
the function needs only a title, pass `article.title` to a `String` parameter.

`@scope(published)` filters both the page and the total for `listArticles`.
Use scope names directly. For a variable filter, use `.where(...)` in the
API body. Set each limit and offset in one place. An inferred page already
supplies both. A scoped query cannot silently override either value.

An API declared without a body derives its filters from its name. For example,
`api deleteArticleById` takes an ID and returns the number of deleted rows
as an `Int`. No match returns `NotFound`. A handwritten `api deleteArticle`
has no implicit ID. Use a `By` condition, a scope with a filter or a positive
limit, or an explicit body. Sorting, an offset or `where(true)` alone cannot
bound a delete. A condition proved always true, such as `!(id in [])` or
`!(1 is String)`, also leaves the delete unbounded. A dynamic filter can still match every row. The `deleteArticle`
generated by `@crud` still takes the primary key.

Declare each scope name once per model and apply it once per inferred API.
When two `By` clauses infer the same parameter name, name the parameters
explicitly in clause order. A paginated list reserves `page` and `pageSize`.

`IgnoreCase` matches literal text, including `%` and `_`. Use `Like` or
`NotLike` for patterns. `OrderBy` in an inferred name requires a list.
`listTop5Articles` returns up to five records and cannot use `@paginate`.
The number after `Top` must be positive.

`@scope` filters direct queries on one model. For an API returning a model
or a list of models, that model owns the scope. Other return types require
one identifiable query model. Queries on other models keep their own filters
even if they declare a scope with the same name. The scope does not propagate
to helper functions or constrain inserts via `create` and `createMany`.
For the scoped model, use `find` instead of `load`. The compiler rejects
`load` because the shared loader cannot apply the filter.
To modify a matching row, use a query such as
`Article.where(id: id).update(title: title)`. The compiler rejects instance
`update`, `delete` and `save` on the scoped model in that API.

In `.where(id == id)` the left `id` is a model field. The right `id`
comes from the caller. The implicit row name `it` is reserved in this form.
If a parameter is named `it`, name the row explicitly with
`Article.where { row -> row.id == it }`.

For a filtered update, write `.where(...).update(field: value)`. Each field
must be writable and appear once. For bulk deletion, use `.deleteMany(where: ...)`.
Calling `.delete()` on a model declaration is rejected.

Every public API returning a structured value requires a non-empty `$select`;
an omitted selection is a protocol error rather than an implicit full-table
projection. The Vite analyzer normally injects the selection at compile time
for generated one-shot calls and stream subscription callbacks. For escaped
or dynamic usage it emits an explicit safe projection, while raw
transport callers must provide `$select` themselves. Explicit selections return
`Foo<true>` and preserve field presence exactly: unselected, selected `null`, or
selected value. Input DTOs remain strict; shared input/output types generate
`Foo` and `FooInput` separately.

In a nested `type` input, `count: Int?` requires the key and accepts `null`.
With `count: Int? = 9`, leaving the key out gives `9`. Sending `null` or `0`
preserves that value. Generated model inputs mark omittable fields with
`hasDefault` in the Schema. On a partial save, omitting a column preserves
its value. An explicit `null` can clear a nullable column. Using `save()` in
another function does not make required fields optional on a full input.

For [`DefaultProbe`](../tests/sdk-interop/schema.luxo), omit `count` to use
its default of 9. Each example below sends an explicit null instead.

| Generated client | Input |
| --- | --- |
| [TypeScript](../packages/vite-plugin/src/fixtures/go-consumer.ts.txt) | `{ encoder: null, count: null }` |
| [Dart](../packages/dart/test/fixtures/go_consumer.dart.txt) | `DefaultProbeInput(encoder: null, count: const sdk.LuxoOptional.present(null))` |
| [Kotlin](../tests/sdk-interop/kotlin/src/main/kotlin/app/GoProtocolConsumer.kt) | `DefaultProbeInput(encoder = null, count = LuxoOptional.Present(null))` |
| [Swift](../tests/sdk-interop/swift/Consumer.swift.txt) | `DefaultProbeInput(encoder: nil, count: .present(nil))` |

### Real-time Streams

Event payloads are explicit snapshots. The authenticated example uses the application's `User` auth model.

[Streaming API example](../README.md#real-time-streams)

## Quick Start

Start with a running PostgreSQL server.

```bash
go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.2

luxo init my-app
cd my-app
luxo add user
cp .env.example .env
```

Set the `DATABASE_*` connection settings in `.env` for that server. With the
default `AUTO_MIGRATE=true`, the database role needs access to the `postgres`
database and permission to create the target database if needed and apply
migrations.

```bash
luxo gen
luxo migrate diff initial
go mod tidy
luxo run
```

`luxo migrate diff initial` writes the first migration from your schema.
Review its SQL before the app applies it on startup. `go mod tidy` resolves
the generated imports and writes their checksums before the first build.

The CLI and adapters are separate Go modules. Pin them to the same version as
the core. Select optional backends before `luxo gen`. Changing a backend
requires regenerating and rebuilding. For NATS, add
`github.com/light-speak/luxo/pkg/lux/nats@v1.0.0-beta.2` and set
`LUXO_EVENT_BACKEND=nats`. Runtime addresses do not select adapters.

### Shared rate limits

One `@rateLimit` per API defines a token bucket per **direct peer IP**. This
example allows a burst of 60 and refills one token per second. By default
each process has its own buckets (`memory`).

```luxo
api status(): Int @rateLimit(max: 60, window: 1m) { return 42 }
```

To share quotas across replicas, use matching builds of the CLI, core and
`github.com/light-speak/luxo/pkg/lux/cache/redis` with shared limit support
(Beta.1 predates this feature). Set the backend before `luxo gen`, rebuild,
and regenerate your deployment manifests. A local `.env` can use

```dotenv
LUXO_RATE_LIMIT_BACKEND=redis
REDIS_URL=redis://127.0.0.1:6379/0
LUXO_RATE_LIMIT_NAMESPACE=shop:production
```

- All replicas need the same Redis database, namespace and policy. Keep the
  namespace stable across releases and separate environments. Response caching
  and `REDIS_PREFIX` are independent.
- Generated Compose services connect to the bundled `redis://redis:6379` and
  use the Compose project name as the default namespace. In Helm, set `redis.url`
  or supply a `REDIS_URL` key via `redis.existingSecret`. `rateLimit.namespace`
  defaults to `<namespace>/<release>`.
- HTTP and WebSocket calls share the bucket. Each new stream subscription,
  including a resume, costs one token. Stream messages and internal LRPC
  forwarding consume no additional tokens. Forwarded headers are ignored.
  Clients behind the same reverse proxy can share its IP and quota.
- Exhaustion returns `RateLimited` (429). Redis failure returns
  `RateLimitUnavailable` (503) on limited routes without falling back to
  memory. Startup and `/ready` exercise a short-lived test bucket. A failed
  readiness check affects routing to the entire Pod, including unlimited APIs.
- On Redis 7+, allow `SCRIPT LOAD`, `EVALSHA`, `TIME`, `GET` and `SET` with `PXAT`.
  A lost reply can still cost a token. Reserve memory for `rl/luxo/v1/`
  keys because eviction or lost state can reset quotas.

### Check a change before shipping

From the [membership project](../editors/vscode/examples/membership/), run `luxo lint --json` for diagnostics and `luxo context Account.teams` to look up the relation. Structured diagnostic ranges use zero-based lines and UTF-16 columns. The `field.at` string uses `path:line:column` with one-based lines and columns. Each Unicode code point counts as one column. `luxo gen --check` also checks whether generated files match the source.

For an application with a committed v3 `luxo.lock` and `luxo.schema.json`, run `luxo changes --from HEAD > changes.json` to compare that commit to your working directory. Use `--to` for another local revision, or `--base-dir` and `--target-dir` for two project directories. Generate both snapshots with the matching toolchain first. If the public Schema disagrees with its lock on API signatures, filters, sort fields, model fields, types, sealed variants or enum members, the command exits with an error and emits no report. The SDK section shows changes to public model primary keys and the input and output roles of models, data types and sealed types. A change to the primary key can leave the lock unchanged. When Schema bytes differ, the report links both files. Formatting or field order alone does not count as a contract change. Run `luxo gen --check` in each project to also verify the generated files against the source. Import the JSON into Studio to review the contract changes. Verify database migrations, deployment and business results separately.

### Encrypted fields

**Beta.2 and earlier builds with the original CRUD generator can store plaintext despite `@encrypt`.** Rebuild with the updated compiler and matching core and PostgreSQL modules. Inspect existing rows before switching over.

```luxo
model Customer {
  id: Int @id
  passport: String? @encrypt @hidden
}
```

The generated writes encrypt stored `String` and `String?` fields after `@beforeSave`. Readers authenticate selected values before exposing them to application code. SQL `NULL` stays null and empty strings are encrypted. A corrupt value, legacy plaintext or a mismatched key fails the read. Use `@hidden` for response visibility and `@auth` plus ownership checks for access control. Use `@hash` for passwords.

An `extend` declaration can read a public encrypted field without repeating `@encrypt`. In embedded mode the local scanner opens selected values. In a cluster the owner opens them, so a service that only reads them over RPC needs no field key. If the owner also uses `@hidden`, `@internal`, `@visible` or `@mask`, expose an authorized result from that module instead. The compiler rejects a direct projection that cannot enforce those rules consistently.

`luxo migrate squash` preserves the encryption bindings recorded in migration state. Removing or moving a protected column requires a separate data migration.

Use typed creates, filtered updates, instance updates, `save()`, `Model.createMany(records)`, or the generated Go `CreateMany` builder. Protected columns cannot be keys, indexes, SQL filters, sort or aggregate expressions. The generated path uses randomized XChaCha20-Poly1305 and binds each value to its physical table and column. That binding does not identify a row. Direct SQL, logs, old backups and source literals need separate controls. Keep secrets out of defaults, which can appear in generated source and `luxo.lock`.

Configure **one** of `LUXO_FIELD_ENCRYPTION_KEY` or `LUXO_FIELD_ENCRYPTION_KEY_FILE` for every writer, reader and conversion job. Supply the same 32 random bytes in standard padded Base64, as a value or a path to a file containing that value. Keep a recoverable copy in your secret manager. The generated Compose configuration mounts the value as a secret. In Helm, point `fieldEncryption.existingSecret` to an existing Secret whose `LUXO_FIELD_ENCRYPTION_KEY` entry contains the Base64 text. Changing this key alone makes existing data unreadable.

#### Convert existing rows

If your project predates lock v3, keep the original project, lock and migration history intact. Prepare the [v3 build](#wire-compatibility) in a separate working copy and verify it against a restored database first. The commands below convert field values only.

1. Test a backup restore. Review `luxo gen` and `luxo migrate diff protect_fields` together. A create parameter with a literal default can move from database defaulting to service defaulting. Review the resulting contract change before proceeding.
2. Stop old instances and all other writers. Keep the table offline through verification. Run the following with the upgraded CLI, the same project sources, database and key.

```sh
luxo migrate up
luxo migrate encrypt
luxo migrate encrypt --apply
luxo migrate encrypt
```

3. Check that every column reports `legacy=0` and verify an authorized read with the new application. Resume traffic only after these checks. `migrate verify` checks the schema and migration history. It does not decrypt rows.

The preview is read-only. Applying converts the declared columns in one transaction, locks out concurrent writes and authenticates existing ciphertext without rewriting it. The first conversion of an all-plaintext table cannot verify your choice of key. The converter rejects ambiguous `luxo:enc:` values, filtered views of rows, nonstandard tables, enabled UPDATE triggers or rules, and foreign keys on the protected columns. Resolve these conditions explicitly. Renaming a protected column, rotating keys or restoring plaintext requires a planned data migration. Automatic DOWN cannot reverse conversion.

### PostgreSQL migrations

Run `luxo migrate verify` after applying migrations. It reads the current
`origin`, checks migration history, and compares live tables, column types
and nullability, primary keys, unique constraints and declared indexes.
It reports missing, invalid or mismatched definitions without repairing
them. Extra indexes added by a DBA are allowed. A regular multi-column
`@index` allows duplicate combinations.

In PostgreSQL migrations, run each supported statement that requires execution outside a transaction, such as `CREATE INDEX CONCURRENTLY`, in its own numbered SQL file. For example, add the column in `002_add_column.sql` and create its index in `003_create_index.sql`. Write each `UP` or `DOWN` section as either ordinary transactional SQL or one standalone statement. Luxo validates the selected sections before applying or rolling back any migration. Rollback also checks each selected file against its recorded checksum when one exists. `luxo migrate up --dry-run` reads the pending plan without creating the history table or running migration SQL.

With `id: Int @id @auto`, a new table gets a 64-bit identity column. `@smallint` selects a 16-bit identity. An explicit `@serial` declares a primary key with a 32-bit sequence, even when paired with `@auto`. For example, with `jobKey: Int @serial`, the `id` argument to generated CRUD operations selects `job_key`. Declare only one primary key per model.

A primary key already enforces uniqueness. Adding or removing `@unique` on that column generates no migration. Check any previously generated, unapplied `DROP CONSTRAINT` on the primary key column before running it.

Use a non-nullable integer without a default or `@beforeSave`. Omit it from `create` so PostgreSQL supplies the value. To import explicit IDs, use SQL and check the sequence afterward.

To upgrade a plain `BIGINT PRIMARY KEY` from Beta.1, first confirm that `origin/task.luxo` declares `id: Int @id @auto`. If it still declares `id: Int @id`, add `@auto`. Run `luxo gen` and keep the generated service offline until the migration is complete.

Keep all applied SQL files intact. Check that the column has no default or existing sequence and that the largest ID leaves room for another value. Pause writes and add a new numbered migration. This example assumes `Task.id` maps to `tasks.id` in the migration schema.

```sql
-- ====== UP ======
ALTER TABLE tasks ALTER COLUMN id ADD GENERATED BY DEFAULT AS IDENTITY;
SELECT setval(pg_get_serial_sequence('tasks', 'id'),
              GREATEST(MAX(id), 1), COALESCE(MAX(id), 0) >= 1)
FROM tasks;
-- ====== DOWN ======
ALTER TABLE tasks ALTER COLUMN id DROP IDENTITY;
```

Run `luxo migrate up` and `luxo migrate verify`. In `migrations/.state.json`, update only `models.Task.columns.id` to match the reviewed migration. Set `type` to `BIGINT GENERATED BY DEFAULT AS IDENTITY` and `serial` to `true`, keeping `pk` and other properties unchanged. Check `luxo migrate diff` before resuming writes. Explicit imports do not advance the sequence. After an import, check its next value separately because `verify` checks the identity declaration only.

Luxo binds migration history and recovery state to PostgreSQL's `current_schema()` at the start of each operation. Configure the same `search_path` for preview, apply, rollback, and reconciliation. Migration SQL requires `standard_conforming_strings=on`, the PostgreSQL default. Use explicit `E'...'` literals for backslash escapes.

`luxo migrate reconcile` reads the outstanding attempt ID, migration name, direction, and history state. If history is unconfirmed, inspect the affected PostgreSQL objects. Use `luxo migrate reconcile <attempt-id> --record-executed` after verifying that the statement took effect, or `--retry` after confirming the recorded statement can safely run again. Use `luxo migrate reconcile <attempt-id> --acknowledge` when the history is already committed, including a retained rollback receipt. Each recovery command takes exactly one action.

For `--record-executed` or `--retry`, pause conflicting DDL from clients that do not acquire Luxo's PostgreSQL migration advisory lock. Keep it paused from the start of inspection until the action completes. The same requirement applies to direct calls to `migrate.Runner.Reconcile` with `RecordApplied` or `RetryMigration`.

If a previously applied file has a mixed `DOWN` section, leave its recorded file intact and create new compensating migrations in dependency order. When a concurrent index build fails, PostgreSQL can leave an invalid index. Inspect and resolve that index before retrying. A concurrent `CREATE INDEX IF NOT EXISTS` accepts an existing index only after checking its validity, table, uniqueness, and definition. The same checks apply when recording a recovered result. Luxo leaves the existing index and migration history intact if it cannot confirm a match. It cannot attest to the definition of an existing expression or partial index from PostgreSQL's reconstructed SQL alone.

Standalone PostgreSQL statements and migration-history changes commit separately. An error can mean the statement returned without a confirmed success, PostgreSQL returned success but the history change remained uncommitted, or the history commit could not be confirmed. Check the affected database objects and the migration history before retrying.

### Helm startup and migrations

Regenerate the chart with `luxo deploy helm` after upgrading the CLI. Keep overrides in a separate values file. Each module checks `/health` every 5 seconds during startup and allows 60 consecutive failures (about 5 minutes). After startup, `/health` checks liveness and `/ready` controls traffic. The gateway keeps its existing probes.

For a slow `user` module, use `--set modules.user.startupProbe.failureThreshold=120` for about 10 minutes. Both `periodSeconds` and `failureThreshold` must be positive integers. Allow extra time for image pulls and readiness in the rollout timeout.

By default, each database-backed replica runs automatic migrations. For managed releases, provision the databases first and run migrations once per target database before rolling out. Use the release's migration files and the same database settings as the chart. For a single `user` module with prefix `demo` and a prepared `production.yaml`, run the following from the project root.

```sh
DATABASE_PREFIX=demo_user luxo migrate up &&
  helm upgrade --install demo deploy/helm -f production.yaml \
    --set database.prefix=demo --set database.autoMigrate=false --wait --timeout 10m
```

Keep `database.autoMigrate: false` in the managed release values. It disables both database creation and migrations at startup. Gate rollout on **all** module migrations succeeding. Keep changes compatible with running replicas because rolling back Helm does not undo committed SQL.

### Helm rolling shutdown

The Luvia gateway and each module use `RollingUpdate` with `maxUnavailable: 0` and `maxSurge: 1`. Allow capacity for one extra Pod per Deployment being updated and for old Pods still shutting down. Once a replacement is ready, Kubernetes starts terminating the old Pod. The termination grace period starts before the [preStop hook](https://kubernetes.io/docs/concepts/containers/container-lifecycle-hooks/) runs.

Set shutdown timing for all workloads in the same values override file. The defaults are shown below.

```yaml
shutdown:
  preStopSeconds: 5
  gracefulTimeoutSeconds: 30
  terminationGracePeriodSeconds: 60
```

`preStopSeconds` gives load balancers time to stop routing new traffic. Set it to zero to skip the delay. The chart uses native `sleep` for Kubernetes 1.34 and later. Earlier versions require `/bin/sleep` in the container, so check custom images. When rendering offline, pass the target cluster version to `helm template --kube-version`.

After SIGTERM, Luvia uses the `GRACEFUL_TIMEOUT` generated from `gracefulTimeoutSeconds` to drain in-flight requests. Use integer seconds and positive values for both timeouts. The termination grace period must cover the delay and drain timeout plus at least 10 seconds for logs and cleanup. Tune the values for your routing delay and longest request. Timeouts and forced deletion can still interrupt connections.

<a id="agent-skill"></a>

### Build with the Luxo Agent Skill

Install the official Skill by sending this message to Codex.

```text
$skill-installer Install the Luxo skill from https://github.com/light-speak/luxo/tree/main/.agents/skills/luxo
```

In a new session, ask Codex to build or change a Luxo application. For example, send `$luxo Add a ticket priority field and verify the migration preserves existing tickets.` Codex can also select the installed Skill from a Luxo-related request. Use a commit SHA in place of `main` to pin the Skill.

The Skill includes an `AGENTS.md` template for application architecture, schema, generation, and verification. Follow its support desk example to try a PostgreSQL migration, generated SDK, field selection, and authenticated Binary requests. For an untagged runtime, the same guide shows how to build the matching CLI and SDK from source. [Skill and example](../.agents/skills/luxo/references/quick-start.md)

## Architecture

> [View full architecture diagram](../assets/architecture.svg)

**Luvia is always on.** Embedded mode runs every module and the gateway in one process. Cluster mode uses generated per-module service binaries plus a generated gateway; RPC routing and federation loaders come from the same analyzed schema, without handwritten transport clients.

HTTP clients select JSON or Luxo Binary through the SDK transport mode or `X-Luxo-Mode: json|binary`. WebSocket uses text frames for JSON and binary frames for Luxo Binary. Native RPC uses its own binary framing.

### API transport policy

Set `LUXO_API_TRANSPORT=binary-only` on the gateway to require Luxo Binary for public API calls and subscriptions. New projects scaffold `LUXO_API_TRANSPORT=auto`, which accepts both formats with `APP_ENV=development` and requires Binary with `APP_ENV=production`. An empty or unset policy keeps both formats available, as does `both`. The gateway rejects unknown policies and invalid environments for `auto` at startup.

Configure clients to use Binary before enabling this policy. Regenerated TypeScript clients use Binary through `LuxoClient.create(url)`. For clients that construct a transport directly and for other SDKs, select Binary in the transport options. JSON HTTP calls receive HTTP 415 with `BinaryTransportRequired`. A WebSocket text message closes the connection with code 1003. Health checks, schema introspection, and JSON-typed application fields retain their existing behavior.

Compose reads `LUXO_API_TRANSPORT` from the process environment or the project `.env` when deploying. `luxo deploy helm` copies the same setting into `gateway.env.LUXO_API_TRANSPORT` when generating the chart. Override it in your Helm deployment values as needed. Both generated gateways use `APP_ENV=production`.

Both encodings enforce the same numeric and text boundaries. PostgreSQL storage and generated database readers distinguish SQL NULL from the JSON literal `null`. Public JSON and Binary responses represent both as null for a selected nullable JSON field.

Business `Int`/`Duration` are signed int64; WebSocket call IDs (`$id` in JSON, `sequence` in Binary) are unsigned uint64. JSON IDs must be unquoted decimal integer tokens in `0…18446744073709551615`, not booleans, strings, fractions or exponents. Invalid/missing/overflowing IDs are dropped before handler dispatch, never coerced to zero. Successful and failed calls echo the exact valid ID. SDK counters must fail on exhaustion instead of rounding, narrowing or overwriting pending calls; complete cross-SDK boundary acceptance remains a beta release gate.

### Gateway HTTP implementation

The gateway defaults to `APP_HTTP_TRANSPORT=luxo`. TLS ALPN and cleartext HTTP/2
prior-knowledge connections use Luxo's dedicated HTTP/2 server; HTTP/1.1 and
WebSocket retain the standard Go HTTP path on the same listener. Set
`APP_HTTP_TRANSPORT=standard` explicitly to use the standard HTTP implementation
for HTTP/2 as well. Unknown values fail at startup. This startup setting selects
the server implementation, not the JSON/Binary encoding or a client's HTTP version.
Obsolete `Upgrade: h2c` requests remain HTTP/1.1; use TLS ALPN or cleartext
prior knowledge for HTTP/2. Both modes retain ownership of their HTTP/2 connections
during shutdown.

### Rolling restarts

Run `luxo gen` and rebuild the modules and Luvia gateway after upgrading the CLI and runtime together. On SIGTERM or SIGINT, `/ready` fails and the listeners begin shutdown. HTTP, LRPC and WebSocket handlers share one `GRACEFUL_TIMEOUT` budget (30 seconds by default). Honor context cancellation. For a custom LRPC listener, call `gw.RegisterShutdown(rpcServer.Shutdown)` before serving.

- An established, idle LRPC connection can receive one final call during shutdown. The full frame must arrive within 250 ms or a quarter of the remaining shutdown budget, whichever is shorter. An active connection finishes only calls already accepted, including a queued call. Clients never resend a call after starting a write.
- Accepted unary calls can finish. A deadline, crash or network fault can still interrupt a response after the write committed. Use an idempotency key or check the recorded result before retrying.
- On HTTP/1.1, Luvia closes the listener first. Existing connections have up to 250 ms (at most a quarter of the remaining budget) for requests already crossing the network. New responses on these connections signal `Connection: close`. The [two-stage HTTP/2 shutdown](https://github.com/light-speak/luxo/pull/306) lets crossing streams arrive after the first `GOAWAY`. The dedicated server fixes the final stream boundary on a matching `PING` acknowledgment or after at most one second. Older builds freeze the boundary immediately.
- A pending subscription can be rejected before acknowledgment. After cancellation the server waits for stream handlers and source cleanup within the same deadline. Make handlers honor their context and keep cleanup bounded. A custom LRPC verifier can return a separate context. The runtime preserves its values and deadline and also propagates client disconnects and forced shutdown.
- A restarting module ends its own active streams with `ServiceRestart` (503). Other modules can continue on the same socket. A retiring gateway closes the socket with WebSocket code `1012` after draining calls.
- Clients that advertise `luxo_drain=1` stop sending new calls on the retiring socket when they receive the one-byte binary notice `0x20`. They acknowledge with `0x21` and keep reading outstanding responses. The gateway stops accepting calls on that socket at acknowledgment or after one second, whichever comes first. Under load it prioritizes accepted replies. A late call may see only the socket close, with no separate 503. Older clients receive no notice. The Beta.1 TypeScript transport reports close code `1012` as `NetworkError`. Upgrade the SDK to distinguish a restart from other disconnects.
- To resume a stream, record an application cursor **after** processing each event and request the events after it on a fresh subscription. Keep a durable event history and handle duplicates. Native producers can use `SendWait` to wait up to five seconds per item for a queue slot during replay. `Send` still fails immediately on a full queue.

### Request and SQL Tracing

Luxo traces a request as an execution DAG across the gateway, services,
DataLoaders, and databases. An active Studio Playground debug request carries
the project debug key and explicitly opts into details. PostgreSQL then records
pool wait, operation, resource, timing, argument count, affected rows, and error
code. SQL text is stripped of regular and nested comments, has string,
dollar-quoted, and numeric literals redacted, and is capped at 4 KiB. Argument
values and database credentials never enter a trace.

Ordinary production requests have no trace session: the database hot path only
performs only constant-time context lookups, reads no clock, constructs no metadata, and allocates
nothing. Samples selected by `LUXO_TRACE_SAMPLE_RATE` retain only a normalized
SQL-shape fingerprint and structural metadata; comments, literal values, and
parameter ordinals do not affect that aggregation key. Samples never construct
or persist SQL text. Detailed traces use a streaming, versioned Luxo Binary
response envelope instead of HTTP headers, so the gateway does not buffer or
copy the business body. Traces are capped at 128 spans with explicit truncation
metadata.

### Wire Compatibility

Commit `luxo.lock` with the source. Version 3 records registered methods, owners, call modes, field and parameter IDs, types, and what happens when an input is omitted. Removed IDs stay reserved. Two branches may still allocate the same ID independently.

Each method must generate exactly one handler registration. If `luxo gen` reports zero registrations for `api total(price: Int): Int`, provide a function body or implement it with `@native`. Only supported inferred operations can omit both.

If the lock goes missing, `luxo gen` stops before replacing an existing schema or generated Go file. Restore the original lock from version control. If both the lock and the outputs are gone, the sources alone cannot distinguish a new project from one that lost its history.

In CI, run `luxo gen --check --base-lock path/to/target.lock` with a trusted v3 lock from the target branch. This checks IDs, contracts and generated files without writing files or opening a database. An explicitly empty baseline path is an error. If IDs conflict, reconcile the declarations and regenerate against the target lock. Use `--allow-breaking` only for intentional contract changes with a coordinated rebuild of every consumer. It cannot override a baseline ID conflict or replace an older lock format.

For a pre-v3 project, preserve the original checkout and lock. Generate a fresh v3 project from the same source in a separate directory. Rebuild the services, gateway and SDK clients together. Do not mix releases or recreate the database to change wire IDs.


### Studio Registration Transport Security

Configure `LUXO_STUDIO_URL`, `LUXO_API_KEY`, and the public project UUID `LUXO_PROJECT_ID` to enable registration and periodic heartbeats. Remote URLs require HTTPS by default; `localhost` and loopback IPs may use HTTP for local development. Only explicitly trusted private networks should enable remote HTTP through `LUXO_STUDIO_ALLOW_INSECURE_HTTP=true`; this does not encrypt the connection. URLs must not contain embedded credentials, query parameters, or fragments.

Registration, heartbeats, deregistration, metrics, and trace exports never follow HTTP redirects, preventing replay of credential-bearing request bodies.

After transport shutdown, the gateway gives Studio cleanup four seconds in total. It cancels registration, heartbeats, dependency probes and periodic exports. Studio checks the live node for every batch, so the gateway attempts to send pending metrics and traces before deregistering. With both integrations enabled, exports get up to three seconds. Once the registration worker stops, deregistration can use up to two seconds of the remaining budget.

Delivery is best effort. The gateway skips acknowledged batches when retrying an interrupted export. If Studio committed a metric batch but its acknowledgment was lost, retrying can count those measurements twice. Custom providers and transports must honor context cancellation to release their own resources.

### Release and Stability Policy

The Swift interoperability job checks out commit `5c68b88e9ce9b91fbfabf55ea9212e5c3c37550a` and verifies that its `VERSION` matches the core. The conformance lane checks direct and gateway calls, WebSocket token renewal, and rolling enum upgrades over JSON and Binary. Release validation also requires the remote checkout and complete release gates. Record the tested revisions and compatibility matrix for each candidate update.

For a PR that changes only React sources, the [Tests workflow](../.github/workflows/test.yml) runs scope detection and the React job. The latter builds its client dependency, runs tests, builds the package and checks types. Changes confined to the TypeScript client or Vite plugin run all three TypeScript packages. Dart and Kotlin source changes run their respective suites. Shared changes or an unverified diff keep the full automatic checks. After a merge, main reuses a successful PR run only if its tested tree, base and head match the merged change. Missing evidence falls back to normal test selection.

For changes affecting Swift, run [Swift Native](../.github/workflows/swift-native.yml) manually on the candidate or check the committed sources on a Mac with Xcode 26.6 or 27.3. Use the Go version from `go.mod` on `PATH` and a Swift checkout containing the pinned commit. From the core repository run

```sh
bash scripts/verify-swift-native.sh local "$(git rev-parse HEAD)" ../luxo-swift
```

The command tests isolated snapshots and prints both commit IDs. Record them with the toolchain and result in the PR. A local run does not post a GitHub check. Release validation still requires the complete interoperability checks for the final candidate. The [VS Code workflow](../.github/workflows/vscode.yml) adds macOS to Linux and Windows when dispatched manually.

[v1.0.0-beta.1](https://github.com/light-speak/luxo/releases/tag/v1.0.0-beta.1) was published on December 9, 2026 as the first 1.0 prerelease. Luxo follows [Semantic Versioning](https://semver.org/). Git tags use the `v` prefix and each package registry uses its own version format.

| Stage | Version sequence | Scope |
| --- | --- | --- |
| Beta | `v1.0.0-beta.1`, `v1.0.0-beta.2`, … | Establish the compatibility baseline and fix correctness, security, and performance defects. |
| Release candidate | `v1.0.0-rc.1`, `v1.0.0-rc.2`, … | Feature freeze; release-blocking fixes only. |
| Stable | `v1.0.0` | Publish the verified public contract. |
| Maintenance | `v1.0.1` / `v1.1.0` / `v2.0.0` | Compatible fixes / compatible additions / incompatible public-contract changes. |

Beta releases are prereleases, not a promise of production stability. From beta.1 onward, preserve compatibility by default. Any unavoidable beta contract break requires explicit review, migration instructions, updated SDKs, and compatibility tests; a new beta number alone does not make a breaking change safe. Published tags and artifacts must never be overwritten.

The public contract covers DSL semantics, supported CLI/configuration, generated/native Go interfaces, SDK behavior, explicit field selection, schema/lock IDs and wire types, JSON/Binary and RPC/stream framing, errors, and Studio registration/telemetry. Internal implementation and trace timing measurements are not stable APIs. Product versions, wire-envelope versions, and `luxo.lock` versions are separate: a product release must not renumber unchanged encodings or reuse removed IDs.

Each release must identify the exact core commit and tested TypeScript, Dart, Kotlin, and Swift SDK versions/commits. Release gates include compiler/runtime tests, race checks, lint and reachable-path coverage review, benchmark comparison against the previous baseline, cross-SDK protocol fixtures, and a clean external consumer build. Preserve baseline fixtures and generated consumers; running only regenerated clients against a new server is not a backward-compatibility test. Before the first stable release, verify Studio against the candidate without a developer Go workspace or unpinned sibling checkout.

SDK convenience features may follow the core release, but protocol correctness cannot: `Int` and `Duration` must preserve the entire signed 64-bit range, reject overflow/truncated binary values, and agree across JSON/Binary, nullable values, arrays, columns, and streams. Use shared exact-wire fixtures, not just same-SDK round trips. Validate Dart VM and JavaScript targets independently; passing native tests does not certify web precision. SDK version pinning is not a reason to defer these release blockers.

The core, the four SDKs, the React and Vite packages, and the Kotlin plugin share the release number in [`VERSION`](../VERSION). React and Vite require the exact matching TypeScript client. Swift installation examples also pin the exact version. Check each package registry for availability. Verify protocol compatibility against the tested commit even when version numbers match.

All six Go module tags must resolve to the same commit.

| Module directory | Beta.2 Go tag |
| --- | --- |
| Repository root | `v1.0.0-beta.2` |
| `cmd/luxo` | `cmd/luxo/v1.0.0-beta.2` |
| `pkg/lux/pg` | `pkg/lux/pg/v1.0.0-beta.2` |
| `pkg/lux/cache/redis` | `pkg/lux/cache/redis/v1.0.0-beta.2` |
| `pkg/lux/nats` | `pkg/lux/nats/v1.0.0-beta.2` |
| `pkg/lux/storage/s3` | `pkg/lux/storage/s3/v1.0.0-beta.2` |

For each release, wait for the release gates and maintainer authorization before publishing. Verify the tags in an external consumer with `GOWORK=off` and no local replacements. Applications need only their selected adapters. Pin each Luxo dependency, including the CLI’s PostgreSQL adapter, to the matching release.

For CLI release acceptance, follow the [Quick Start](#quick-start) from an
empty directory with fresh Go module and build caches, `GOWORK=off`, and a
PostgreSQL instance. Verify `GET /health` returns HTTP 200 after `luxo run`.

The S3 adapter uses HTTPS when no endpoint is configured. Explicit HTTPS and `UseSSL=true` also require TLS; explicit HTTP remains available for private endpoints. Invalid bucket names return errors during construction or alternate-bucket URL generation.

Studio releases must pin the tested core Go module, CLI, frontend SDKs, and CI checkout to the recorded release/commit, never floating `main` or `latest`. Local source overrides are development-only. Studio keeps an independent version; any later independent SDK releases still need a compatibility matrix, not an assumption based on version numbers. PostgreSQL is the currently implemented database backend; future database backends and new Studio features are outside this release freeze.

#### Pre-Beta Internal RPC Upgrade (Under Validation)

A generated gateway shares one LRPC connection pool per target service. The default pool allows 32 connections, with at most 24 used by native streams. New native streams receive `LRPCPoolBusy` (503) immediately when the stream quota or the shared pool is full. Unary RPCs can use any available connection.

Set `LRPC_MAX_OPEN` and `LRPC_UNARY_RESERVE` in the gateway process environment to tune the total limit and unary reservation. When the reserve is omitted or set to zero, the gateway reserves one quarter of the total, rounded up. A reserve equal to the total disables native streams for the pool. Go callers can set `MaxOpen` and `UnaryReserve` in `rpc.PoolOptions`, with `MaxIdle` at most `MaxOpen`.

`fn @service`, generated batch loaders, relation resolvers, and named remote
loaders register through `Router.HandleInternal`. HTTP and WebSocket only use
the public route table; RPC exports both public APIs and internal functions at
startup. Schema metadata carries `internal`, and startup validation rejects
conflicting registrations. The `svc:` prefix is not an authorization rule.
Studio registration, heartbeats,
deregistration, and telemetry now use explicit control APIs authenticated with
the project API key, without legacy `svc:` aliases. All four SDK generators use
explicit scope metadata. Studio preserves internal entries in Schema documentation,
but excludes them from executable Playground APIs, including restored requests.
Full deployment/performance acceptance remains in progress; this is not a
frozen release or a replacement for RPC peer authentication.

The unreleased internal protocol does not retain old-gateway compatibility or automatic fallback. Regenerate, rebuild, and deploy gateways and services together from the same verified core commit. This does not change the public SDK HTTP/WebSocket JSON/Binary formats.

LRPC v5 checks the version and required methods in one round trip on each new TCP connection. Each method adds 36 bytes to the client's opening message. The service checks the ID and compiler-generated signature against registered routes before accepting calls. A method mismatch stops the connection with `rpc.ErrContractMismatch`. Reusing a connection adds no handshake bytes. Peers still need separate authentication.

Verify the exact binaries you plan to deploy. For a gateway with `shop` and `billing`, run these commands from the project root.

```sh
go build -o ./bin/gateway ./lucis/gateway
go build -o ./bin/service-shop ./lucis/shop
go build -o ./bin/service-billing ./lucis/billing
luxo rpc verify
```

Give each service the explicit output name `bin/service-<name>`. This keeps Go's default binary names from colliding. For a service named `app` or `gateway`, build from `./lucis/modules/<name>`. On Windows, append `.exe` to each output path.

The CLI reads the contract embedded in `./bin/gateway` and follows service dependencies. It runs no binaries and needs no database. Use `luxo rpc verify ./dist` for a different directory. The check covers forwarded calls, remote loaders and modules the gateway contacts only for readiness, even those with no RPC methods. Supply one complete build per service.

For separate CI jobs, export each trusted executable's contract with `--rpc-contract` before application startup. Pass the caller first, for example `luxo rpc verify gateway.json shop.json billing.json`. A service or combined app from the target branch can also supply the first file. The remaining files must come from standalone services. If entry metadata is missing or inconsistent, regenerate and rebuild with the same toolchain.

This checks service, method, ID and signature, including referenced types and defaults. It does not authenticate binaries, inspect a live deployment or verify external SDKs. Build clients and gateways from the same generated contract.

In Go, use `rpc.NewClient(addr, router.Schema)` with the local generated schema. For a gateway, call `rpc.BindGatewayClients(clients, router.Schema)` after registering schemas and before any probes or calls. Only omit the schema when both peers use entirely hand-wired routes.

Internal relation resolvers now require `keys` (field 1) and `shape` (field 2: bit 0 list, bit 1 nullable). Each response group is the canonical field value, including presence and length, with an object or columnar-list body generated by the target service. The gateway validates and copies those bytes without model decoding/re-encoding. Required missing objects and multiple rows for a single relation fail; empty lists and selected null values remain distinct.

Unary RPC errors preserve raw JSON data, differing interpolation text and the internal-error flag. The four generated SDKs check gateway error data over HTTP and WebSocket in both wire formats. Direct and gateway regressions cover normal stream completion and structured terminal errors.


#### Pre-Beta Binary Array Writer Migration

Ordinary Binary arrays use the same 0–1,000,000 element bound when reading and writing. Go `codec.AppendArrayHeader` now returns `([]byte, error)`; `Encoder.WriteArrayHeader` and typed array field writers return `error`. Swift `writeArrayHeader` now throws. Propagate these errors in handwritten encoders and regenerate clients/services. Generated requests, scalar-list responses, stream messages and event writers use checked counts; in-memory event snapshots reject oversized lists before copying. Columnar record counts retain their separate limit. Valid wire bytes are unchanged.

#### Pre-Beta Error Data Interface Migration

The development Go API uses static `errors.ErrorData` methods `AppendJSON(dst []byte) ([]byte, error)` and `AppendText(dst []byte, field string) ([]byte, bool)` instead of `I18nData()/MapData` and reflective formatting. Luxo error declarations and constructor arguments are unchanged: rerun `luxo gen`. Handwritten native error data implementations must implement the new methods. Use `errors.IntID(value)`, `errors.StringID(value)`, or `errors.UUIDID(value)` for `ResourceError.ID` rather than a dynamically typed ID.

AppendJSON must append valid JSON on success and preserve the original dst prefix on failure; `errors.DataWriter` provides static writers. AppendText supplies only the requested field and returns the original dst with false for a missing or unrepresentable value. Direct i18n callers may use string-only `i18n.Values`. Int/Duration retain the full signed 64-bit range; generic JSON keeps original numeric tokens without floating-point conversion. Internal errors never encode or interpolate data, expose only `error.internal` as their message, and disclose cause only in development mode.

This is a pre-freeze Go source-interface change, not a change to the public JSON/Binary numeric contracts or binary layouts. Unary RPC data propagation is covered by the integration tests above, not a certification of every SDK path or performance gate. Float writer error propagation has been separately approved and implemented; performance acceptance remains independent.

#### Pre-Beta Static Request Parameter Migration

`Request.ParamJSON`, `ParamJSONOptional`, `ParamJSONNullable`, and `ParamJSONOptionalNullable` have been removed. Regenerate services with `luxo gen`; ordinary `.luxo` and `@native` business signatures and valid wire layouts are unchanged. Handwritten Request handlers must use concrete getters such as `ParamInt`, `ParamUUID`, `ParamDuration`, and their array variants. Use `ParamRawJSON` / `ParamRawJSONArray` for opaque JSON, not arbitrary Go destinations; numbers retain their original text. For structured local JSON input, generated handlers use `ParamInput` and `ReadJSONInput` / `ReadJSONInput<Type>List` directly. Binary input uses `ParamMessage` / `ParamMessageArray`, generated `ReadLuxoInput`, and `Decoder.Finish()`.

Generated handlers distinguish missing, explicit null, and a value. Defaults apply only when missing; explicit null clears a nullable default and fails for non-nullable parameters. Handwritten handlers must preserve the same distinction with `HasParam` and `ParamIsNull`. Binary Bytes/JSON borrow request storage during the synchronous handler; copy them before retaining them asynchronously. Historical reflective readers exist only in test references, never in ordinary builds.

`api.EncodeBinaryRequest` also requires explicit `json.RawMessage` documents for JSON parameters. Lists accept `[]json.RawMessage`, a raw JSON array document, or `[]any` containing only raw documents; maps, structs, custom `MarshalJSON` values and implicit scalar conversion are rejected. For example, pass ``json.RawMessage(`{"count":123456789012345678901234567890}`)`` instead of a Go map. Valid documents retain their exact bytes, including numeric tokens; invalid input returns an error and a nil request body. This restriction is on the Go encoding API, not a wire-format change.

Local structured JSON input no longer takes an intermediate JSON-to-Binary-to-model detour. Gateway forwarding still validates and encodes parameters for the internal Binary RPC boundary; that network encoding is distinct from local model decoding. This removes the arbitrary-target reflection fallback, not every dynamic boundary in Luxo, and does not imply zero encoding, zero allocations, or completed whole-chain performance acceptance.

#### Request Log Sampling

Request logs are disabled unless `LOG_REQUESTS=true`. When enabled, successful requests are sampled one in 100 by default. Set `LOG_REQUESTS_FULL=true` as well to opt into full logging for development or troubleshooting; it does not enable logging by itself. Errors bypass sampling, but bounded asynchronous queues can still drop records and report counters. These logs are not a durable audit channel. Metrics and trace sampling are independent.

For explicit Go configuration, `RouterOptions.RequestLogSampleEvery` uses 100 when zero, 1 for full logging, and N for one in N successes. Use `api.RouterOptionsFromEnv()` before overriding options if environment-based logging settings are desired. Generated cached and uncached services use the same environment policy.

#### NATS Task Retries and Dead Letters

`queue.NATSQueue` uses JetStream, not the non-persistent Core NATS event broadcast.

The gateway caches each completed readiness check for up to one second.

Generated applications, modules, and streaming gateways use `/ready` to check their
NATS connections with the existing credentials. For a NATS queue, set
`LUXO_NATS_JETSTREAM_READINESS=true` to also require a successful, read-only
JetStream account-info request. Enable it for credentials allowed to publish
`$JS.API.INFO` and receive its reply. The default queue check covers the broker
connection. Generated Compose enables the stricter check for its managed broker.
For an externally managed broker in Helm, explicitly set `nats.jetStreamReadiness`
when the queue account has that permission. `/health` checks process liveness.

`MaxRetries` limits which JetStream delivery numbers can run the handler. A
delivery can count even if the worker stops before invoking the handler.
Within a subscription, an overlapping delivery waits for the active attempt.
Success discards the copy. On failure, the subscription can use a consecutive
delivery already received within the budget after backoff. Otherwise it sends a
delayed NAK. Retries share the subscription scheduler.

After exhaustion, further deliveries only transfer the task to `<queue>.dlq`,
even after restart. Luxo acknowledges the original only after JetStream confirms
publication. Failed transfers use exponential `RetryDelay` capped at one minute.

Transfer is at-least-once, not exactly-once: an uncertain publish acknowledgement or
lost original ACK can duplicate the dead letter. Consumers must remain idempotent
using application task identifiers. Queue streams use `DiscardNew`: when an active
capacity limit is reached, new writes are rejected instead of evicting unacknowledged
tasks. Operators must monitor storage and backlog, and must not delete durable
consumers or reset delivery state as a task-recovery shortcut.

#### Finite Float Writer Migration (Under Validation)

`codec.LuxoMarshaler.MarshalLuxo` now returns `([]byte, error)`; rerun `luxo gen` for events and update handwritten implementations. Encoder Float value/field/array writers and ColumnarWriter Float column writers return `error`, rejecting NaN/infinities without committing a partial field or column. `rpc.EncodeParams` also returns `([]byte, error)` and rejects unsupported values instead of dropping parameters. NATS does not publish when marshaling fails; the existing `Emit` error return is unchanged.

Generated model/type `WriteLuxo` and all `WriteColumnar` variants now return `error`; `codec.AppendFixed64` returns `([]byte,error)`, and `ResponseBuf.AppendFloat` returns `error`. Nested events, compiled/native handlers and internal RPC propagate failures. Direct ResponseBuf callers must discard the current output after a write error.

Generated Go row/columnar model codecs and direct JSON/Binary input readers use
`codec.MaxModelDepth` (64): the root object counts as one, list containers do not
add object levels, and JSON fields retain their independent 128-level budget.
Direct Go callers can test `errors.Is(err, codec.ErrModelDepth)`. Public codec
signatures are unchanged; regenerate with the matching core runtime. Declaration
sets without structured fields have a statically proven maximum object depth of
one and retain the direct path. Discarded duplicate values, shared Schema
conversion, all SDKs, complete coverage and performance remain beta acceptance
work.


`codec.ColumnarWriter.Bytes()` now returns `([]byte, error)`. It rejects nonempty zero-column output, invalid record/arena counts, nonpositive field IDs and inconsistent column lengths before touching the output buffer; failures return nil bytes. Callers must check the error. Empty lists retain `00 00 00`, and a selected all-null column remains valid. Call `Reset()` after inconsistent columns or invalid field IDs; generated direct writers already return errors and do not use this buffered helper. This API change does not imply performance acceptance for unmeasured workloads.

Stream encoder callbacks and `StreamPayloadJSON` return `([]byte,error)`; `TypedStream.Send` and `Dispatch*` report failures without sending the failed payload. All five schema Binary-to-JSON converters also return `([]byte,error)`, propagated through HTTP, WebSocket and CLI instead of disguising invalid responses as integers, null or default pagination. Rerun `luxo gen` and update handwritten encoder callbacks; ordinary DSL and native business return types are unchanged.

Native stream handlers now receive generated, strongly typed parameter snapshots and return `error`. Authentication, defaults, and parameter checks complete before the subscription ACK. A normal return drains accepted messages before completion; a business error terminates that subscription with its structured error data. The gateway propagates RPC termination and payload-conversion failures rather than silently ending a void handler. Each subscription has an independent UInt64 identity. SDKs terminate subscriptions on disconnect and leave resubscription to the caller; no replay or continuous delivery is implied. These implemented contracts do not replace final candidate, device, and performance acceptance.

Valid wire bytes, negative zero and finite subnormals are preserved. Checks apply only to fields actually written, without reflection or additional serialization round trips. Cross-SDK revalidation, end-to-end performance acceptance and protocol freeze remain pending. An asynchronous subscriber failure cannot retroactively fail a completed publish, retract previously delivered valid messages, or roll back database writes.

#### Modern Stable Toolchains

The development mainline actively adopts the latest stable toolchains and useful stable language features. It does not maintain old compiler support merely for its own sake. Experimental flags, nightly compilers, and preview APIs are not requirements of released SDKs. Toolchain upgrades do not change wire versions, field IDs, integer precision, or selection semantics.

The current migration targets are Go 1.27.4+, TypeScript 7, Dart 3.13+, and Kotlin 2.4.20; Swift tracks its latest stable compiler line in separately verified SDK changes. Compiler versions and device/runtime deployment targets are separate decisions: a newer Kotlin or Swift compiler does not by itself justify dropping older Android or iOS devices.

The exact Node version for JavaScript development and SDK interoperability is defined in [`.node-version`](../.node-version), shared by TS and Dart Web CI instead of a floating major. Before installing dependencies, `sh scripts/check-node.sh` verifies the actual runtime; Studio's linked build uses the same core script. Old or preview versions, invalid pins, and failed tool invocations stop validation without downloading or installing tools. TS CI also pins pnpm and reports the actual Node, pnpm and TypeScript compiler versions. Node declarations in all three TS packages are build/test-only, with resolved versions pinned by lockfiles; they do not enter browser runtime code. Client/React retain ES2022 output, and the Vite plugin declares its minimum Node requirement separately. Updating development tools does not certify browser or minimum plugin-runtime compatibility.

Dart CI pins both the supported minimum, 3.13.0, and the selected stable version, 3.13.4, in the [workflow](../.github/workflows/test.yml). Both use the same analysis, VM, JavaScript/Wasm, and generated-consumer checks. Startup verification rejects a different compiler version, a preview channel, or a failed tool invocation instead of treating floating `stable` as a reproducible baseline. Updating this exact version neither raises the SDK minimum nor approves performance costs caused by compiler changes.

The Go generator and generated projects move together: database entry points use generic methods `DB.QueryRows[T]`, `DB.QueryRow[T]` and `DB.QueryScalar[T]`, retaining package-level call compatibility over one implementation. Existing `Query[T]`, create/update bases and DataLoader already share generic algorithms; model scanners, field selection and codecs remain schema-specialized. `NativeResolver` keeps concrete signatures because interface methods cannot declare independent type parameters.

#### Checking changes locally

From the core checkout, run `./scripts/check` with Python 3.9+, the project Go toolchain and the tools for the affected packages. It compares staged, unstaged and untracked files with HEAD. No changes means no tests.

| Command | When to use it |
| --- | --- |
| `./scripts/check --plan` | Inspect package reasons and commands before running them. |
| `./scripts/check --run '^TestTransactionResultTypes$'` | Iterate on a matching Go test in affected packages. An empty or entirely skipped selection fails. |
| `./scripts/check --base "$(git merge-base origin/main HEAD)"` | Include changes already committed on the branch. |
| `./scripts/check --all` | Run full Go checks plus affected SDK checks. |

A change to a Go test selects its package. Production changes also select reverse dependencies, test imports and known consumers of generated code. Unrecognized paths expand to full Go checks. Local SDK tests use the installed toolchains. CI and release checks still cover other platforms, performance and packaged consumers.

For eligible Go pull requests, `go-interop` keeps the Go and TypeScript checks and runs generated Dart and Kotlin clients against real services. The two Dart versions exercise VM, JavaScript and Wasm. Kotlin covers direct and gateway requests with both enum revisions. Changes to HTTP, WebSocket, shared codecs, RPC, dependencies, fixtures, workflows or release versions require broader checks. On merge, CI verifies the tested tree, its parents and the required SDK steps before reusing results. New commits supersede earlier runs on the same pull request. Each push to main completes its own required checks.

The optional [pre-commit hook](../scripts/pre-commit) runs `./scripts/check --staged --static` against the index. It never rewrites a dependency file. Inspect an existing hook before replacing it. The hook, `bash scripts/lint.sh` and CI share [check-go.sh](../scripts/check-go.sh). Unformatted files, missing tools, parse errors and complexity above 25 fail the check. When upgrading Go, rebuild the checker with `go install github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0` and inspect it with `go version -m "$(command -v gocyclo)"`.

For a standalone checkout, run `sh scripts/setup-modules.sh .` once to bind candidate modules locally; this is unnecessary when a complete parent workspace already exists. The script refuses to overwrite `go.work` and does not change release manifests. Since `go test ./pkg/...` excludes nested modules, local lint and CI check the CLI, PG, Redis, NATS, and S3 modules separately. Adapter integration tests still require their corresponding service configuration.

On macOS with Colima, the testcontainers cleanup container needs the Docker socket path inside the VM, not the host path.
Verify it with `colima ssh -- test -S /var/run/docker.sock`; if successful, prefix the test command with
`TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock`. Do not disable the cleanup container to bypass mount failures.

Set `LUXO_TEST_DATABASE_URL` to a dedicated PostgreSQL test database to share it with generated consumers. Each consumer creates and drops its own schema. Fixtures with a container fallback still work when the URL is unset. The local lint command and CI give the code generator suite 75 minutes to build and test its consumers. Keep the test database separate from application data.

Dart hints use resolved types at build time for primary-constructor fields, local aliases, nested relations, list/page access and inline callbacks. Cross-file and `part` merging isolates symbols and client libraries. SDK wrappers such as `Selected.value` are not wire fields, and explicit `select` takes precedence. See the [Dart SDK](../packages/dart/README.md#compile-time-field-tracking) for the default output directory and static-analysis boundaries; source analysis never runs on the request path.

Adoption includes generators, generated consumers, build/declaration tools, language-aware field-selection analysis, CI, and documentation, not just manifest edits. Unsupported source syntax must produce a diagnostic, never silently expand field selection. Stable features are adopted where they improve correctness, performance, or maintainability; new syntax alone is not evidence of faster runtime code. Reflection and generic hot-path serialization remain prohibited.

Lock exact resolved tools for reproducible builds and record them in release evidence. CI verifies the supported minimum and current stable toolchain where different; previews belong in separate scheduled compatibility checks. Compare baseline and candidate on the same toolchain, and separately measure compiler upgrades on unchanged code. Do not reset performance baselines to hide regressions. Published artifacts keep their recorded requirements; increasing a released package's minimum compiler requires an explicit compatibility review, version decision, and migration notes, never a silent maintenance update.

References: [Go 1.27](https://go.dev/doc/go1.27), [Dart 3.13](https://dart.dev/blog/announcing-dart-3-13), [TypeScript 7](https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/).

#### Performance Blocking and Approved Feature Costs

Pull requests sample affected benchmarks and block on confirmed increases in
allocations or bytes per operation. Shared-runner timing is diagnostic. Before
merging a change to a critical path, run strict qualification on that path. Before
release, run the full benchmark matrix against the recorded baseline.

Each revision uses at least 10 samples. Strict qualification repeats significant
timing increases above 5% and significant allocation increases. A second group
must confirm the regression. When the baseline is zero and benchstat displays
`?`, the gate evaluates the absolute increase. Invalid or incomplete samples fail
validation. Raw samples and results are retained for 14 days. The [Tests workflow](../.github/workflows/test.yml) defines the Go race, fuzz, and integration commands.

[Approved feature costs](../scripts/benchgate/approved-costs.json) identify the exact
baseline, package, benchmark, and approved absolute limits. Both sample groups
must fit those limits. A change of baseline, a different metric, or a larger
budget requires separate approval. Verify actual requests and SDK consumers as
part of release acceptance.

## AI-Native by Design

The [Luxo Skill](#agent-skill) gives coding agents the commands for working from
a `.luxo` schema, regenerating Go and SDK code, and verifying a running backend.
The compiler checks types, nullability, and exhaustive matches. Run the generated
client and database checks for the behavior you change.

## Roadmap

### Phase 1 — Compiler ✅

The compiler and language server provide type checking, null-safety analysis, diagnostics, completion, and editor navigation. [VS Code extension](../editors/vscode/README.md)

### Phase 2 — Codegen + Runtime ✅

Luxo generates Go entries, CRUD, typed SQL, batched relation loading, migrations, and deployment files. [Quick Start](#quick-start) · [PostgreSQL migrations](#postgresql-migrations)

### Phase 3 — Multi-service + Binary ✅

Luvia routes HTTP, WebSocket, and native RPC. Generated gateways, module services, schema export, and federation share the same schema contract. [Architecture](#architecture) · [Real-time streams](#real-time-streams)

### Phase 4 — Client SDK ✅

[TypeScript](../packages/client/README.md), [Dart](../packages/dart/README.md), [Kotlin](../packages/kotlin/README.md), and [Swift](https://github.com/light-speak/luxo-swift) have generated clients. TypeScript also has [React](../packages/react/README.md) and [Vite](../packages/vite-plugin/README.md) packages.

### Phase 5 — Production + Ecosystem (In Progress)

Compose and Helm generation are available. Luxo Studio is in development. HTTP/3, an MCP server, and luxo-ai remain planned.

## Contributing

Luxo is in early development. Contributions, ideas, and feedback are welcome.

## License

Apache-2.0 · Copyright 2026 light-speak
