# 持久化层设计：异构 DB 适配

> 阶段：适配层已完成（表设计未开始）。
> 代码：`go/pkg/store/{dialect,migrate}`

## 一、为什么自己写适配层

评估过的方案与取舍：

| 方案 | 不支持的理由 |
|---|---|
| **GORM** | 表结构走进标签/反射，「异构」反而更麻烦；PG 专有类型（JSONB / 数组）要另开 escape hatch |
| **sqlc** | 代码生成要额外构建步骤；同一份 `.sql` 无法同时适配两种方言 |
| **sqlx (Rust)** | 语言不同 |
| **ent** | 同上，且 schema 用 DSL 定义，方言差异仍在 DSL 里散落 |

本项目的查询复杂度不高（会话、run 记录、审计事件），手写 SQL 足够。
因此只提供四样东西：

```
store.Open()      连接池 + 启动即验证连通性
store.InTx()      事务助手（保证成对，不留半开事务）
store/dialect     方言抽象（类型 / 函数 / 占位符 / 并发约束）
store/migrate     迁移执行器（迁移是 Go 代码，可拼方言）
```

## 二、抽象什么，不抽象什么

**这是本设计最重要的边界。** 试图做「万能 SQL 生成器」是已知的失败路径 ——
最终会变成一个无法维护的中间层。

### 抽象（差异真实存在且影响正确性）

| 差异 | SQLite | PostgreSQL | 抽象方法 |
|---|---|---|---|
| 自增主键 | `INTEGER PRIMARY KEY` | `BIGINT GENERATED ALWAYS AS IDENTITY` | `AutoIncrement()` |
| 当前时刻 | `strftime('%Y-%m-%d %H:%M:%f+00:00','now')` | `now()` | `Now()` |
| 布尔类型 | 无 `BOOLEAN`（存 0/1） | `BOOLEAN` | `BoolType()` |
| 时间戳 | `TEXT` | `TIMESTAMPTZ` | `TimestampType()` |
| 占位符 | `?`（与序号无关） | `$1, $2, ...` | `Placeholder(n)` |
| UPSERT | `ON CONFLICT (...)` | `ON CONFLICT (...)` | `UpsertClause(cols)` |
| 并发写 | 单写者（全库写锁） | 多连接并发 | `SupportsConcurrentWrite()` / `MaxOpenConns()` |

### 不抽象（强行统一得不偿失）

- 全文检索、JSONB 运算符、窗口函数的细节
- 事务隔离级别的语义（SQLite 只有串行化写）
- SQL 语法本身（SELECT / INSERT / UPDATE 两边一致）

后者如果将来真需要，应当在 `Dialect` 上加**能力查询方法**（如 `SupportsJSONB()`），
而不是试图统一语义。

## 三、被踩过的坑（已在代码里注释）

### 1. SQLite 的 `busy_timeout`

不设时并发写会**立即**返回 `SQLITE_BUSY`，而不是等锁。这是 SQLite
最常见的部署事故。

`Open` 自动补齐 DSN：

```go
dsn + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
```

WAL 让「写的同时能读」（否则读写互相阻塞），且不改变单写者约束。
外键默认是**关**的，必须显式开。

调用方已自定义 DSN（含 `?` 或 `_pragma=`）时不覆盖。

### 2. `CURRENT_TIMESTAMP` 只有秒级精度

SQLite 的它返回 `TEXT` 且精确到秒，同一秒内的事件排序会错乱。
审计与 run 记录都需要毫秒级，因此用 `strftime('%f')`。

### 3. 迁移里的占位符

迁移代码统一写 `?`（手写 `$1/$2` 容易数错），执行前过 `migrate.Bind()`
改写为方言形式。这个坑第一次写迁移必踩：SQLite 下全绿，PG 下
`syntax error at or near "?"`。

**已知限制**：`Bind` 无法区分 SQL 字符串字面量里的 `?` 与占位符。
迁移里不要在字面量中写 `?`（用绑定参数代替）。测试里显式断言了这个限制。

### 4. 事务失败不能覆盖原始错误

```go
// 回滚失败不覆盖原始错误 —— 原始错误更有诊断价值。
if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
    log.Warn("rollback failed", "err", rbErr)
}
return err   // 返回原始错误
```

