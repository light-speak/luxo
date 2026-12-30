# Luxo 参考手册

[项目首页](../README_CN.md) · [English](reference.md)

本手册跟随 `main` 更新。参见 [Beta.3 升级说明](releases/1.0.0-beta.3.zh.md)和 [Beta.2 版本手册](https://github.com/light-speak/luxo/blob/v1.0.0-beta.2/docs/reference.zh.md)。

## 为什么叫 "Luxo"？

名称取自拉丁语 `lux`（光）和 `origin`（起源）。同一份 `.luxo` 源文件定义数据库模型、服务和客户端。

## Luxo 是什么？

Luxo 是一门 **Schema-first 的编译型后端语言与平台**。它把 `.luxo` 编译为 Go 服务、数据库访问、迁移、类型化 SDK 元数据和部署入口。Luvia 基于同一份 Schema，通过 HTTP、WebSocket 和原生 RPC 提供统一的 JSON 与 Luxo Binary 能力。

Luxo 的目标是统一通常分散在 REST、GraphQL、gRPC、ORM 和手写客户端胶水中的工作。当前已实现的数据库后端是 PostgreSQL；MySQL、SQLite、MongoDB 仍是规划目标。

生成器按所选方言在生成阶段转义 SQL 标识符，覆盖迁移和回滚；Schema 字段名、扫描标签保持原名。生成的 Go 字段常量包含 SQL 令牌，可直接传给查询构造器；手写 `lux.Dialect` 实现需补齐 `QuoteIdentifier(name string) string`、`ValidateIdentifier(name string) error`、`GeneratedIdentifier(name string) string`、`UniqueConstraintName(table, column string) string` 和 `RenameUnique(table, oldColumn, newColumn string) string`。显式底层 SQL 表达式仍由调用方负责，不能把表达式整体当作标识符转义。这改变生成的 Go SQL 令牌，不改变 SDK 协议编号。 `codegen.GenerateMigrationSQL` 返回 `(up, down string, err error)`，在输出 SQL 前拒绝非法元数据，调用方必须传播错误。`codegen.Diff` 同样返回 `([]DiffOp, error)`。PG 原始表／列名须在 63 字节以内；自动索引／唯一约束名超限时使用保留完整 UTF-8 字符的确定性前缀和哈希后缀。改名计划按字段身份处理链、环和腾空名称的复用；不支持的表身份或主键／自增属性变更要求显式迁移。

PostgreSQL 将 `Duration` 保存为整微秒 `INTERVAL`。不能精确保留的写入在执行语句前返回 `pg.ErrDurationPrecision`，覆盖可空／列表参数及 SQL 改写后的最终参数，生成的 Create／Update 和事务传播该错误。JSON／Binary 的 `Duration` 仍保留完整 Int64 纳秒范围；不自动迁移已有列或舍入数值。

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

一份源定义驱动服务端、数据库层、迁移、Schema 与 SDK 契约。

## 为什么不用...

Luxo 从同一份 Schema 生成客户端、类型化错误处理和部署入口，字段选择贯穿到 SQL。用法见[语言特性](#语言特性)，生成的组件见[架构](#架构)。

## 性能实测

[性能报告](benchmarks.md)收录 Go RPC、PostgreSQL、SDK 和浏览器结果，以及测试条件和复现步骤。

## 语言特性

Luxo 是后端编程语言，不只是 Schema DSL。标量类型包括 `Int`、`Float`、`String`、`Boolean`、`DateTime`、`Duration`、`UUID`、`Decimal`、`Bytes`、`JSON`；泛型运行时类型包括 `Result<T>`、`Channel<T>`、`Page<T>`、`Cursor<T>`。Luxo 编译到 Go。

DateTime 在 JSON 和 Binary 中都保留纳秒。JSON 要求带时区的 RFC3339、最多 9 位小数及 UTC 年份0000～9999。Binary 写入向下取整的 Unix 秒与非负纳秒。超精度或越界直接报错。服务与 SDK 要配套重新生成，数据库存储精度和性能单独验收。

`time.now()` 和 `now()` 返回当前时间，`today()` 返回 UTC 当日零点。
`time.parse(str, layout)` 按 Go 布局解析为 `DateTime`。文本省略时区时按 UTC
解析，有数字偏移时在本地值中保留该偏移。Go 布局解析会把超出的秒小数位截断到纳秒，
传输时仍须满足 JSON 和 Binary 的 DateTime 取值范围。解析失败返回 `BadRequest`。
`time.since(t)` 和 `time.until(t)` 返回以纳秒计的有符号 `Duration`，超出范围时返回错误。

`DateTime` 的 `format(layout)` 使用值当前的时区。`add(duration)` 和
`sub(duration)` 移动时刻，`before(other)` 和 `after(other)` 比较时刻。
`year`、`month`、`day`、`hour`、`minute`、`second` 和 `unix` 返回 `Int`，
其中 `unix` 为 Unix 纪元秒数。可空值通过 `?.` 访问成员。

若登录身份存有非空的 `expiresAt: DateTime`，API 可以声明
`@auth(permission: { time.now().before(my.expiresAt) })`。权限条件也支持内建的
`now()` 和 `today()`，同名自定义函数不能替代内建函数。到期、身份字段无效或时间运算失败时拒绝请求。
若身份中保存的是可空的 `reviewedAt: DateTime?`，`@visible(my.reviewedAt == null)`
仅在值明确为 `null` 时展示该字段。缺失或格式错误时隐藏。两种条件都不会读取被短路跳过的分支。

`Int` 可以通过 `days`、`hours`、`minutes`、`seconds` 和 `milliseconds` 表示时长。
`stamp.add(7.days)` 会增加整整 168 小时，也可以用整型变量写成 `stamp.add(n.days)`。
业务代码可比较两个非空时长，例如 `time.until(deadline) > 0.seconds`。
SQL 时长列支持等值筛选，暂不支持范围比较。

PostgreSQL 使用原生 `timestamptz` 保存 `DateTime`，精度为微秒；亚微秒部分在此存储边界截断。生成的 Create／CreateMany 结果及后续 API 读取返回实际保存值，JSON／Binary 传输仍保留纳秒。参见 [PostgreSQL 时间类型](https://www.postgresql.org/docs/16/datatype-datetime.html)。

### 字段约束

单列唯一约束直接写在字段上，例如 `email: String @unique`。要允许一个账户加入多个团队，同时禁止重复加入同一团队，把 `@unique` 写在模型上。

```luxo
model Membership @unique(fields: [accountId, teamId]) {
  id: Int @id @auto
  accountId: Int
  teamId: Int
}
```

联合唯一约束至少需要两个不同的持久化标量或枚举字段。关系、计算字段、列表和 `@encrypt` 字段不能参与。PostgreSQL 会按声明顺序为约束建立唯一索引。实际存储类型为 PostgreSQL `POINT` 的列不能用于主键、唯一约束或默认 B-tree 索引。

普通的 `@index(fields: [accountId, teamId])` 允许重复组合。如果每个组合都必须唯一，请用非空字段。PostgreSQL 默认允许含 `NULL` 的组合重复，软删除的记录仍占用原组合。

用 `luxo migrate diff` 生成迁移，检查 SQL 后执行 `luxo migrate up` 和 `luxo migrate verify`。如果已有重复组合，迁移会失败并保留原数据。确认如何处理重复记录后再重试。

全文检索注解 `@search` 适用于 `String` 和 `String?` 字段。字符串列表不支持这种索引。

`@auto` 只接受没有显式默认值的 `Int`、`UUID` 或 `UUID?`。字符串需要默认值时直接写默认值，生成的写入代码会先校验它。

`@auto` 负责生成值。即使字段名为 `id`，也要用 `@id` 或 `@serial` 声明主键。按位置调用 `find` 和 `load`、跨模块扩展、实例的 `update`、`delete` 和 `save` 都需要主键。无主键模型仍可按字段名查询、创建记录，或使用 `@crud(only: [list, create])`。给已有表加主键前，先排查重复值和空值。

限制写入行数或跳过一部分行时也需要主键。编译器会拦截能确定的错误，数据库适配器会在写入前核对最终范围，包括运行时计算的偏移量。跨模块读取用 `load`，写入通过模型所属模块提供的服务执行。

`@crud` 默认生成 `get`、`list`、`create`、`update`、`delete` 和 `deleteMany`。`only:` 和 `except:` 二选一，列表中的操作名不加引号。例如 `@crud(except: [delete, deleteMany])` 会同时关掉单条和批量删除。重复或未知的操作名会使编译失败。

Luxo 在 `@beforeSave` 执行后、哈希或加密前校验业务值。例如钩子把 `10` 改成 `11`，`@range(0, 10)` 会拒绝这次写入。自动 CRUD、自定义 Luxo 写入、Go 类型化构建器、`save()` 和 `createMany()` 遵循同一规则。批量提交时只要有一行不合法，整批都不会发给数据库。创建时实际使用的默认值也会校验。更新省略的字段保持不变，可空字段显式传 `null` 时跳过标量检查。

`@visible`、`@transform` 和 `@beforeSave` 可以调用同模块内定义的函数。这些表达式及其调用的函数在没有应用上下文的情况下运行。编译器会拒绝调用链中的数据库操作、`@native` 和 `@service` 调用、事务、`await` 和事件发布。

非空列表的所选字段全部被 `@visible` 排除时，接口返回 `Forbidden`（HTTP 403）。

- `score: Int? @range(0, 100)` 接受两个端点。按顺序写两个不带参数名的数值字面量，下界可以等于上界。`Int` 只接受整数端点，`Float` 也接受小数端点，写入 NaN 会被拒绝。数据库自增整数不能用 `@range`。
- `@notBlank` 拒绝空白文本，`@minLength` 和 `@maxLength` 按 UTF-8 字节数计算。`@pattern` 使用 Go 正则表达式。`@email` 只检查是否同时包含 `@` 和 `.`。

这些检查由生成的写入代码执行，不创建数据库约束，也不涵盖任意 `type` 参数或手写 SQL。带校验的模型使用 `SetScore` 这类 Go 类型化方法赋值。赋值失败后要重新创建构建器，再次赋值不能清除原错误。

单列 `@index`、`@unique` 和 `@brin` 声明在所属模块的模型持久化字段上。模型继承字段时会保留这些注解。`extend` 字段用于投影已有字段，不能声明这些索引或约束。

限长文本列使用 `code: String @varchar(26)`，原生 UUID 列使用 `traceId: UUID`。编译器会拒绝持久化字段上的 `@length` 和 `@uuid`。

### 模型关系

Luxo 根据模型名和主键推断关系键。显式指定时写 `@by(localField -> targetField)`。左侧字段属于声明关系的模型，右侧字段属于目标模型。两侧必须是类型相同的持久化标量字段，支持 `Int`、`String` 和 `UUID`。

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

迁移旧声明时，把 `@by(id, authorId)` 改为 `@by(authorId -> id)`。旧的单参数写法如 `@by(authorId)`，需在左侧补上声明关系的模型主键，例如 `@by(id -> authorId)`。

要让账户直接返回团队列表，在 `Account` 上写 `teams: [Team] @via(memberships.team)`。[完整示例](../editors/vscode/examples/membership/origin/main/membership.luxo)中，`memberships` 是账户的成员关系列表，`team` 是每条成员关系指向的单个团队。两段都必须是同一模块内可公开访问的直接关系。

`@via` 增加可选字段，数据库不增加列。选中时按两层关系计算深度。找不到目标时跳过。示例用 `@unique` 限制每个组合只有一条记录。去掉该约束后，重复关系会产生重复结果，顺序不保证。需要角色等中间表字段时，直接选择 `memberships`。

同模块的 `extend` 可以增加关系，或按原类型引用已有字段。引用已有或继承的关系时，可以省略 `@by`。如果写了 `@by`，两侧字段必须与原声明显式指定的一致。`@via`、存储列和主键都写在模型上。

跨模块取关联数据时，网关按所属模型声明的主键匹配，即使另有字段叫 `id` 也一样。这个主键必须公开且原样传递，不能隐藏、脱敏或转换。

### 空安全

```luxo
val user = User.find(id: 1)                   // User（找不到时抛出 NotFound）
val maybe = User.where(name == "Lin").first() // User?（可空）
val name = maybe?.name                        // 安全访问
val sure = maybe ?: throw error.not_found
```

`value ?: fallback` 仅在 `value` 为空时求值右侧。`value ?: throw error.NotFound` 遵循同一规则，
非空的 `Boolean?` 即使是 `false` 也会通过守卫。

布尔条件使用显式 `if`。`blocked !: throw ...` 改写为 `if blocked { throw ... }`。
当 `allowed` 的类型是 `Boolean` 时，`allowed ?: throw ...` 改写为 `if !allowed { throw ... }`。

`?:` 与 `&&`、`||`、相等或大小比较、`in` 或 `is` 混写时，必须用括号明确分组。
例如 `(maybeEnabled ?: false) && hasAccess` 或 `maybeEnabled ?: (enabled && hasAccess)`。
算术运算照常按优先级求值，`maybeCount ?: base + 1` 的缺省值是 `base + 1`。

`?.let` 只在接收者有值时执行，块内的 `it` 已排除空值。下例中，未传值或传入无效数字会得到 10。
输入 `"0"` 能成功转换，经过 `clampInt` 后得到 1。

```luxo
fn readLimit(raw: String?): Int {
  val number = raw?.let { convert.tryInt(it) } ?: 10
  return math.clampInt(number, 1, 100)
}
```

转换失败时，`convert.tryInt`、`convert.tryFloat` 返回 `null`，`convert.toInt`、`convert.toFloat` 传播错误。
`math`、`convert`、`json.valid`、`json.rawMessage` 使用位置参数。

读取字符串属性写 `text.length`，调用方法要带括号，例如 `text.trim()` 和 `text.lowercase()`。
命名参数使用声明中的名称，例如 `text.split(sep: ",")`。
字符串转换方法返回 `Result`，可用 `text.toInt()?` 或 `text.toFloat()?` 传播转换错误。

### 模式匹配 — `when`

`when` 取代 if/else 多分支逻辑：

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

有限类型可通过显式分支穷举。`Boolean` 覆盖 `true` 和 `false`，枚举覆盖每个枚举常量，密封类型
覆盖每个变体。可空主体还需覆盖 `null`。动态表达式可用于匹配，其值由运行时决定。使用 `else`
覆盖剩余情况，包括开放类型和无主体的 `when`。

条件按顺序求值，匹配后停止。`else` 必须放在最后。编译器会拒绝重复的字面量分支，包括写法不同但数值相同的常量。
前一分支使用单行值时，新分支的括号条件或负数字面量可以另起一行。

### Result 类型 + `?` 操作符

错误用 `?` 传播 — 不需要 try/catch，不需要 async/await 传染。

```luxo
fn loadUser(id: Int): Result<User> @native

api getUser(id: Int): User {
  loadUser(id)?                      // 成功时解包，失败时传播 error
}
```

`Result<T>` 是 Go-backed native 函数的 ABI。公开 API 声明的是响应 payload 类型（上例为 `User`）；传输错误使用统一的结构化错误 envelope。

### 编译函数与 Native 边界

编译器拒绝 `middleware` 声明，包括标了 `@native` 的中间件。
早期预览版接受这些声明，但运行时没有执行。需要鉴权时在 API 上写 `@auth`，
其他共享逻辑请显式调用函数。

普通函数会编译成模块内可直接调用的 Go 方法。它既能调用其他编译函数，也能通过 `@native` 进入 Go 实现；两条路径都不使用反射或运行时名称查找。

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
  recordRelease(projectId)             // Go error 自动传播
  verifyRelease(projectId)? && normalized >= 80
}
```

位置参数写在命名参数之前。命名参数在编译期按声明匹配，默认值必须是类型匹配的编译期常量；未知参数、重复参数、缺少必填参数和类型不匹配都会在语义分析阶段阻止生成。
有返回值的 native 函数使用 `Result<T>` 和显式 `?`；无返回值的 native 函数降级为 Go `error`，失败会自动传播。
把 `...values: T` 放在参数末尾，不设默认值。调用时每个参数的类型为 `T`，函数体内的 `values` 为 `[T]`。元素类型必须非空且不能是列表。普通函数与 `@native` 函数生成相同的 Go 可变参数签名。公开 API 和 `@service` 使用显式列表 `[T]`，整个列表对应一个参数编号。

`await` 中的每个结果对应一个变量名。如果多个名字绑定同一个结果，编译器会提醒该表达式只执行一次。块内的局部声明不增加结果个数。

### 并发 — 没有 async/await 传染

```luxo
// 所有调用看起来都是同步的 — Go runtime 自动调度
val user = fetchUser(1)              // 不需要 await

// 并发执行 — 只在需要时用
val (user, posts) = await {
  fetchUser(1)                       // 同时跑
  fetchPosts(1)                      // 同时跑
}

// 启动后台任务
async {
  sendEmail(user.email, "Welcome!")
}

// Channel — 编译到 Go channel
val ch = Channel<Int>(10)
ch <- 42                             // 发送
val value = <-ch                     // 接收
```

### 事务

`transaction { ... }` 可以作为语句执行。用作表达式时，块末尾可以写表达式或 `return 表达式`。两种写法都在提交成功后交出结果，嵌套事务则要等保存点释放。提前 `return` 会报编译错误。块内操作或提交失败时，调用方只会收到错误。

在哪个事务里执行查询，就在哪个事务里构建查询。可以从外部传入 `id`，
再在块内调用 `Item.where(id: id)`。查询构建器绑定创建时的数据库上下文，
不能带入另一个事务、嵌套事务或 `async` 块。返回结果或使用 `yield` 前要先执行查询。
构建查询时用 `.` 连接方法。取得可空结果后才能用 `?.`，例如 `Item.where(id: id).first()?.id`。

### yield — for 循环作为表达式

```luxo
val found = for item in items {
  if item.special { yield item }     // 退出循环并返回值
}
// found: Item? — yield 的值，未找到则 null
```

### 变量 — `val` + `var`

```luxo
val name = "不可变"                   // 不可变（全局 + 局部）
var count = 0                        // 可变（仅限局部）
count += 1
```

### 集合操作

```luxo
val total = items.sumOf { it.price * it.quantity }
val active = users.filter { it.status == "active" }
val names = users.map { it.name }.joinToString(", ")
val vip = users.any { it.role == Role.VIP }
```

### 批量创建

```luxo
model Tag @noTime {
  id: Int @id @auto @serial
  name: String @unique
}

api addTags(records: [Tag]): [Tag] {
  return Tag.createMany(records)
}
```

传入一个同模型的列表。空列表不发 SQL。服务先逐行准备字段，PostgreSQL 适配器在首次写入前检查 Duration 精度、Decimal 范围等绑定值。列表含空行、字段处理或绑定校验失败，或违反数据库约束时，整批失败。

PostgreSQL 扩展协议每条语句最多绑定 65,535 个参数。限额内执行一条多行 `INSERT`，超限时在同一事务内分批写入。已有事务时，整批共用一个保存点。每行绑定 16 个值时，4,096 行会分成 4,095 行和 1 行。最后一行失败时，两条语句插入的行都会回滚。语句级触发器和即时约束按语句执行，插入期间取得的序列值仍可能在回滚后留下间隔。使用简单协议的连接执行一条多行 `INSERT`。

创建时，省略的字段采用声明的默认值，显式传入的 `0`、`false`、空字符串和允许的 `null` 都会保留。必填字段缺失时，整批在写入前失败。服务生成自增主键并填充内部默认值。必填隐藏字段需要由服务端赋值。用原生 Go 直接构造模型时，请填全可写字段，结构体零值也算显式赋值。

### API 定义 — 三个层级

先在项目的 `luxo.cache.json` 中显式声明缓存行为：

```json
{"version":1,"policies":{"userPreview":{"mode":"ttl","ttl":"1m","scope":"private"}}}
```

Beta 支持显式 TTL 响应缓存，不提供自动写入失效。TTL 从缓存填充后计时，
不保证底层数据库快照的年龄；必须读取最新数据的决策查询不启用缓存。
结果按已验证身份隔离，启动时必须显式配置后端、部署命名空间和有界回源。
`invalidation` 模式直接报错，不会静默转换为 TTL。
旧的 `cache.BuildKey`、`BuildKeyRaw` 和 `InvalidatePrefix` 工具已移除。
生成的响应缓存统一使用已配置策略及其隔离键路径；手写应用缓存通过 `cache.Cache`
后端接口定义自己的键，不复用旧动态工具。

生成前设置 `LUXO_CACHE_BACKEND=memory`，把下面的声明放进 `origin/main.luxo`。
`User` 声明了 `@withAuth`，创建用户后可直接调用 `user.createToken`。
启动前配置 `JWT_SECRET` 和[缓存环境变量](../pkg/lux/api/response_cache_env.go)，
并注册 `oauthLogin` 的 Go 实现。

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

// 1. 零代码 — 框架自动生成
api getUserById(id: Int): User @cache(policy: "userPreview")

// 2. 带逻辑 — 用 Luxo 写
api register(input: RegisterInput): AuthResult {
  if input.password.length < 8 { throw PasswordTooShort }
  val user = User.create(name: input.name, email: input.email, password: input.password)
  val token = user.createToken(expires: 7d)
  AuthResult { token, user }         // 简写 — 字段名 = 变量名
}

// 3. 复杂逻辑 — 用 Go 写
api oauthLogin(provider: String, code: String): AuthResult @native
```

### 模块

`origin/catalog.luxo` 定义 `catalog` 模块，`origin/catalog/` 内同一层的源码也属于该模块。共享声明放在 `common`，跨模块读取模型字段时用 `extend` 声明投影。

编译器读取 `origin/` 下的源码和下一层模块目录里的源码。如果 `origin/` 里有常规文件 `go.mod`、`luxo.lock` 或 `luxo.cache.json`，那么 `origin/origin/` 属于另一个项目。没有这些标记时，它是名为 `origin` 的模块。编辑器的契约检查和 `luxo changes` 遵循同一规则，比较 Git 版本时分别读取各自修订中的标记。

解析器识别 `use` 语法，模块解析和代码生成不据此导入声明或标准库。HTTP 调用由 Go `@native` 实现。

### 当前用户 — `my`

无体 API 沿用自动 CRUD 处理器时，可以添加 `@rateLimit` 等路由设置。参数名、
类型、可空性和返回类型须与处理器一致。创建接口要包含必填参数。即使模型字段默认值
为 `1d`，声明中的 `delay: Duration` 仍然必填。允许省略时，写出与模型等值的默认值
`delay: Duration = 1d`。完全自动生成的更新接口只要求主键，省略的字段保持原值。
重声明更新接口时，列出的字段均为必填，可空字段允许显式传 `null`。

重声明自动列表时写上 `@paginate`。例如 `api listParcels(): [Parcel] @paginate`
保留 `Parcel @crud` 声明的筛选和排序，加 `@rateLimit` 也一样。如果能从名称推导出
同一个列表，编译器也可以补齐分页。

自动 CRUD 的共用权限在模型上声明。只能使用自动 CRUD 处理器的声明不能添加
`@auth`、`@scope` 或 `@cache`。名称推导的查询如果自带这些指令，会使用独立的处理器，
不继承自动列表的筛选和排序。推导处理器默认沿用模型权限。API 上的 `@auth` 会替代模型权限，
包括模型的 `own:` 行过滤。如需同时保留归属限制，在查询中显式添加归属条件。
需要定制签名、更新默认值、过滤条件或权限时，显式实现 API。

```luxo
api createPost(title: String): Post @auth {
  val post = Post.create(title: title, authorId: my.id)
  post
}
```

### 事件 — `event` / `emit` / `on`

```luxo
type OrderSnapshot { id: Int }
event OrderCreated(order: OrderSnapshot, userId: Int) // 类型化事件声明

api placeOrder(id: Int): Order @auth {
  val order = Order.create(userId: my.id)
  emit OrderCreated(order: OrderSnapshot { id: order.id }, userId: my.id) // 类型化 emit
  order
}

on OrderCreated { order ->                       // 事件监听
  "order created".i                              // .i = info 日志
}
```

事件载荷使用显式 `type` 快照，不能引用数据库 `model` 或 `extend`，嵌套字段和列表
也遵守此规则。发布者明确选择事件字段，数据库模型新增字段不会自动扩大事件内容。
每条对象路径最多嵌套64层`type`：第一个type为第1层，事件封装和列表容器不计层数。
内存发布、网络编码与解码统一拒绝超深对象及native循环引用，返回
`event.ErrSnapshotDepth`，不截断内容。发布端与消费端须一起重新生成，合法wire字节不变。

### 调试链 — `.d`

```luxo
val user = User.find(id: 1).d        // .d 打印并返回自身
```

查询只读取部分列时，模型日志将未读取的列标为 `<unloaded>`。
实际读到的 `0`、`false` 和 `null` 会原样显示，受保护字段仍显示
`<redacted>`。打印模型不会让 SQL 多查列。

### 关联聚合字段

如果列表关系 `lines` 上有整数列 `qty`，可在父模型声明
`val total: Int get @sum(lines.qty)`。即使客户端只选了 `id`，函数读取
`row.total` 时仍会计算总量。只请求计数时会跳过同一关系上的其他聚合。
列表查询按关联键在 SQL 中分组计算。

先用 `val before = row.total` 记下总量，再删除最后一行，同时返回 `before` 和
`row`，前者保留原值，后者选出的总量为零。把模型嵌在返回类型中也一样。
直接构造模型并显式填齐所有聚合值时，结果保留这些值。自定义本地加载回调
需要返回选中的存储字段，包括自动补入的 `@by` 本地键。Luxo 在行副本上计算聚合。

### 查询顺序与行数限制

数据库先筛选和排序，再跳过 `offset` 行，
最后最多取 `limit` 行。参数值固定时，两个调用交换顺序不影响结果。
要稳定选中同一批记录，请用能唯一确定顺序的排序键。
普通查询重复设置 `limit` 或 `offset` 时，同一项以后一次为准。

三条记录的分数为 2、3、5 时，`Job.orderBy(score.desc).offset(1).limit(1).sum(score)`
返回 3。普通查询的 `count()`、`exists()` 和数值聚合都按截取后的记录计算。
分页接口的总数仍包含筛选后的全部记录。

读取时，省略 `limit` 表示不限行数，`limit(0)` 返回空。负数限制或偏移会报错。
写入时，显式指定的 `limit` 必须为正数。

在 PostgreSQL 查询中，`==` 和 `!=` 按字节内容比较存储的 `Bytes`，按 JSONB
相等规则比较存储的 `JSON`。命名筛选使用同样的相等规则。显式 `null` 或可空参数
的空值在相等条件中生成 `IS NULL`，在不等条件中生成 `IS NOT NULL`。空字节和
JSON 文档 `null` 都是具体值。列表字段上的 SQL 条件比较会在编译期报错。

对可空的 `Boolean?` 列，`where(approved)` 只选真，`where(!approved)` 只选假。
两者都排除 SQL NULL，查空值用 `where(approved == null)`。
`where(score > minimum)` 允许列为空，但 `minimum` 必须非空。分数为空的行不匹配。

### 字段选择 — 贯穿全链路

用本页开头的 `User @crud` 生成 `getUser`。一次调用即可读取用户名、邮箱和每篇关联帖子的标题。

```ts
const user = await client.getUser({ id: 1n, $select: 'name,email,posts{title}' })
```

自定义查询直接写 `.first()`、`.all()` 或 `find` 系列方法。编译器根据客户端请求、
后端逻辑、主键和关联关系推导所需列。同一个查询构建器用两次，分别推导。

`find` 系列方法的参数按源码从左到右各求值一次。复用构建器时，筛选、排序、
限制和偏移也会用于该构建器上的后续操作。推导的列只用于本次读取。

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

客户端调用 `readArticle` 只要 `id` 时，SQL 会读取 `id` 和判断要用的 `status`。
找到已发布文章后，客户端只收到 `id`。

普通查询请删掉 `.select()`。不改变后续操作语义时，编辑器会提供一键移除。
复用查询构建器时，把 `val q = Article.select()` 改为 `val q = Article.where()`。
`.select(name)` 也不再接受。分组查询仍用 `groupBy { ... }.select { ... }` 定义聚合结果。
客户端 SDK 的字段选择保持不变。

把模型传给 `@native` 可能需要读取全部存储列。编译器看不到原生实现，编辑器会给出警告。
如果函数只需要标题，把参数改成 `String`，调用时传 `article.title` 即可。

`listArticles` 的列表和总数都受 `@scope(published)` 限制。

#### 名称推导查询

按名称推导的接口将查询参数绑定到名称中的 `By` 条件。显式声明参数时，按条件顺序
提供所有参数，类型须与推导结果一致。`Between` 接收两个值，`In` 接收一个列表，
`True` 和 `IsNull` 不接收参数。推导出同名参数时，显式声明不同的参数名。
分页列表保留 `page` 和 `pageSize`。`OrderBy` 只用于列表查询。`Top` 和
`First` 后须使用正数，例如 `listTop5Articles` 最多返回五条，不分页。
`IgnoreCase` 忽略大小写，按字面匹配 `%` 和 `_`。模式匹配用 `Like` 或 `NotLike`。

名称推导的删除接口须有 `By` 条件，或使用带过滤或正数上限的作用域。单靠排序、
偏移量或编译器能判定恒真的条件（如 `!(id in [])`、`!(1 is String)`）无法限制
删除范围。动态条件仍有可能匹配所有行。确实需要无范围删除时，显式编写函数体。
`api deleteArticleById` 按 `id` 列过滤，返回 `Int` 类型的删除行数，无匹配时
返回 `NotFound`。由 `@crud` 直接生成的 `deleteArticle` 按主键删除。

名称推导接口查询所属服务拥有的模型。读取通过 `extend` 投影的其他服务模型时，
编写显式处理器，在校验权限后调用 `Model.load(id)`。其他查询或写入应调用模型
所属服务开放的 API 或 `@service` 函数。

#### 查询作用域

`@scope` 过滤同一模型的直接查询。指令中填写作用域名称，带参数的过滤写在
`.where(...)` 中。同一模型上的作用域名称须唯一，每个推导接口只能引用同一作用域
一次。显式实现须声明返回类型。返回模型或模型列表时须直接查询该模型，返回其他
类型时须能从直接查询中确定唯一模型。其他模型和辅助函数内的查询使用各自的过滤条件。
读取目标模型时使用带过滤的查询，写入可用 `Article.where(id: id).update(title: title)`。
编译器会拒绝对目标模型调用 `load` 或实例的 `update`、`delete`、`save`。
作用域过滤查询，插入时自行校验。

`limit` 和 `offset` 各由一处设置。分页提供两项，推导的 `get` 和定长列表
提供上限。推导的 `count` 和 `exists` 使用所有匹配行，拒绝作用域设置上限或偏移量。
作用域和直接查询的窗口冲突时，编译器会报错。

在 `.where(id == id)` 里，左边的 `id` 是模型字段，右边的 `id` 取自调用处。
这种写法把 `it` 留给当前行。如果参数也叫 `it`，请给当前行起名，
写成 `Article.where { row -> row.id == it }`。

条件更新写 `.where(...).update(字段: 值)`，只给可写字段赋值，每个字段只写一次。
批量删除用 `.deleteMany(where: ...)`，直接对模型声明调用 `.delete()` 会报错。

#### 客户端字段选择

所有返回结构化数据的公开 API 都必须携带非空 `$select`；缺少字段选择是协议错误，不会
隐式退化为全字段查询。Vite 分析器会为生成客户端的普通请求和流式订阅回调在编译期
自动注入选择；动态或逃逸用法会生成显式的安全投影，直接使用底层 transport 时则必须
自行传入 `$select`。显式选择返回
`Foo<true>`，精确保留未选择、已选择且为 `null`、已选择且有值三种状态。输入 DTO 保持
严格；同一个 Schema 类型同时用于输入和输出时，codegen 分别生成 `Foo` 和 `FooInput`。

嵌套 `type` 输入中的 `count: Int?` 必须传，可以传 `null`。改成 `count: Int? = 9` 后，
省略就用 `9`，传 `null` 或 `0` 都保留原值。生成的模型输入以 Schema 中的 `hasDefault`
标记可省略的字段。局部保存时，省略的列保持原值，显式传 `null` 可以清空可空列。
其他函数使用 `save()` 不会放宽完整输入的必填要求。

以 [`DefaultProbe`](../tests/sdk-interop/schema.luxo) 为例，省略 `count` 会得到默认值 9。下面四种写法都显式传入空值。

| 生成客户端 | 输入 |
| --- | --- |
| [TypeScript](../packages/vite-plugin/src/fixtures/go-consumer.ts.txt) | `{ encoder: null, count: null }` |
| [Dart](../packages/dart/test/fixtures/go_consumer.dart.txt) | `DefaultProbeInput(encoder: null, count: const sdk.LuxoOptional.present(null))` |
| [Kotlin](../tests/sdk-interop/kotlin/src/main/kotlin/app/GoProtocolConsumer.kt) | `DefaultProbeInput(encoder = null, count = LuxoOptional.Present(null))` |
| [Swift](../tests/sdk-interop/swift/Consumer.swift.txt) | `DefaultProbeInput(encoder: nil, count: .present(nil))` |

### 实时流

事件载荷使用显式快照。鉴权示例使用应用中已声明的`User`认证主体。

[实时流 API 示例](../README_CN.md#实时流)

## 快速开始

准备一个正在运行的 PostgreSQL 实例。

Beta.3 的模块标签可用时，按以下命令安装。未打标签时，[从源码构建 CLI](../.agents/skills/luxo/references/quick-start.md#find-a-matching-cli) 并跳过下面的安装代码块，在新建的 `my-app` 内[绑定本地核心与 PostgreSQL 模块](../.agents/skills/luxo/references/quick-start.md#run-a-new-application) 后再执行 `go mod tidy`。

在 Bash 中安装后，确认版本为 `1.0.0-beta.3` 再创建项目。

```bash
go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.3
luxo_bin="$(go env GOBIN)"
if [ -z "$luxo_bin" ]; then
  gopath="$(go env GOPATH)"
  luxo_bin="${gopath%%:*}/bin"
fi
export PATH="$luxo_bin:$PATH"
luxo --version
```

在空目录下创建应用。

```bash
luxo init my-app
cd my-app
luxo add user
cp .env.example .env
```

修改 `.env` 里的 `DATABASE_*` 连接配置。默认启用 `AUTO_MIGRATE=true`，
所用角色须能连接 `postgres` 数据库，在目标库不存在时创建它，并执行迁移。

```bash
luxo gen
luxo migrate diff initial
go mod tidy
luxo run
```

`luxo migrate diff initial` 根据 `origin/` 生成初始迁移。启动应用前检查迁移 SQL。
`go mod tidy` 解析生成代码的依赖，并在首次构建前写入校验和。

CLI 和各适配器是独立的 Go 模块，请与核心使用同一版本。
在 `luxo gen` 前选好后端，切换后须重新生成和构建。
例如使用 NATS 时，添加 `github.com/light-speak/luxo/pkg/lux/nats@v1.0.0-beta.3` 并设置
`LUXO_EVENT_BACKEND=nats`；运行时地址不决定选用哪个适配器。

### 多副本共享限流

每个 API 最多声明一条 `@rateLimit`，按**直连对端 IP** 分配令牌桶。
下面允许突发 60 次，之后每秒补 1 个令牌。默认使用 `memory`，每个进程独立计数。

```luxo
api status(): Int @rateLimit(max: 60, window: 1m) { return 42 }
```

多副本共用额度时，CLI、核心和 `github.com/light-speak/luxo/pkg/lux/cache/redis`
要使用同一版本且都支持共享限流。Beta.1 尚未包含这项功能。
在 `luxo gen` 前选好后端，重新构建并更新部署文件。本地 `.env` 示例

```dotenv
LUXO_RATE_LIMIT_BACKEND=redis
REDIS_URL=redis://127.0.0.1:6379/0
LUXO_RATE_LIMIT_NAMESPACE=shop:production
```

- 所有副本使用同一个 Redis 库、命名空间和限流策略。发布时保持命名空间稳定，
  不同环境分开。响应缓存和 `REDIS_PREFIX` 独立配置。
- 生成的 Compose 服务连接内置的 `redis://redis:6379`，默认用 Compose 项目名作为命名空间。
  Helm 通过 `redis.url` 配置地址，带凭据时使用 `redis.existingSecret` 指向的 Secret，
  键名为 `REDIS_URL`。`rateLimit.namespace` 默认为 `<命名空间>/<发布名>`。
- HTTP 和 WebSocket 调用共用额度。每次新订阅或续订扣 1 次，推送消息和内部
  LRPC 转发不重复扣减。框架忽略转发头，同一个反向代理后的用户可能共用代理的 IP 和额度。
- 额度用完返回 `RateLimited`（429）。Redis 不可用时，受限接口返回
  `RateLimitUnavailable`（503），不会切回内存。启动和 `/ready` 都会实际写入短时探测桶。
  就绪检查失败会影响整个 Pod 的流量分发，包括未限流的接口。
- Redis 7+ 需允许 `SCRIPT LOAD`、`EVALSHA`、`TIME`、`GET` 和带 `PXAT` 的 `SET`。
  响应丢失时令牌可能已经扣除。请为 `rl/luxo/v1/` 的键预留内存，驱逐或丢失状态可能重置额度。

### 发布前核对变更

在[成员关系示例](../editors/vscode/examples/membership/)目录运行 `luxo lint --json` 查看诊断，用 `luxo context Account.teams` 查询这条关系。诊断的结构化范围从第 0 行、第 0 列开始，列按 UTF-16 代码单元计。`field.at` 等位置字符串采用 `路径:行:列`，行列从 1 开始，每个 Unicode 码点算一列。`luxo gen --check` 还会检查生成文件与源码是否一致。

移除模块时，先检查手写实现和测试，再把 `service/<模块名>` 移出项目。目录内仍有该模块的生成代码时，`luxo gen`、`luxo gen --check` 和 `luxo test` 会停止。也可以恢复模块源码。只改模块名的大小写时，Go 继续使用已有的服务目录，保留手写导入路径。锁文件和 RPC 契约使用新名称。

应用已提交 v3 `luxo.lock` 和 `luxo.schema.json` 时，运行 `luxo changes --from HEAD > changes.json` 比较当前提交与工作目录。可用 `--to` 指定另一份本地提交，或用 `--base-dir` 和 `--target-dir` 比较两个项目目录。两份快照都要先用对应工具链生成。

任一侧的公开 Schema 缺少必填的类型信息，或其中的 API 签名、筛选和排序条件、模型字段、关联目标、类型、sealed 变体或枚举成员与同份快照的锁不一致时，命令会报错并停止输出报告。在两个项目中分别运行 `luxo gen --check`，核对所有生成物与源码是否一致。

SDK 部分列出模型公开主键、生成的查询构建器和各类型输入输出用途的变化。主键或查询构建器变化时，锁文件可能保持不变。Schema 文件内容不同时，报告保留两侧文件证据。仅改变排版或字段顺序不计为契约变更。将 JSON 导入 Studio 查看契约差异。数据库迁移、实际部署和业务结果需单独验证。

### 从业务入口查到字段

从仓库根目录进入 Go 消费端示例。下面两个 API 来自示例的 [`User @crud` 声明](../tests/go-consumer/origin/user.luxo)。

```sh
cd tests/go-consumer
luxo context --behavior api:user/getUser
luxo context --behavior api:user/updateUser
luxo context --behavior field:user/User.name
```

按 API 查询时，沿 `behavior.nodes[].steps` 查看查询操作、涉及字段和可能的写入。示例中的 `getUser` 按主键筛选，响应可以包含 `name`。`updateUser` 还可以写入 `name`。按字段反查时，查看 `behavior.entries[].id` 和 `uses`，找到可能用到字段的入口及用途，例如响应投影 `projection` 或写入 `write`。运行 `luxo context --behavior` 可查询全图。短名称有歧义时，使用 `api:user/getUser` 这样的完整标识。

`@visible(false)` 隐藏的字段仍可能参与查询。沿 `encoding` 步骤可以查到负责响应可见性判断、转换或脱敏的服务，包括嵌套结果。按 `rank` 排序可能改变前十条的合计，行数保持不变。

命令输出 JSON，`format` 为 `1`，`scope` 为 `"static-source"`。每个步骤的 `kind` 表示操作类型，`at` 记录源码位置。行、列从 1 开始。`within` 为正数时，指向同一节点内从 1 开始编号的外层步骤。`0` 表示没有外层步骤。

每次查询读取一份快照。需要与工作目录对照，或工作目录中的源码分析失败时，用 `--from` 查询已知可用的本地修订。若保留了项目副本，用 `--base-dir` 指向它的根目录。以下命令在仓库根目录执行，查询成员关系示例。

```sh
(cd editors/vscode/examples/membership && luxo context --behavior field:main/Account.teams --from HEAD)
luxo context --behavior field:main/Account.teams --base-dir editors/vscode/examples/membership
```

当前编译器会重新分析所选快照，旧语法可能无法通过分析。请在该快照的项目目录运行 `luxo check --json` 查看诊断。用了 `--from` 时，将报错中的提交单独检出后再检查。用了 `--base-dir` 时，进入指定的目录检查。

查看 `source.ref` 和 `source.digest` 确认快照。没有锁文件或生成的 Schema 也能查询。这两份文件存在时会计入摘要。锁文件存在时，输出中的 `lockPresent` 为 `true`。用 `luxo gen --check` 核对生成文件与源码是否一致。

`behavior.incomplete` 标记返回路径上的缺口。另看 `behavior.unresolvedEntries`，其中也会列出本次查询之外能走到 `unknown` 步骤的入口。若该步骤的 `value` 为 `"native"`，查看对应 `@native` 声明的 Go 处理函数。`behavior.testsRun` 始终为 `false`。实际执行路径、权限、SQL 和提交结果需运行验证。查看 `storage[].unknown` 了解迁移证据的缺口，用 `luxo migrate verify` 核对实际库结构。

项目根目录可选的 `luxo.contracts.json` 用于关联业务约定。文件包含值为 `1` 的 `version` 和 `contracts` 数组。每项包含 `id`、可带 `#anchor` 的相对路径 `source`、由完整行为标识组成的 `subjects` 数组，以及可选的 `tests` 用例名数组。用 `luxo context --behavior contract:<id>` 查询绑定。CLI 校验文件结构和对象标识，约定原文和用例执行需单独核对。

`luxo changes` 的 `behavior` 条目列出从已核实的 Luxo 源码查到的变化，明细的 `affected` 汇总两版涉及的已知入口和关联的 `contract:<id>`。若只改了 `service/` 下的手写服务实现，变更列在 `implementation` 中。即使没有 `behavior` 条目，也要检查该部分及相关处理函数。根据 `affected` 决定验证范围前，先查看 `unknowns`。

- `behavior-unverified` 表示源码分析失败，或无法确认源码与锁一致。
- `behavior-references` 标记无效的约定绑定。这也会中断 `context --behavior`。分别查询两份快照，按对应版本的声明核对报错快照的 `luxo.contracts.json`。
- `behavior-permission-unverified` 标记无法确认的权限条件或令牌字段。
- `behavior-unresolved-entries` 在报告行为变更时列出包含未知路径的入口。

`storage[].migrations` 按默认执行器的数字顺序追踪 `migrations/*.sql`。文件中第一个 `UP` 段参与推导列的变更历史，回退位置标记为 `down`。如果只能找到回滚语句，报告保留其位置，并标明正向迁移来源未知。模块子目录中的 SQL 单列在 `moduleReferences`。两处都包含文件名以点开头的 SQL，默认执行器只执行顶层文件。

### 运行应用测试

在应用的 Go 模块目录准备好依赖后运行。[示例应用](../tests/shadow-test-plan/testdata/checks)包含顶层测试 `TestGreeting` 和 `TestStatus`。

```sh
luxo test --gen TestGreeting     # 生成代码后，精确运行指定测试
luxo test TestGreeting --json    # 核对生成物，再运行指定测试
luxo test TestGreeting TestStatus # 核对一次生成物，再运行两项测试
luxo test                        # 核对生成物，运行当前模块的全部测试
```

生成物过期时默认停止。指定 `--gen` 会先生成代码，保留正常的锁文件检查。两种方式都不会运行 `go mod tidy`。在应用 `go.mod` 所在目录执行。测试忽略外层工作区，按 Go 默认规则选用 vendor，保留私有模块配置。每个嵌套的 Luxo 应用分别运行 `luxo test`。纯 Go 的嵌套模块在自身 `go.mod` 所在目录执行 `GOWORK=off go test ./...`。

Luxo 调用一次 `go list` 查找当前模块中生效的测试。可传入一个或多个互不重复的精确顶层测试名，Luxo 找齐所有名称后，调用一次 Go 运行匹配的包。执行顺序由 Go 决定。如果所选包的相对目录含有字面量 `...`，Go 会把它展开为通配符，Luxo 会停止本次指定测试并报告目录。省略名称时检查 `./...`。依赖包里的测试不计入应用结果。

生成时读取 `.env` 中的后端设置，不会把其中的变量导出给测试。测试环境变量和构建标签由调用方传入，例如 `GOFLAGS=-tags=integration luxo test`。命令忽略持久化的 `GOFLAGS`、`-deps` 等包列表选项、测试筛选、`-exec` 执行覆盖、源码覆盖层、替代模块文件和性能分析输出设置。测试中自行启动的 `go test` 也不会继承这些筛选条件。

指定名称时，若某个目录无法解析为 Go 包，只有能从测试文件中排除所有目标名称才会跳过该目录。所选包及其依赖的构建错误仍会阻止通过。

在 Unix 上，中断测试会停止 Go 命令及其同组进程。其他平台只停止 Go 命令，子进程可能继续运行。Windows 上，启动器会先加入 Job Object，启动器退出时一并结束后代进程。如果宿主不允许加入，测试程序不会启动，本轮记为 `incomplete`。

按包路径和顶层测试名核对实际执行次数。同一目录下，包内测试和外部测试同名时，两项都必须运行。Go 报告子测试跳过时，整次检查不能通过。同名测试并行运行且无法判断跳过属于哪一项时，结果为 `incomplete`，已观察到的失败仍会列出。测试代码没有创建的动态子测试，包括 `TestMain` 自行筛掉的子测试，无法通过执行记录发现。

`--json` 在命令选项解析成功后向标准输出写一份结果。日志和选项解析错误发往标准错误。指定一个名称时显示在 `test`。指定多个名称时 `test` 为空，`tests` 按参数顺序列出名称。测试结果为 `passed` 时退出码为 0。测试断言失败记为 `failed`。测试参数无效、没跑到用例、跳过测试或子测试、构建失败、执行不完整都记为 `incomplete`。`passed`、`failed` 和 `skipped` 列表按包路径和顶层测试名标识用例。子测试已失败而顶层结果缺失时，`failed_subtests` 单独记录观察到的子测试全名。指定测试通过只能证明该次选择的结果。

Luxo 通过 Go 1.27 的 `-exec` 在测试包初始化前开启测试事件标记。子进程 `go test -v` 的日志仍写入标准错误，即使内外两个包的测试同名，也不会把子进程的结果算给外层。此检查用于可信的应用项目，无法认证测试程序自己发出的事件。

`luxo test` 依据 Go 报告的测试结果和进程退出状态判定通过。所选用例通过后，如果自定义 `TestMain` 在完成收尾前以状态 0 退出，Go 会报告与正常完成相同的结果。收尾失败时，`TestMain` 应以非零状态退出。断言失败后又出现收尾失败时，Go 可能产生与只发生断言失败相同的事件。执行器只为已明确登记收尾标记约定的包核对标记，例如[影子模式示例](#用影子模式核对选测计划)中的 `checks` 包。

### 用影子模式核对选测计划

`luxo changes tests` 从标准输入读取测试执行器的清单，输出 `plan.shadow` 为 `true` 的 JSON 计划。命令不会执行或跳过测试。两份快照都要有源码、v3 `luxo.lock` 和与编译器生成结果一致的 `luxo.schema.json`。快照参数与 `luxo changes` 相同。

从仓库根目录用 Go 消费端示例和 `jq` 对照同一份快照。示例直接读取报告中的修订摘要，省略测试证据，因此 `get-user` 的建议为 `run`。

```sh
cd tests/go-consumer
luxo gen && luxo gen --check
luxo changes --base-dir . |
  jq 'def inventory($revision):
        {revision: $revision, cases: {"get-user": {entries: ["api:user/getUser"]}}};
      .sources.application |
      {format: 1, baseline: inventory(.baseline.digest), target: inventory(.target.digest)}' |
  luxo changes tests --base-dir .
```

执行全量对照时，由可信的测试执行器提供 `format: 1` 以及 `baseline`、`target` 两份清单。每份都有 `luxo changes` 给出的 `revision` 摘要和以稳定测试 ID 为键的 `cases`。执行器为每个用例提供实际入口 ID 列表 `entries`，并在 `inputs` 中提供 `test`、`fixtures`、`dependencies`、`generator`、`migrations`、`configuration`、`toolchain`、`environment` 八项摘要。每项使用 `sha256:` 加 64 位小写十六进制字符，有意留空的输入也要计算摘要。

两侧可通过 `contractSources` 提供各自 `luxo.contracts.json` 中已绑定的契约 ID 和对应正文摘要。Luxo 校验 ID，不读取链接指向的文档。摘要缺失、无效或变化时，建议重跑关联用例。

执行器在运行基线或目标测试前，要在对应快照目录运行 `luxo gen --check`，确认生成产物与源码一致。每轮测试**开始前**固定清单并取得各用例的 `inputKey`，随结果一起保存。执行期间目标版的输入发生变化时，用更新后的清单和键重新全量测试。

确认基线整轮测试通过，包括准备与收尾，再将本轮记录按测试 ID 填入 `baseline.results`。每条记录包含 `revision`、`testId`、`runId`、`key` 和布尔值 `passed`。`key` 取该用例决策中的 `inputKey`。先在两侧使用同一份基线清单比较基线本身，即可取得基线的 `key`。只有通过且匹配的基线记录、未变的输入和入口行为才可能得到 `reuse-candidate`。用例绑定的入口涉及未知行为、时钟、随机数或依赖调度与消息传递的操作时，计划建议 `run`。`async-entry` 会指出启动独立 `async`、运行可能失败或产生副作用的并行 `await` 任务、在多个通道间选择接收、发布事件或订阅事件的入口。多个通道同时就绪时，同样的输入可能走不同分支。内存队列满或消息代理不可用时，发布会失败。订阅者的队列满时，流可能收不到事件。原生流仍会报告 `opaque-entry`。

独立运行目标版全量测试，包括标为 `reuse-candidate` 的用例。所有目标分片和每条回执共用一个基线中未出现的新 `runId`。将回执填入 `target.results`。等所有进程退出后，再填入整轮结果，例如 `"suite": {"runId": "target-c", "status": "passed"}`，与 `results` 同级。

只有整轮成功才能填 `passed`。全部执行完且有用例失败时填 `failed`。构建、准备、收尾或分片执行不完整时填 `incomplete`。缺少整轮结果、轮次不匹配或结果相互矛盾时，`comparison.suiteIssue` 会说明原因，并阻止复用。

`plan.fullReasons` 说明为什么要全部重跑。例如新增顶层函数，可能让原有调用改为指向新函数。`plan.uncovered` 列出清单中未绑定测试的受影响入口。只登记公共 API 时，经原生适配器转发的内部服务可能被列在这里，即使它实际收到了请求。

**判断测试是否通过要看 `comparison.passed`。** 命令成功只说明生成了报告。一次完整的全测可以同时得到 `complete: true`、`passed: false` 和 `blockReuse: false`，表示计划已选中失败用例，版本仍未通过。`failed` 列出实际失败，`missed` 列出其中曾建议复用的用例。

`mixedRuns: true` 表示目标回执来自不同轮次，`invalid` 列出缺失或不匹配的回执。对照不完整、有覆盖缺口或仍需复核时，`blockReuse: true` 会阻止复用。即使对照通过，仍须执行目标版全测。

从仓库根目录运行[完整示例](../tests/shadow-test-plan/verify.sh)。需要 Go、Bash、jq 和 SHA-256 命令行工具。独立检出的仓库还没有 Go 工作区时，先执行一次 `sh scripts/setup-modules.sh .`。

示例在临时目录生成服务，向两个处理器发请求并核对两轮 Go 测试。追加 `fail` 可观察一条断言失败，`skip` 会跳过一条测试，`suite` 会让两个用例都通过再让测试进程退出失败。`fail-suite` 同时触发断言失败和收尾失败，报告保留失败用例并阻止复用。`suite-early-exit` 中两个用例通过，进程在记录收尾完成前以状态 0 退出，对照报告整轮执行不完整。这五种情况脚本都返回 1。

```sh
mkdir -p .tmp
go build -o .tmp/luxo ./cmd/luxo
bash tests/shadow-test-plan/verify.sh .tmp/luxo
```

在最后一条命令后面加 `test-change`，只改问候用例的输入和预期。两个用例共用 `checks/` 目录的摘要，因此都要重跑。若执行器能准确追踪每个用例依赖的文件，可按用例缩小范围。追加 `helper-change` 会改动应用模块中测试导入的 Go 辅助包。示例共用依赖摘要，因此两项都重跑。问候断言失败，全量对照报告无漏选，脚本退出码为 1。

示例为 `go list -deps -test` 选出的 Go 构建文件和嵌入数据计算摘要，包含应用内导入与本地替换模块。行为计划追踪这个示例中已核实的 Luxo 生成物。若执行器无法核对其他输入，例如运行时读取的文件或包目录外的 C 头文件，运行全套测试并省略对应摘要。运行 `bash tests/shadow-test-plan/verify_dependencies.sh` 可核对 Go 输入选择，无需编译服务。

运行 `bash tests/shadow-test-plan/verify_receipts.sh` 可核对跳过、缓存和收尾失败，无需编译服务。即使启用了覆盖率，重放 Go 缓存的包也不会获得新回执。

### 字段加密

**Beta.2 等使用旧生成器的项目即使声明了 `@encrypt`，自动 CRUD 也可能把明文写入数据库。** 请使用修复后的编译器和同版核心、PostgreSQL 模块重新生成服务。切换前先核对存量数据。

```luxo
model Customer {
  id: Int @id
  passport: String? @encrypt @hidden
}
```

生成的写入路径在 `@beforeSave` 执行后加密持久化的 `String` 和 `String?` 字段，读取时只对选中的列验密、解密。SQL `NULL` 保持为空，空字符串会加密。旧明文、损坏值或错误密钥会导致读取失败。用 `@hidden` 控制响应可见性，用 `@auth` 和归属条件控制访问。密码用 `@hash`。

跨模块的 `extend` 可以读取公开加密字段，消费方无需重复声明 `@encrypt`。内嵌模式由本地扫描器解密选中的值。集群模式由所属服务解密，只通过 RPC 读取的服务无需持有字段密钥。若所属字段还声明了 `@hidden`、`@internal`、`@visible` 或 `@mask`，两种模式无法一致执行这些规则，编译器会拒绝直接投影。请在所属模块完成授权并返回允许公开的结果。

`luxo migrate squash` 会保留迁移状态中的加密绑定。移除或移动受保护的列需要单独迁移数据。

支持模型创建、条件更新、实例更新、`save()`、`Model.createMany(records)` 和生成的 Go `CreateMany` 构建器。加密字段不能作为键、索引、SQL 筛选、排序或聚合条件。生成代码使用随机化的 XChaCha20-Poly1305，并绑定物理表名和列名。它无法区分同一列的不同行。原生 SQL、日志和旧备份需单独保护。源码默认值可能进入生成代码和 `luxo.lock`，请勿在默认值中写入秘密。

所有读写进程和转换任务共用同一把密钥。将 32 个随机字节编码为带填充的标准 Base64，配置到 `LUXO_FIELD_ENCRYPTION_KEY`，或用 `LUXO_FIELD_ENCRYPTION_KEY_FILE` 指向保存该文本的文件。两者只设其一。用密钥管理服务保管并确保可以恢复。生成的 Compose 从环境变量读取并挂载为密钥文件。Helm 通过 `fieldEncryption.existingSecret` 引用已有 Secret，其中 `LUXO_FIELD_ENCRYPTION_KEY` 对应的值为上述 Base64 文本。直接换密钥会导致旧数据无法读取。

#### 转换已有数据

旧项目使用 v3 之前的锁文件时，请保留原项目、锁文件和迁移历史。在独立副本准备 [v3 构建](#wire-兼容性)，先用恢复出来的数据库验证。下列转换只处理字段值。

1. 先验证备份能恢复。执行 `luxo gen` 和 `luxo migrate diff protect_fields`，审阅生成结果。带字面量默认值的创建参数可能改由服务端填充，需要核对契约变化。
2. 停止旧服务及其他写入方，保持停写直到验收完成。用同一套源码、数据库和密钥运行新版 CLI。

```sh
luxo migrate up
luxo migrate encrypt
luxo migrate encrypt --apply
luxo migrate encrypt
```

3. 核对每一列的 `legacy=0`，再用新版应用做一次授权读取，确认后恢复流量。`migrate verify` 校验表结构和迁移记录，不检查密文。

默认预览只读。`--apply` 锁住相关表的写入，在一个事务内完成转换，已有密文通过验证后保持原值。全明文库首次转换时没有密文可以核验密钥。遇到无法验证的 `luxo:enc:` 前缀、行级权限过滤、非普通持久表、启用的 UPDATE 触发器或规则，以及保护列上的外键，转换会拒绝执行。字段改名、密钥轮换或恢复明文需要专门的数据迁移，自动 DOWN 无法撤销转换。

### PostgreSQL 迁移

`luxo migrate diff [name]` 对照 `origin/` 和本地 `migrations/.state.json` 中上次生成的结构。
有结构变更时，命令写入编号 SQL 文件并更新快照，请一并保留。
用 `luxo migrate up --dry-run` 预览目标数据库待执行的 SQL。命令读取迁移记录，
不会创建历史表或执行迁移 SQL。

迁移后运行 `luxo migrate verify`。命令读取当前 `origin`，检查迁移记录，
核对实际表、列类型和可空性、主键、唯一约束及声明的索引。
对象缺失、无效或定义不符会报错，校验不会修改数据库。
允许 DBA 额外建立索引。普通联合 `@index` 允许重复组合。

PostgreSQL 迁移中，`CREATE INDEX CONCURRENTLY` 等受支持的事务外语句须放在独立的编号 SQL 文件中。例如先在 `002_add_column.sql` 添加列，再在 `003_create_index.sql` 创建索引。每个 `UP` 或 `DOWN` 段可以包含多条普通事务 SQL，或单条事务外语句。Luxo 在执行任何迁移或回滚前检查本次涉及的段。回滚还会核对所选文件已记录的校验和。

新建表时，`id: Int @id @auto` 生成 64 位自增列，`@smallint` 对应 16 位。显式写了 `@serial` 就声明了主键，即使同时写了 `@auto` 也沿用原有的 32 位序列。例如，声明 `jobKey: Int @serial` 后，生成的 CRUD 接口用参数 `id` 匹配 `job_key` 列。每个模型只能声明一个主键。

主键本身已经保证唯一。在主键列上增删 `@unique` 不产生迁移。如果之前生成的待执行迁移含有针对主键列的 `DROP CONSTRAINT`，执行前先核对它是否会删掉主键。

#### 给既有列补主键

Beta.2 可以按名为 `id` 的普通字段做位置查询。若表中尚无主键，直接补 `@id` 后运行 `luxo migrate diff` 会被拒绝。可以保留无主键模型，改用具名条件查询。若确实要加主键，先在恢复副本中单独演练这次变更。

下面假定 `Task.id` 对应 `tasks.id`，是非空的普通 `Int` 列，无自增、唯一约束或现有主键。核对实际表名和列定义。停止写入，确认 `SELECT id FROM tasks GROUP BY id HAVING id IS NULL OR count(*) > 1` 不返回任何行。若有冲突，先按业务规则处理。将字段声明改成 `id: Int @id` 并重新生成。在 `migrations/` 新增一个编号排在最后的 SQL 文件，保留已执行的文件。

```sql
-- ====== UP ======
ALTER TABLE "tasks" ADD CONSTRAINT "task_explicit_primary_key" PRIMARY KEY ("id");
-- ====== MANUAL DOWN ======
```

先运行 `luxo migrate up --dry-run` 核对预览，再执行 `luxo migrate up` 和 `luxo migrate verify`。确认主键已生效且原数据保留后，在 `migrations/.state.json` 中只把 `models.Task.columns.id.pk` 设为 `true`。再次运行 `luxo migrate diff`，应无变更。将 SQL、快照和模型一起提交。切换自增或更改已有主键需要另行设计迁移。

#### 自增列

自增整数字段必须非空，不能设置默认值或 `@beforeSave`。调用 `create` 时省略该字段，由 PostgreSQL 赋值。导入时需要指定 ID，可直接用 SQL 写入，随后核对序列。

从 Beta.1 的普通 `BIGINT PRIMARY KEY` 升级时，先确认 `origin/task.luxo` 中的声明为 `id: Int @id @auto`。如果仍是 `id: Int @id`，补上 `@auto`。运行 `luxo gen`，等迁移完成后再部署新生成的服务。

保留已执行的 SQL 文件。确认该列没有默认值或已有序列，最大 ID 仍有递增空间，再暂停写入，新增一个编号靠后的迁移文件。以下示例假设 `Task.id` 对应迁移所在 schema 的 `tasks.id`。

```sql
-- ====== UP ======
ALTER TABLE tasks ALTER COLUMN id ADD GENERATED BY DEFAULT AS IDENTITY;
SELECT setval(pg_get_serial_sequence('tasks', 'id'),
              GREATEST(MAX(id), 1), COALESCE(MAX(id), 0) >= 1)
FROM tasks;
-- ====== DOWN ======
ALTER TABLE tasks ALTER COLUMN id DROP IDENTITY;
```

执行 `luxo migrate up` 和 `luxo migrate verify`。核对迁移后，仅修改 `migrations/.state.json` 中的 `models.Task.columns.id`，将 `type` 设为 `BIGINT GENERATED BY DEFAULT AS IDENTITY`、`serial` 设为 `true`，保留 `pk` 和其他属性。运行 `luxo migrate diff` 确认没有意外变更，再恢复写入。显式导入 ID 不会推进序列，导入后还要单独核对序列的下一值，`verify` 只核验自增声明。

每次操作开始时，Luxo 使用 PostgreSQL 的 `current_schema()` 选定迁移历史与恢复状态所在的 schema。预览、执行、回滚和恢复请配置同一 `search_path`。迁移 SQL 要求 PostgreSQL 默认设置 `standard_conforming_strings=on`。需要反斜杠转义时使用显式的 `E'...'` 字符串。

`luxo migrate reconcile` 只读显示待处理的尝试 ID、迁移名称、方向和历史状态。历史提交未确认时，先检查受影响的 PostgreSQL 对象。确认语句已生效后用 `luxo migrate reconcile <attempt-id> --record-executed` 补记历史。确认可以安全重跑时，用 `--retry` 重试已记录的语句。历史已经提交时，包括保留的回滚回执，用 `luxo migrate reconcile <attempt-id> --acknowledge` 确认回执。每次处理只接受一项操作。

使用 `--record-executed` 或 `--retry` 时，从开始检查到操作结束，须暂停其他未获取 Luxo PostgreSQL 迁移咨询锁的客户端所执行的冲突 DDL。直接调用 `migrate.Runner.Reconcile` 并指定 `RecordApplied` 或 `RetryMigration` 时，也须遵守此要求。

如果已应用文件的 `DOWN` 段混用了两类语句，保留已记录文件，按依赖顺序新建补偿迁移。并发索引构建失败时，PostgreSQL 可能留下无效索引。重试前先检查并处理该索引。并发的 `CREATE INDEX IF NOT EXISTS` 遇到同名索引时，Luxo 必须核对有效性、所属表、唯一性和索引定义，才能记录成功。补记历史时执行同样的检查。无法确认匹配时，Luxo 会保留原索引和迁移历史。已有的表达式索引和部分索引无法仅凭 PostgreSQL 还原的 SQL 确认匹配。

PostgreSQL 的独立事务外语句和迁移历史分开提交。失败可能发生在语句成功尚未确认、语句已返回成功但历史未提交，或历史提交尚未确认三个阶段。重试前先核对受影响的数据库对象和迁移历史。保留已应用的迁移文件原样。

### Docker 和 Helm 中的模块名

如果改过 `deploy/helm/values.yaml`，先把自定义项另存为 `production.yaml`，再运行 `luxo deploy helm`。这个命令会重建默认值，Helm 无法校验已经被覆盖的配置。

只改模块名大小写后，在同一份工作区重新生成应用和部署文件。Docker 按磁盘上的实际目录名构建。例如模块名为 `Post` 时，Compose 的服务名为 `post`，构建目标为 `post-run`。Helm 使用镜像路径 `post`，保留配置键 `modules.Post`。与保留名称冲突时可能会分配别名。RPC 契约仍使用 `Post`。部署前检查服务名覆盖配置和已推送的镜像名。

Helm 配置键区分大小写。将 `post` 改为 `Post` 时，同步把覆盖文件和 `--set` 中的 `modules.post` 改为 `modules.Post`。YAML 中的 `"on"`、`"null"` 等模块键要加引号。Helm 先解析 YAML，再用生成的 `values.schema.json` 拒绝未知模块键。目录中已有手写 Schema 时，Luxo 会停止并保留原文件。

升级前保持 Schema 校验开启，运行 `helm lint --strict deploy/helm -f production.yaml` 和 `helm template demo deploy/helm -f production.yaml`。核对副本数、服务地址、端口和资源限制。名字过长或归一化后重名的模块还要比对资源名。改名或删除模块后，先对照新默认值整理上次发布的配置，再传入核对过的覆盖文件，避免沿用旧键。

模块名以 `_` 开头、结尾，或包含连续三个及以上的 `_` 时，Luxo 会生成 Docker 可用的别名，由可读前缀和固定的 16 位十六进制后缀组成。发布镜像时使用生成的构建目标和镜像路径。单词之间的单下划线和双下划线会保留。

项目中各模块的服务地址变量必须互不相同。例如 `Post` 和 `post` 都会读取 `POST_SERVICE_ADDR`，需要先改掉其中一个模块名才能生成项目。

### Helm 启动与迁移

升级 CLI 后执行 `luxo deploy helm` 重新生成 Chart，部署覆盖值保存在单独的文件中。模块启动期间每 5 秒探测一次 `/health`，连续失败 60 次才触发重启，默认约 5 分钟。启动成功后，`/health` 检查存活，`/ready` 控制流量接入。网关沿用原探针。

慢启动的 `user` 模块可以用 `--set modules.user.startupProbe.failureThreshold=120` 将窗口延长到约 10 分钟。`periodSeconds` 和 `failureThreshold` 均须为正整数。发布超时还应为镜像拉取和就绪检查留出时间。

CLI 的 `DATABASE_PREFIX` 填完整数据库名。切换它不会筛选模块。每个生成的模块镜像都复制项目的整个 `migrations/` 目录。若各库只存各自模块的表，请关闭启动迁移，逐库核对 `origin/`、迁移目录和状态快照，只运行与该库匹配的迁移。

默认情况下，使用数据库的每个副本启动时都会尝试迁移。托管环境应先建库，使用本次发布的迁移文件和与 Chart 一致的数据库配置，逐库执行迁移。假设只有一个 `user` 模块，数据库前缀为 `demo`，已准备好 `production.yaml`，在项目根目录执行以下命令。

```sh
DATABASE_PREFIX=demo_user luxo migrate up &&
  helm upgrade --install demo deploy/helm -f production.yaml \
    --set database.prefix=demo --set database.autoMigrate=false --wait --timeout 10m
```

在托管发布的配置文件中持续保留 `database.autoMigrate: false`，副本启动时会同时跳过建库和迁移。多模块部署要等**所有目标库迁移成功**才滚动更新。迁移需兼容仍在运行的旧副本，Helm 回滚不会撤销已提交的 SQL。

### Helm 滚动退出

Luvia 网关和各模块都用 `RollingUpdate`，`maxUnavailable: 0`、`maxSurge: 1`。集群要能为每个同时更新的 Deployment 多调度一个 Pod，还要考虑尚未退出的旧 Pod 占用的资源。新副本就绪后，旧 Pod 进入终止流程。Kubernetes 在执行 [preStop](https://kubernetes.io/docs/concepts/containers/container-lifecycle-hooks/) 前就开始计算终止宽限期。

在同一份 values 覆盖文件中为网关和模块设置退出时间。默认值如下。

```yaml
shutdown:
  preStopSeconds: 5
  gracefulTimeoutSeconds: 30
  terminationGracePeriodSeconds: 60
```

`preStopSeconds` 给负载均衡器留出摘流传播时间，设为 0 可跳过。Kubernetes 1.34 起使用原生 `sleep`，更早版本依赖容器内的 `/bin/sleep`，自定义镜像需确认该命令可用。离线渲染时，用 `helm template --kube-version` 指定目标集群版本。

收到 SIGTERM 后，Luvia 按 `gracefulTimeoutSeconds` 生成的 `GRACEFUL_TIMEOUT` 等待在途请求。三项均以整数秒配置，后两项必须为正数。宽限期至少要覆盖前两项之和，再给日志和资源清理留 10 秒。根据实际流量切换时间和最长请求调整，超时或强制删除仍会中断连接。

<a id="agent-skill"></a>

### 用 Luxo Skill 开发

把下面一行发给 Codex，安装官方 Skill。

```text
$skill-installer 从 https://github.com/light-speak/luxo/tree/main/.agents/skills/luxo 安装 Luxo Skill
```

打开新会话后，可以直接描述 Luxo 任务，也可以明确指定 Skill，例如 `$luxo 给工单增加优先级，验证迁移保留旧数据。` 把安装链接中的 `main` 换成提交 SHA，可以固定 Skill 版本。

Skill 提供 `AGENTS.md` 模板，记录应用架构、Schema 入口、生成和验证方式。工单示例覆盖 PostgreSQL 迁移、SDK 生成、字段选择和带鉴权的 Binary 请求。使用未打标签的源码时，按同一指南构建对应版本的 CLI 和 SDK。[Skill 与可运行示例](../.agents/skills/luxo/references/quick-start.md)

## 架构

> [查看完整架构图](../assets/architecture.svg)

**Luvia 始终在线。** embedded 模式把所有模块和网关放在同一进程；cluster 模式使用生成的模块服务二进制和独立网关。RPC 路由与 Federation loader 都来自同一份已分析的 Schema，不需要手写传输客户端。

HTTP 客户端通过 SDK 传输模式或 `X-Luxo-Mode: json|binary` 选择 JSON 或 Luxo Binary。WebSocket 用文本帧传输 JSON，用二进制帧传输 Luxo Binary。原生 RPC 使用独立的二进制帧。

### API 传输策略

设置 `LUXO_API_TRANSPORT=binary-only` 后，网关只接受 Binary 业务调用和订阅。新项目的环境模板设置了 `LUXO_API_TRANSPORT=auto`，`APP_ENV=development` 时接受两种格式，`APP_ENV=production` 时只接受 Binary。策略留空、未设置或设置为 `both` 时，网关接受两种格式。未知策略或 `auto` 搭配无效环境会导致网关启动失败。

启用前先将客户端切换到 Binary。重新生成 TypeScript 客户端后，`LuxoClient.create(url)` 默认使用 Binary。直接构造传输对象或使用其他 SDK 时，在传输选项中显式选择 Binary。JSON HTTP 调用会收到 HTTP 415 和 `BinaryTransportRequired` 错误，WebSocket 收到文本消息后会以 1003 关闭连接。健康检查、Schema 查询和业务模型中的 JSON 字段照常工作。

Compose 部署时从进程环境或项目 `.env` 读取 `LUXO_API_TRANSPORT`。`luxo deploy helm` 生成 chart 时把同一配置写入 `gateway.env.LUXO_API_TRANSPORT`，可用 Helm 部署配置覆盖。两种生成的网关都使用 `APP_ENV=production`。

两种编码遵守相同的数值与文本边界。PostgreSQL 存储和生成的数据库读取逻辑区分 SQL NULL 与 JSON 字面量 `null`。公开的 JSON 和 Binary 响应对已选择的可空 JSON 字段都编码为 null。

业务 `Int/Duration` 为有符号 int64；WebSocket 调用编号（JSON `$id`、Binary `sequence`）为无符号 uint64。JSON ID 必须是 `0…18446744073709551615` 范围内不带引号的十进制整数 token，不能用布尔值、字符串、小数或指数。非法、缺失或溢出的 ID 在业务执行前直接丢弃，不能强转为零；成功与失败响应都原样返回合法 ID。SDK 计数器耗尽时须明确失败，不得舍入、窄化或覆盖待响应请求；四 SDK 的完整边界验收仍是 beta 发布门禁。

### 网关 HTTP 实现

网关默认使用 `APP_HTTP_TRANSPORT=luxo`：TLS ALPN 和明文 HTTP/2 prior-knowledge
连接进入 Luxo 专用 HTTP/2 服务端，同一监听端口的 HTTP/1.1 与 WebSocket 继续使用
Go 标准 HTTP 路径。显式设置 `APP_HTTP_TRANSPORT=standard` 可让 HTTP/2 也使用
标准实现；未知配置值在启动时拒绝。此启动配置选择服务端实现，不选择 JSON/Binary
编码，也不会替客户端改变 HTTP 版本。
旧式 `Upgrade: h2c` 请求继续按 HTTP/1.1 处理；HTTP/2 使用 TLS ALPN 或明文
prior knowledge。两种服务端模式都会在关闭时管理自己持有的HTTP/2连接。

### 滚动重启

同步升级 CLI 和运行库后，执行 `luxo gen`，重新构建各模块和 Luvia 网关。收到 SIGTERM 或 SIGINT 后，`/ready` 返回不可用，监听器开始关闭。HTTP、LRPC 和 WebSocket 共享 `GRACEFUL_TIMEOUT`，默认 30 秒。业务处理应响应上下文取消。自建 LRPC 监听器要在启动前调用 `gw.RegisterShutdown(rpcServer.Shutdown)`。

- 已握手且空闲的 LRPC 连接可以再接收一次在途调用。完整帧须在 250 毫秒和剩余退出时间四分之一中较短的时限内到达。忙碌的连接只处理已经接收的调用，包括已入队的那一条。客户端开始写入后不自动重发。
- 已接收的普通请求可以继续处理。超时、崩溃或断网仍可能导致写入已提交、响应未送达。重试前先核对写入结果，或使用幂等键。
- HTTP/1.1 先关闭监听端口，给已有连接上正在到达的请求最多 250 毫秒，且不超过剩余预算的四分之一。此时开始处理的请求在响应中带上 `Connection: close`。支持[两阶段退出](https://github.com/light-speak/luxo/pull/306)的专用 HTTP/2 服务端在首次 `GOAWAY` 后仍接收途中到达的流。收到匹配的 `PING` 确认或等待到期后才确定最后接收的流，最多等一秒。旧版会立即固定边界。
- 尚未确认的订阅可能被拒绝。取消后，服务端在同一时限内等待流处理函数和资源清理结束。业务代码应响应取消，清理工作也要有时限。自定义 LRPC 验证器返回独立上下文时，运行库保留它的值和截止时间，同时传递客户端断连和强制退出信号。
- 模块重启时，以 `ServiceRestart`（503）结束自己的活动订阅。同一连接上其他模块的订阅可以继续。网关重启时，等待普通请求结束后以 WebSocket 关闭码 `1012` 断开连接。
- 声明 `luxo_drain=1` 的客户端收到单字节二进制通知 `0x20` 后，停止向旧连接发送新请求，回复 `0x21`，继续接收在途响应。网关收到确认或等待满一秒就停止接收该连接的新调用。负载高时优先发送已接收调用的响应。迟到的请求可能只看到连接关闭，收不到单独的 503。旧客户端不会收到这条通知。Beta.1 的 TypeScript 客户端会把关闭码 `1012` 报为 `NetworkError`，升级 SDK 后才能区分服务重启和其他断线。
- 要恢复订阅，在每条事件**处理成功后**保存业务游标，重新订阅时从游标之后补发。服务端需要保存可回放的事件，消费端需要去重。原生流生产者可用 `SendWait` 在补发时为每条消息等候队列空位，最多五秒。原有的 `Send` 在队列满时仍立即返回错误。

### 请求追踪与 SQL

Luxo 的追踪是请求级、跨网关、服务、DataLoader 与数据库的执行 DAG。Studio Playground
主动调试会携带项目调试密钥并显式请求详细追踪；PostgreSQL 在服务端记录连接池等待、SQL
操作、资源、耗时、参数数量、影响行数和错误码。SQL 正文会先删除普通及嵌套注释，脱敏
字符串、转义字符串、dollar-quoted 与数字字面量，并限制为 4 KiB；参数值和数据库凭据
永不进入 trace。

生产环境的普通请求没有 tracer session，数据库热路径仅做常数次 context 查询，不读取时钟、
不构造元数据且保持零分配。`LUXO_TRACE_SAMPLE_RATE` 命中的线上样本只保留归一化 SQL
结构指纹和结构元数据，注释、字面量与参数序号不会影响聚合键，也不会构造或保存 SQL 正文。
详细 trace 使用流式、版本化 Luxo Binary response envelope，避免 HTTP header 大小限制，
同时不让网关缓存或复制整份业务响应；最多保留 128 个 span，超出时明确标记截断。

### Wire 兼容性

将 `luxo.lock` 随源码提交。v3 记录实际注册的方法、所属服务、调用方式、字段和参数编号、类型，以及缺少输入时的处理方式。删除的编号保留，两个分支仍可能各自分配同一新编号。

每个方法必须恰好生成一次处理器注册。声明与自动生成的 CRUD 处理器匹配，或能按名称推导查询时，可以同时省略函数体和 `@native`。其他方法（例如 `api total(price: Int): Int`）需要提供函数体或用 `@native` 实现。

若锁丢失，`luxo gen` 发现将覆盖已有 Schema 或生成的 Go 文件时会停止。先从版本库恢复原锁。若锁和产物都不在，单靠源码无法区分新项目与丢失历史的项目。

CI 用 `luxo gen --check --base-lock path/to/target.lock` 对照目标分支受保护的 v3 锁，检查编号、契约和当前产物。检查不写文件、不连接数据库。显式传入空路径会报错。若编号冲突，先合并声明，再以目标分支的锁重新生成。只有明确接受契约变化且所有消费端同步重建时，才使用 `--allow-breaking`。它不能绕过基线编号冲突或覆盖旧格式锁。

旧版项目保留原工作目录、锁和数据库。在独立目录用同一份源码生成新 v3 项目，配套重建服务、网关和 SDK 客户端。参见 [Beta.2 升级步骤](releases/1.0.0-beta.3.zh.md#从-beta2-升级)。

### Studio 注册传输安全

配置 `LUXO_STUDIO_URL`、`LUXO_API_KEY` 和公开项目 UUID `LUXO_PROJECT_ID` 后，运行时向 Studio 注册并定期上报心跳。远端 URL 默认要求 HTTPS；`localhost` 和回环 IP 允许 HTTP，供本地开发使用。仅在明确可信的内网链路上，才设置 `LUXO_STUDIO_ALLOW_INSECURE_HTTP=true` 显式允许远端 HTTP；这不会为链路提供加密。URL 不允许内嵌凭据、查询参数或 fragment。

注册、心跳、注销及指标和追踪上报都不跟随 HTTP 重定向，避免重放包含凭据的请求体。

传输层关闭后，网关为 Studio 清理预留总计 4 秒。网关会取消进行中的注册、心跳、依赖探测和周期上报。Studio 接收每批数据时都会核验节点是否仍在注册表中，因此网关先尝试上报待发送的指标和追踪，再注销节点。同时启用上报和注册时，最后一轮上报最多用 3 秒。注册任务退出后，注销最多使用剩余时间中的 2 秒。

网关尽力投递，重试中断的上报时会跳过已确认的批次。若 Studio 已写入指标但确认响应丢失，重试可能导致重复计数。自定义依赖探测和传输实现需要响应上下文取消，及时释放自身资源。

### 发布与稳定性规范

Swift 互通测试固定检出提交 `06c549997b7805d03b95afc169e77fb50e6d6abe`，并验证 Swift 与核心的 `VERSION` 一致。该兼容性门禁覆盖 JSON 和 Binary 下的直连、网关调用、WebSocket 令牌续期和枚举滚动升级。发行验收还需完成远端检出及完整发行门禁。每次升级候选版本时记录受测提交和兼容矩阵。

只改 React 源码时，[Tests 工作流](../.github/workflows/test.yml)只判断改动范围并运行 React 任务，涵盖客户端依赖构建、单测、打包和类型检查。改动 TypeScript 客户端或 Vite 插件源码会检查全部三个 TypeScript 包。单独改 Dart 或 Kotlin 源码时运行对应套件。涉及共享代码或无法核实差异时保留完整自动检查。合并后，主线只有在核对通过 PR 成功记录、受测文件树、基线和分支提交后才会复用结果。证据不足时按正常流程选择测试。

涉及 Swift 的改动，在候选分支手动运行 [Swift Native](../.github/workflows/swift-native.yml)，或用装有 Xcode 26.6 或 27.3 的 Mac 验证已提交的源码。确保 `PATH` 中的 Go 版本与 `go.mod` 一致，Swift 仓库包含固定提交。在核心仓库执行

```sh
bash scripts/verify-swift-native.sh local "$(git rev-parse HEAD)" ../luxo-swift
```

命令会在独立目录验证两个提交并打印提交号。将提交号、工具链和结果记录在 PR 中。本机执行不会写入 GitHub 检查状态。发行前仍须对最终候选完成跨端互通验收。[VS Code 工作流](../.github/workflows/vscode.yml)自动检查 Linux 和 Windows，手动触发时加测 macOS。

[v1.0.0-beta.1](https://github.com/light-speak/luxo/releases/tag/v1.0.0-beta.1) 于 2026 年 12 月 9 日发布，是 1.0 的首个预发布版。Luxo 遵循[语义化版本规范](https://semver.org/lang/zh-CN/)。Git 标签带 `v` 前缀，各包按所属生态的格式标记版本。

| 阶段 | 版本序列 | 范围 |
| --- | --- | --- |
| Beta | `v1.0.0-beta.1`、`v1.0.0-beta.2`…… | 建立兼容基线，修复正确性、安全和性能缺陷。 |
| 发布候选 | `v1.0.0-rc.1`、`v1.0.0-rc.2`…… | 功能冻结，只修复阻碍发布的问题。 |
| 正式版 | `v1.0.0` | 发布验证完成的公开契约。 |
| 后续维护 | `v1.0.1` / `v1.1.0` / `v2.0.0` | 兼容修复 / 兼容新增 / 不兼容的公开契约变更。 |

在 `v1.0.0` 前，预发布版可以调整契约。影响既有项目时，记录受影响的声明和数据，保留可恢复副本，并按同一版本验证编译器、运行时、SDK 和示例。已经发布的标签和产物不可覆盖。

公开契约覆盖 DSL 语义、支持的 CLI/配置、生成代码与 native Go 接口、SDK 行为、显式字段选择、Schema/lock ID 和 wire 类型、JSON/Binary 与 RPC/stream 帧、错误、Studio 注册和遥测。内部实现及追踪耗时数值不属于稳定 API。产品版本、wire envelope 版本和 `luxo.lock` 版本相互独立；产品升级不应修改未变化的编码版本，也不允许复用已删除 ID。

每次发布必须记录核心提交和验证过的 TypeScript、Dart、Kotlin、Swift SDK 版本/提交。门禁包括编译器与运行时测试、race 检查、lint 和可达路径覆盖率审查、相对上一基线的 benchmark 对比、跨 SDK 协议 fixtures、干净外部消费项目构建。保留基线用例和已生成的客户端用于对照。预发布版验证同版互通，承诺兼容的版本还需验证独立升级的客户端和服务端。首个正式版发布前，还必须让 Studio 脱离开发者 Go workspace 和未固定的同级源码，独立验证候选版。

SDK 便利能力可以后续补充，但协议正确性不能延后：`Int`、`Duration` 必须保留完整有符号 64 位范围，拒绝溢出或截断的二进制值，并验证 JSON/Binary、nullable、数组、列式和流式行为一致。使用共用的精确线格式 fixtures，不能只测同一个 SDK 的编码解码往返。Dart VM 与 JavaScript 目标分别验收，原生测试通过不能证明 Web 精度正确；SDK 尚未固定版本也不能成为推迟这些发布阻断项的理由。

核心、四端 SDK、React 和 Vite 配套包及 Kotlin 插件使用 [`VERSION`](../VERSION) 中的发行编号。React 和 Vite 配套包依赖完全同版的 TypeScript 客户端，Swift 安装示例也锁定精确版本。各包的可用性以对应仓库为准。即便版本号一致，仍须核对提交 SHA 并完成协议联测。

六个 Go 模块的标签必须指向同一提交。

| 模块目录 | Beta.3 的 Go 标签 |
| --- | --- |
| 仓库根目录 | `v1.0.0-beta.3` |
| `cmd/luxo` | `cmd/luxo/v1.0.0-beta.3` |
| `pkg/lux/pg` | `pkg/lux/pg/v1.0.0-beta.3` |
| `pkg/lux/cache/redis` | `pkg/lux/cache/redis/v1.0.0-beta.3` |
| `pkg/lux/nats` | `pkg/lux/nats/v1.0.0-beta.3` |
| `pkg/lux/storage/s3` | `pkg/lux/storage/s3/v1.0.0-beta.3` |

每次发布前须通过门禁并取得维护者授权。发布后在独立项目中设置 `GOWORK=off`，移除本地 `replace`，验证真实版本能解析。应用只需所选适配器。所有 Luxo 模块依赖，包括 CLI 的 PostgreSQL 适配器，都要固定到对应发行版本。

CLI 发版验收从空目录按[快速开始](#快速开始)执行，使用全新的 Go 模块和构建缓存、
`GOWORK=off` 及 PostgreSQL。执行 `luxo run` 后确认 `GET /health` 返回 HTTP 200。

S3适配器未配置端点时默认使用HTTPS。显式HTTPS或`UseSSL=true`同样要求TLS；内网端点仍可显式使用HTTP。构造器及其他bucket的URL生成会明确拒绝非法bucket名称。

Studio 发布时必须将核心 Go module、CLI、前端 SDK 和 CI checkout 固定到记录的版本/提交，不跟随浮动 `main` 或 `latest`；本地源码替换仅用于开发。Studio 保留独立版本；后续 SDK 是否独立发版仍须维护兼容矩阵，不凭版本数字猜兼容。当前已实现数据库后端为 PostgreSQL，未来数据库后端和 Studio 新功能不纳入本次冻结。

<a id="beta-前的内部-rpc-升级验收中"></a>

#### 内部 LRPC v5

部署 LRPC v5 时参见 [Beta.3 升级步骤](releases/1.0.0-beta.3.zh.md#从-beta2-升级)。

生成的网关为每个目标服务共用一个 LRPC 连接池。默认共 32 条连接，原生流最多占 24 条。流配额或连接池已满时，新流立即收到 `LRPCPoolBusy`（503）。普通 RPC 可以使用池内任意可用连接。

在网关进程设置 `LRPC_MAX_OPEN` 和 `LRPC_UNARY_RESERVE` 可调整总连接上限和普通 RPC 预留。预留未设置或为零时，按总数的四分之一向上取整。预留等于总数时，该池关闭原生流。Go 调用方也可设置 `rpc.PoolOptions` 的 `MaxOpen` 和 `UnaryReserve`，并确保 `MaxIdle` 不超过 `MaxOpen`。

`fn @service`、自动批量加载、关系解析与命名跨服务加载通过
`Router.HandleInternal`注册。HTTP/WebSocket只查询公开路由表，RPC在启动时
导出公开API和内部函数；Schema携带`internal`元数据，启动时拒绝注册作用域
冲突。`svc:`前缀不参与授权。Studio注册、心跳、
注销和遥测改为以项目API Key认证的显式控制API，不保留旧svc别名。四SDK生成器
已按显式元数据过滤内部接口；Studio保留内部Schema文档，但调试台及恢复请求
不能执行内部项。完整部署联测和性能尚在验收中，
不代表已冻结，也不替代RPC对等方认证。

LRPC v5 要求网关和服务配套。按同一已验证核心提交重新生成、构建和部署，再用新版项目的 Schema 重新生成公开 HTTP 和 WebSocket 客户端。

LRPC v5 在每条新 TCP 连接上用一次往返核对协议版本和调用方依赖的方法。每个方法给客户端握手包增加 36 字节。接收端按已注册的路由核对编号和编译器生成的签名，方法错配时在处理业务前拒绝连接，返回 `rpc.ErrContractMismatch`。复用连接不再发送握手数据。对端身份仍需单独认证。

在项目根目录核对实际待部署的产物。以网关和 `shop`、`billing` 两个服务为例。

```sh
go build -o ./bin/gateway ./lucis/gateway
go build -o ./bin/service-shop ./lucis/shop
go build -o ./bin/service-billing ./lucis/billing
luxo rpc verify
```

每个业务服务显式输出到 `bin/service-<模块名>`，避免 Go 默认命名导致产物重名。业务模块叫 `app` 或 `gateway` 时，从 `./lucis/modules/<模块名>` 构建。Windows 下给各输出路径加上 `.exe`。

CLI 从 `./bin/gateway` 读取内嵌契约，沿依赖查找服务，不启动程序，也不连接数据库。产物在其他目录时用 `luxo rpc verify ./dist`。检查涵盖转发方法、跨服务加载和网关只做就绪检查的模块。没有 RPC 方法的模块也要提供对应服务。每个服务只交一份完整构建。

CI 分开构建时，可用各可信程序的 `--rpc-contract` 在正常启动前导出契约。调用方放在第一位，例如 `luxo rpc verify gateway.json shop.json billing.json`。目标分支的服务或合并应用也可作第一份基线。其余文件须来自独立服务。若提示入口信息缺失或冲突，用同版工具重新生成并构建。

这项检查核对服务、方法、编号和签名，包括引用类型与默认值。它不验证产物来源、在线状态或外部 SDK。客户端与网关应使用同一份生成契约。

Go 手写调用方用 `rpc.NewClient(addr, router.Schema)` 传入本地生成的 Schema。网关在注册完 Schema 后、探测或请求前调用 `rpc.BindGatewayClients(clients, router.Schema)`。仅当两端都没有生成的方法、完全手工注册时，才可省略 Schema。

内部关系 resolver 现在要求 `keys`（字段 1）和 `shape`（字段 2：bit 0 为列表，bit 1 为 nullable）。每个响应分组已经是包含 presence、长度及对象/列式列表内容的标准字段值，由目标服务生成；网关校验后直接拼接，不解码模型再重编码。必填对象缺失或单值关系多条记录均报错，空列表与选中的 null 保持不同。

Unary RPC 错误保留原始 JSON data、差异插值文本与 internal 标志。四端生成客户端验证经 HTTP 和 WebSocket 网关的两种格式错误数据。直连和网关场景均有流正常完成及结构化错误终止的回归。

#### Beta 前的错误数据接口迁移

开发主线的 Go `errors.ErrorData` 使用静态的 `AppendJSON(dst []byte) ([]byte, error)` 与 `AppendText(dst []byte, field string) ([]byte, bool)`，替代 `I18nData()/MapData` 的动态映射和反射格式化。`.luxo` 错误声明及构造参数不变，重新运行 `luxo gen`；手写 native 错误需要实现新接口。`ResourceError.ID` 使用 `errors.IntID(value)`、`errors.StringID(value)` 或 `errors.UUIDID(value)`，避免动态 ID 类型。

AppendJSON 成功必须返回合法 JSON，失败保留原始 dst 前缀并返回 error；可复用 `errors.DataWriter` 静态写入。AppendText 只提供请求字段的文本，缺失或失败时返回原始 dst 和 false；直接调用 i18n 时也可使用仅含字符串的 `i18n.Values`。Int/Duration 保留完整有符号 64 位整数，通用 JSON 保留数字原文，不经过浮点转换。内部错误不编码或插值 data，公开消息固定为 `error.internal`；开发模式才返回 cause。

这是冻结前的 Go 源码接口变更，不改变公开 JSON/Binary 的数值契约或二进制布局。Unary RPC 错误 data 已有上面的集成回归，不代表所有 SDK 路径与性能门禁全部通过。Float 写入错误传播已单独获得批准并实现，性能验收仍独立进行。

#### Beta 前的静态请求参数接口迁移

`Request.ParamJSON`、`ParamJSONOptional`、`ParamJSONNullable`、`ParamJSONOptionalNullable` 已删除。服务重新运行 `luxo gen`，普通 `.luxo` 与 `@native` 业务签名、合法 wire 布局不变。手写 Request 处理器改用 `ParamInt`、`ParamUUID`、`ParamDuration` 等具体类型 getter 及对应数组入口。通用 JSON 使用 `ParamRawJSON` / `ParamRawJSONArray` 保留数字原文，不再接受任意 Go 目标。本地结构化 JSON 参数由生成处理器通过 `ParamInput` 和 `ReadJSONInput` / `ReadJSONInput<Type>List` 直接读取；Binary 参数使用 `ParamMessage` / `ParamMessageArray`、生成的 `ReadLuxoInput` 和 `Decoder.Finish()`。

生成处理器区分缺省、显式 null 和具体值：仅缺省采用默认值，显式 null 清空可空默认值，非空参数收到 null 则报错。手写处理器需用 `HasParam` / `ParamIsNull` 保持同一语义。Binary Bytes/JSON 在同步处理器内借用请求存储，异步保留前必须复制。历史反射读取器仅存在于测试对照，正常构建不会加载。

`api.EncodeBinaryRequest` 的 JSON 参数也必须显式使用 `json.RawMessage` 文档。列表支持 `[]json.RawMessage`、原始 JSON 数组文档或仅含原始文档的 `[]any`；拒绝 map、struct、自定义 `MarshalJSON` 对象及标量的隐式转换。例如传入 ``json.RawMessage(`{"count":123456789012345678901234567890}`)``，而不是 Go map。合法文档及数字文本保持原始字节，非法输入返回 error 和 nil 请求正文。这是 Go 编码 API 的约束，不改变 wire 布局。

本地结构化 JSON 输入不再经过“JSON 转 Binary 再读模型”的中间往返。网关转发仍需校验参数并编码内部 Binary RPC 消息，这是网络边界编码，与本地模型读取不同。本项移除了任意目标的反射回退，不代表所有动态边界都已静态化，也不代表零编码、零分配或整体性能验收完成。

#### 请求日志采样

请求日志默认关闭；`LOG_REQUESTS=true` 开启后，成功请求默认每 100 条记录 1 条。开发或排障时再设置 `LOG_REQUESTS_FULL=true` 显式选择全量；单独设置它不会开启日志。错误绕过采样，但有界异步队列仍可丢弃并计数，不是可靠审计通道。指标和 Trace 采样独立。

显式 Go 配置中，`RouterOptions.RequestLogSampleEvery` 为 0 时使用默认 100，1 表示全量，其他 N 表示每 N 条成功请求记录 1 条。需要环境配置时先调用 `api.RouterOptionsFromEnv()`，再覆盖选项。生成的缓存与非缓存服务遵循同一环境策略。

#### NATS 任务重试与死信

`queue.NATSQueue` 使用 JetStream，不等同于非持久化的 Core NATS 事件广播。

网关的每次就绪检查结果最多复用一秒。

生成的应用、模块和流式网关通过 `/ready` 用现有凭据检查 NATS 连接。使用 NATS
队列时，设置 `LUXO_NATS_JETSTREAM_READINESS=true` 可要求只读的 JetStream
账户查询成功。只有允许发布 `$JS.API.INFO` 并接收回复的凭据才应启用该配置。
队列默认探针检查 broker 连接。生成的 Compose 会为其自带的 broker 启用严格检查。
Helm 使用外部 broker 时，请确认队列账户有上述权限，再显式启用
`nats.jetStreamReadiness`。`/health` 检测进程存活。

`MaxRetries` 按 JetStream 投递序号限制业务处理次数。即使进程在调用处理函数前停止，
这次投递也可能计入预算。同一订阅收到正在处理的任务副本时会等待当前尝试结束。
成功就丢弃副本。失败且还有预算时，优先在退避后使用已收到的连续投递，
否则发送延迟 NAK。等待重试的任务共用订阅的调度器。

预算耗尽后，即使进程重启，也只尝试将任务转存到 `<queue>.dlq`。
只有收到 JetStream 发布确认后才 ACK 原消息。转存失败时按 `RetryDelay`
指数退避，间隔最多一分钟。

这是至少一次转存，不是恰好一次：发布确认或原消息 ACK 丢失时，死信可能
重复，消费方仍需按业务任务标识幂等处理。队列流采用 `DiscardNew`，容量
限制生效时拒绝新写入，不通过删除未确认消息腾空间；存储容量和积压必须
由部署方监控。不得随意删除 durable consumer 或重置其投递状态来“恢复”任务。

#### Beta 前 Binary 数组写入接口迁移

普通 Binary 数组读写统一限制为 0～1,000,000 项。Go 的 `codec.AppendArrayHeader` 改为返回 `([]byte, error)`，`Encoder.WriteArrayHeader` 和类型化数组字段写入方法返回 `error`；Swift 的 `writeArrayHeader` 增加 `throws`。手写编码器须传播错误，客户端和服务须重新生成。生成参数、标量列表响应、流消息和事件均检查计数；内存事件在复制前拒绝超长列表。列式记录数保持独立限制，合法 wire 字节不变。

#### 有限 Float 写入接口迁移（验收中）

`codec.LuxoMarshaler.MarshalLuxo` 现在返回 `([]byte, error)`；事件重新运行 `luxo gen`，手写实现同步适配。Encoder 的 Float 单值、字段、数组写入和 ColumnarWriter 的 Float 列写入返回 `error`，拒绝 NaN/Infinity，失败不提交部分字段或列。`rpc.EncodeParams` 同样返回 `([]byte, error)`，不支持的值不再静默丢弃。NATS 编码失败时不发布消息，已有 `Emit` 的 error 返回不变。

生成模型/type 的 `WriteLuxo` 和全部 `WriteColumnar` 变体现在返回 `error`；`codec.AppendFixed64` 返回 `([]byte,error)`，`ResponseBuf.AppendFloat` 返回 `error`。嵌套事件、编译/native handler 和内部 RPC 均传递写入失败；直接使用 ResponseBuf 的调用方遇错必须丢弃本次输出。

生成的 Go 行式／列式模型 codec 和直接 JSON／Binary 输入读取按 `codec.MaxModelDepth` 限制对象深度为64层：根对象算1，列表不增加层数，JSON字段保留独立128层预算。直接调用这些Go方法可用 `errors.Is(err, codec.ErrModelDepth)` 检查超限；公开方法签名保持不变，需重新生成并匹配当前核心运行时。无结构字段的声明集可静态证明对象深度最多1层，保留原有直接路径。重复字段旧值、共享Schema转换、四SDK及完整覆盖／性能仍属beta验收范围。

`codec.ColumnarWriter.Bytes()` 现在返回 `([]byte, error)`，在修改输出缓冲前拒绝非空零列、非法行数/arena 大小、非正字段 ID 和列值数量不一致；失败返回 nil 字节，调用方必须检查错误。空列表仍为 `00 00 00`，选中全 null 列仍合法。列长度不一致或字段 ID 非法后需 `Reset()`；生成的直写代码已有 error 返回，不使用此缓冲辅助类型。本项接口迁移不等于未测负载的性能已通过。

流编码回调与 `StreamPayloadJSON` 返回 `([]byte,error)`，`TypedStream.Send` 和 `Dispatch*` 报告失败，不发送错误载荷。Schema 的五种 Binary→JSON 转换也返回 `([]byte,error)`，HTTP/WS/CLI 接住错误，不用整数、null 或默认分页掩盖坏响应。重新运行 `luxo gen`，并适配手写编码回调；普通 `.luxo` 和 native 业务方法的返回类型不变。

Native 流 handler 已接收生成的强类型参数快照并返回 `error`，在订阅 ACK 前完成鉴权、默认值和参数校验。正常返回先排空已接收消息再通知完成；业务错误携带结构化 data 终止当前订阅。网关传播 RPC 终止结果及载荷转换错误，不再依靠 void handler 静默结束。每次订阅使用独立 UInt64 编号；SDK 在断线时终止订阅，由调用方决定重新订阅，不承诺补发或连续交付。上述已实现契约不替代最终候选、设备及性能验收。

合法 wire、负零及有限次正规数保持不变，只检查实际写出的字段，没有反射或新增序列化往返。跨 SDK 重验、整链性能验收及冻结仍未完成。异步订阅者失败不能追溯到已完成的发布调用，也不意味着撤回先前有效消息或回滚数据库写入。

#### 积极采用最新稳定工具链

开发主线积极采用最新稳定工具链和有实际价值的稳定语言特性，不为兼容旧编译器本身而保留旧实现。正式 SDK 不依赖实验开关、nightly 编译器或预览 API。工具链升级不改变 wire 版本、字段 ID、整数精度和字段选择语义。

当前迁移目标为 Go 1.27.4+、TypeScript 7、Dart 3.13+、Kotlin 2.4.20；Swift 通过独立验收的 SDK 改动跟进最新稳定编译器。编译器版本与设备/运行时最低版本分开决策：升级 Kotlin、Swift 编译器，不等于必须淘汰旧 Android、iOS 设备。

JavaScript 开发与 SDK 联测的 Node 精确版本由 [`.node-version`](../.node-version) 统一指定；TS 和 Dart Web CI 共用此文件，不使用浮动主版本。安装依赖前通过 `sh scripts/check-node.sh` 核验实际 Node 版本；Studio 的联动构建同样调用核心脚本。旧版本、预览版本、无效版本文件或工具执行失败都阻断，不自动下载或安装。TS CI 的 pnpm 同样固定精确版本，并输出实际 Node、pnpm、TS 编译器版本。三个 TS 包的 Node 类型声明仅用于构建/测试，锁文件固定实际解析版本；不进入浏览器运行代码。client/React 继续输出 ES2022，Vite 插件的最低 Node 要求独立声明，不能把开发工具升级等同于浏览器或插件运行时兼容性验收。

Dart CI 在[工作流](../.github/workflows/test.yml)中分别锁定最低支持版本 3.13.0 和当前选定的稳定版本 3.13.4，共用同一套 analyze、VM、JavaScript/Wasm 与生成消费者检查。启动时核对实际编译器版本，版本漂移、预览渠道或工具执行失败都阻断，不把浮动 `stable` 当作可复现的验收基线。升级这个精确版本不提高 SDK 的最低要求，也不自动放行编译器变化带来的性能成本。

Dart Web 每个编译目标只编译一次[测试入口](../packages/dart/test/web_suite.dart)。只改其中的用例时，本地运行对应的 VM 测试和 Node 套件。修改 Dart README 会选中示例测试。修改 Dart 共享代码、测试辅助文件或包依赖时，各运行一次完整 VM 套件和 Node 套件。用 `--staged` 核对 Dart 时，临时快照用已有缓存执行 `dart pub get --offline`，缺包则停止。

Go 生成器与生成项目一起升级：数据库查询入口采用 `DB.QueryRows[T]`、`DB.QueryRow[T]`、`DB.QueryScalar[T]` 泛型方法，并保留已有包级调用兼容性，共用唯一实现。现有 `Query[T]`、创建/更新基类和 DataLoader 已复用泛型算法；模型 scanner、字段选择与编解码仍按 Schema 专门生成。`NativeResolver` 保留具体签名，不能改成声明独立类型参数的接口方法。

#### 本地按改动检查

在核心仓库根目录运行 `./scripts/check`。需要 Python 3.9+、项目要求的 Go 和受影响包的工具。默认比较 HEAD 与暂存、未暂存和未跟踪文件。没有改动时不跑测试。

| 命令 | 适用场景 |
| --- | --- |
| `./scripts/check --plan` | 先看选了哪些包、原因和准备执行的命令 |
| `./scripts/check --quick` | 开发时运行新增或改过的 Go 顶层测试和 TypeScript 测试文件。加 `--plan` 可先看选中范围 |
| `./scripts/check --run '^TestTransactionResultTypes$'` | 调试受影响包中的指定 Go 用例。没有匹配或全部跳过会失败 |
| `./scripts/check --base "$(git merge-base origin/main HEAD)"` | 检查整个分支，包含已提交的改动 |
| `./scripts/check --independent --plan` | 预览 CLI、适配器和 Go 横评模块的独立检查。去掉 `--plan` 即可执行 |
| `./scripts/check --all` | 完整检查 Go 并验证受影响的 SDK |

边写回归测试边用 `--quick`。Go 快测比较当前平台和构建标签下的测试函数，默认对照 HEAD，也支持 `--base` 指定基线和 `--staged` 只读暂存区。每个选中的测试名在包内必须唯一，且至少有一个实际通过的用例。独立的 Go 消费示例和横评模块需要生成配套文件，改动其测试时直接运行 `./scripts/check`。只改 Go 实现、测试辅助函数或夹具时，用 `--run` 指定已有测试。

TypeScript 快测使用本地依赖，运行 `packages/client`、`packages/react` 和 `packages/vite-plugin` 中有改动的 `.test.ts` 和 `.test.tsx` 文件。每个选中的文件至少要有一个用例通过。TypeScript 快测读取工作树，暂存区含 TypeScript 测试改动时会拒绝 `--staged`。提交前用 `./scripts/check` 核对反向依赖、静态检查和相关联测。

只改 Go 测试时选本包。改生产代码会追踪反向依赖、测试导入以及已知的生成代码使用方。无法确定范围时扩大到完整 Go 检查。检查器保留构建标签和并行设置，忽略继承的 Go 用例过滤和源码替换参数。

CLI 或适配器只更新本地 Luxo 模块的 ZIP 校验和时，默认检查会对比变更前后的依赖图，保留独立模块检查。有源码改动时，继续检查受影响的调用方。依赖图无法核实时运行全量 Go 检查。发版时另行核对归档内容。

Go 遍历包时会跳过嵌套的 `go.mod`。新增模块时要登记本地和 CI 检查，运行 `./scripts/check --module-layout` 核对暂存区的模块清单。改动 CLI 或 Go 适配器时，默认检查和提交钩子还会用依赖文件的临时副本，在 `go.work` 之外解析该模块的依赖，发现漏写的声明，不改原文件。

受影响的 Go 横评模块在临时工作区运行 vet 和测试。性能横评单独执行。修改共用的准备脚本会检查所有横评模块。只修改 PostgreSQL 横评模型、模板或对应的准备脚本时，仅重新生成和编译样例，无需启动数据库。修改列表编解码模型或模板时，重新生成 Luxo 和 Protobuf 源码，运行编解码往返和窄字段投影测试。修改模型还会核对编译器契约。修改其生成器、共用夹具准备代码或横评模块元数据也会执行这一检查。CI 用 `--base` 检查整次推送或 PR 的改动。浅克隆缺少基准提交时，`--independent` 检查 CLI 及所有已登记的适配器和 Go 横评模块。

改动 `tests/kotlin-consumer/` 时，通过临时回环端口提供仓库中的 Schema，用离线 Gradle 生成并编译这个消费者。

精确指定 `^TestTransactionResultTypes$` 这样的名称时，只在受影响且当前生效的测试文件含该名称的包里执行 vet 和测试。更宽的匹配模式保留全部受影响包。至少有一个实际用例通过，且所属测试组没有跳过，才算通过。提交前用不带参数的命令检查整批改动。

直接修改 SDK 会运行对应的本地检查。Go 改动间接影响客户端互通或编辑器时，计划会列出提示。加 `--all` 可用本机已有工具链一起验证。其他平台、性能和正式包消费仍由 CI 与发行验收覆盖。

只改普通 Go 测试、CLI 或语言服务器（`cmd/luxo/`、`cmd/luxo-lsp/` 和 `pkg/lsp/`）时，CI 跳过 SDK 任务。`go-only` 允许同时调整 `scripts/benchrun/` 下的 Go 基准夹具。这类 PR 跳过 SDK 共享夹具测试，仍构建 CLI，生成并测试外部 Go 项目，保留 Go 覆盖率、静态和性能检查。

PR 只修改 CLI 和语言服务器包内的普通 Go 文件时，跳过编译器及运行时竞态检查和模糊测试。改动范围仅扩大到编译器包（`ast`、`semantic`、`parser`、`lexer`、`codegen`、`token` 和 `formatter`）时，保留编译器竞态检查，跳过运行时竞态检查。共享协议、夹具、文档和 CI 改动执行更广的检查。

只修改 [TypeScript](../packages/vite-plugin/src/fixtures/go-consumer.ts.txt) 或 [Dart](../packages/dart/test/fixtures/go_consumer.dart.txt) 的联调模板时，CI 只运行对应 SDK 的检查。本地 `./scripts/check` 只跑读取相应模板的联调用例。增删模板、修改共用协议夹具或同时修改多个 SDK 时仍执行更广的检查。

符合条件的 Go PR 使用 `go-interop`，保留 Go 检查并用生成的客户端调用真实服务。Vite 验证 TypeScript，两个 Dart 版本均验证 VM、JavaScript 和 Wasm，Kotlin 验证两版枚举的直连和网关请求。修改已纳入的 Binary 字段选择、JSON 转换、锁文件契约或五个嵌套 Go 模块的校验和时，两组 Go 竞态检查都保留。修改共享协议夹具、其他传输实现、模块声明、工作流或发行版本时扩大范围。

只修改 `scripts/check` 及其测试时，CI 运行项目规则测试和静态检查。修改 `changed_sdk.py` 时追加 Dart 检查，修改 Kotlin 插件的构建脚本时追加 Kotlin 检查。CI 使用基线提交中的分类规则，修改分类器本身的 PR 会扩大检查范围。

合并时核对被测源码树、两个父提交和实际通过的 SDK 步骤。只修改 SDK 时可直接复用对应测试结果。涉及 Go 的变更仍需匹配的覆盖文件。证据不足时重新执行检查。只有同一 PR 的新提交可以取消其旧检查。

可选的[提交钩子](../scripts/pre-commit)运行 `./scripts/check --staged --static`，只查暂存区，不改写依赖文件。已有钩子请先核对再替换。钩子、`bash scripts/lint.sh` 和 CI 共用 [check-go.sh](../scripts/check-go.sh)。格式错误、工具缺失、解析失败和复杂度超过 25 都会阻断。升级 Go 后执行 `go install github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0` 重编检查器，用 `go version -m "$(command -v gocyclo)"` 查看构建工具链。

独立克隆本仓库后，先执行一次 `sh scripts/setup-modules.sh .`，建立候选模块的本地工作区；已有完整父工作区时无需重复创建。此脚本拒绝覆盖现有 `go.work`，不修改发行模块清单。`go test ./pkg/...` 不会进入嵌套模块，因此本地 lint 与 CI 会另外检查 CLI、PG、Redis、NATS 和 S3；适配器集成测试仍需对应服务配置。

macOS使用Colima时，testcontainers清理容器需要虚拟机内的Docker socket路径，而不是宿主机的路径。
先用`colima ssh -- test -S /var/run/docker.sock`核验；成功后可在测试命令前设置
`TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock`。不要通过禁用清理容器绕过挂载错误。

将 `LUXO_TEST_DATABASE_URL` 指向专用 PostgreSQL 测试库，供生成的测试消费者共用。每个消费者创建并清理自己的 schema。未设置时，有容器回退的夹具仍可单独运行。本地 lint 和 CI 都给代码生成器套件预留 75 分钟，用于构建和测试生成的消费者。测试库应与业务数据隔离。

Dart 字段提示在构建期使用已解析类型，支持 primary constructor 字段、局部别名、嵌套关联、列表/分页和内联回调；跨文件及 `part` 合并时隔离变量与客户端库。`Selected.value` 等 SDK 包装不会成为协议字段，显式 `select` 始终优先。默认生成目录与静态推断边界见 [Dart SDK](../packages/dart/README.md#compile-time-field-tracking)；不会在请求热路径分析源码。

升级覆盖生成器、生成消费者、构建/声明工具、理解语言语法的字段选择分析、CI 和文档，不只是修改 manifest。不支持的源码语法必须明确诊断，不能静默扩大字段选择。新特性应改善正确性、性能或可维护性；代码更短不代表运行更快。反射和热路径通用序列化仍然禁止。

构建锁定解析后的精确工具版本，发布证据记录这些版本。最低支持版本与当前稳定版本不同则分别验证，预览版放入独立定期兼容检查。基线与候选代码必须在相同工具链比较；编译器升级另用同一份代码做前后对比，不能靠重置基线隐藏回退。已发布产物保留原有环境要求；提高已发布包的最低编译器版本必须明确评审兼容性、选择版本号并提供迁移说明，不能在维护补丁中悄悄提高。

参考：[Go 1.27](https://go.dev/doc/go1.27)、[Dart 3.13](https://dart.dev/blog/announcing-dart-3-13)、[TypeScript 7](https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/)。

#### 性能阻断与已批准的功能成本

普通 PR 采样受影响的基准，确认每次操作的分配次数或字节数增加就阻断。共享 runner 的耗时用于定位。关键路径变更在合并前做定向严格验收，发版前按记录的基线跑完整矩阵。

每个版本至少采样 10 次。严格验收会复测显著的耗时增长（超过 5%）和分配增长，由第二组确认回退。基线为零且 benchstat 显示 `?` 时，按绝对增量判断。非法或缺失的样本不通过验收。原始样本与结果保留 14 天。[Tests 工作流](../.github/workflows/test.yml) 记录了 Go race、fuzz 和集成检查命令。

[已批准的功能成本](../scripts/benchgate/approved-costs.json) 记录精确基线、包、样例及绝对上限。两组采样都须满足对应上限。更换基线、改变指标或扩大预算需单独批准。发版时同时验证真实请求和 SDK 消费路径。

## AI 原生设计

[Luxo Skill](#agent-skill) 为编码代理提供从 `.luxo` Schema 出发、重新生成 Go 和 SDK、验证后端运行的命令。编译器检查类型、空安全和模式匹配的穷举性。业务行为改变后，运行对应的生成客户端与数据库测试。

## 开发进度

### Phase 1 — 编译器 ✅

编译器和 LSP 提供类型检查、空安全分析、诊断、补全和代码导航。[VS Code 扩展](../editors/vscode/README.md)

### Phase 2 — 代码生成 + 运行时 ✅

Luxo 生成 Go 入口、CRUD、类型化 SQL、关联批量加载、迁移和部署文件。[快速开始](#快速开始) · [PostgreSQL 迁移](#postgresql-迁移)

### Phase 3 — 多服务 + Binary ✅

Luvia 路由 HTTP、WebSocket 与原生 RPC。生成的网关、模块服务、Schema 导出及联邦查询共用同一份 Schema。[架构](#架构) · [实时流](#实时流)

### Phase 4 — 客户端 SDK ✅

[TypeScript](../packages/client/README.md)、[Dart](../packages/dart/README.md)、[Kotlin](../packages/kotlin/README.md)及 [Swift](https://github.com/light-speak/luxo-swift) 均有生成客户端。TypeScript 另有 [React](../packages/react/README.md) 和 [Vite](../packages/vite-plugin/README.md) 包。

### Phase 5 — 生产 + 生态（进行中）

已支持生成 Compose 和 Helm 配置。Luxo Studio 正在开发，HTTP/3、MCP Server 和 luxo-ai 仍在规划中。

## 贡献

Luxo 处于早期开发阶段，欢迎贡献代码、提出想法和反馈。

## 许可证

Apache-2.0 · Copyright 2026 light-speak