调用方要看到 `"constraint violated"` 而不是 `"rollback failed"`。

## 四、事务语义

```go
db.InTx(ctx, func(tx *store.Tx) error {
    // 任何 error 返回 → 回滚；nil → 提交
    // 事务漏提交/漏回滚是最常见的资源泄漏源，统一入口保证成对
})
```

`ReadOnly(ctx, fn)` 是只读变体（`sql.TxOptions{ReadOnly: true}`）。

**迁移的每个版本在独立事务里跑**：一个失败不留半截 schema，
已成功的版本保持已应用状态（重跑只跑剩下的）。

## 五、迁移机制

```go
type Migrate struct {
    Version int64                                    // 单调递增，如 20261128000100
    Name    string
    Up      func(ctx, tx *store.Tx) error            // 必须是 Go 代码，才能拼方言
}
```

版本记录在 `schema_migrations(version, name, applied_at)`。

**为什么迁移是 Go 代码而不是 .sql 文件**：同一份业务 schema 要在两种方言上
建起来，语法差异必须由方言层处理。外部工具（golang-migrate / goose）都假定
「一份 SQL 一个数据库」。

迁移里用 `DDL` 助手拼类型：

```go
g := migrate.NewDDL(tx)
ddl := "CREATE TABLE sessions (" +
    "id " + g.AutoID() + ", " +
    "revoked " + g.Bool() + " NOT NULL DEFAULT 0, " +
    "last_seen " + g.Timestamp() + " NOT NULL DEFAULT " + g.Now() + ")"
migrate.Exec(ctx, tx, ddl)
```

## 六、部署形态

| 场景 | 建议 |
|---|---|
| 开发 / 单机 / 边缘 | SQLite（单文件，零运维） |
| 多副本 / 需要行级锁 / JSONB | PostgreSQL |
| 未配置 DSN | `store.ErrNotConfigured` —— **由上层决定**退化为纯内存还是启动失败 |

**连接数**（方言默认值）：

- SQLite: `MaxOpenConns = 1`（写操作串行；开太多只会增加 `SQLITE_BUSY` 概率）
- PostgreSQL: `MaxOpenConns = 20`

## 七、迁移注意事项（PG 与 SQLite 的行为差异）

上表设计时会遇到这些**语义**差异，需要写入表设计文档：

| 项 | SQLite | PostgreSQL | 影响 |
|---|---|---|---|
| 自动提交 | 默认 autocommit，DDL 也在事务里 | 同 | 无差异 |
| `ALTER TABLE` | 支持有限（3.35+ 有所改善） | 完整 | 复杂改表在 SQLite 上可能要重建表 |
| 索引 `IF NOT EXISTS` | 支持 | 支持 | 无差异 |
| 唯一约束 | 支持 | 支持 | 无差异 |
| 部分索引（WHERE 子句） | 支持 | 支持 | 无差异 |
| 并发写 | 全库锁 | MVCC | **审计/事件表高并发写入时，SQLite 需要应用层串行化** |
| 大字段 | TEXT 无限制 | TEXT / BYTEA | 无差异 |

## 八、未做的事（表设计阶段再定）

- 具体表结构（sessions / runs / audit outbox / tool 目录缓存）
- 租户作用域怎么落（`Site.TenantID` 现在零赋值，启用前必须定"从哪一刻开始赋值"）
- 会话历史的持久化策略（内存 + 宿主持久化是现有设计，**不进平台库**）
- 审计事件的 outbox 表（平台契约 C12 要求哈希由平台数据库函数写入，
  我们只能提交事件体）

## 九、验证方式

| 层 | 方式 |
|---|---|
| 方言 | 单测断言两处方言在 8 个差异点上**都不同**，且同一段建表代码生成的目标 SQL 符合各自预期 |
| store | **真跑 SQLite**：事务提交/回滚、并发写 8×5 不报 BUSY、文件持久化 |
| migrate | **真跑 SQLite**：乱序注册按序执行、重跑幂等、失败不留半截 schema、版本不记录 |
| PG | 本机无 PG，只验证「连不上时报错而非 panic」；实际执行验证留给部署环境 |
