// Package dialect 抽象 SQL 方言差异，使同一份 schema 与查询能跑在
// SQLite 与 PostgreSQL 上。
//
// # 为什么需要这一层
//
// 两个库的差异不在「SQL 语法」这个层面（SELECT / INSERT / UPDATE 都一样），
// 而在**类型、函数、DDL 细节、并发模型**四处。若不抽象，业务层会散落大量
// `if driver == "sqlite"`，每加一处查询就多一个分支。
//
// # 抽象什么，不抽象什么
//
// 抽象（差异真实存在且会影响正确性）：
//   - 自增主键的写法（AUTOINCREMENT vs GENERATED ... AS IDENTITY）
//   - 当前时间函数（CURRENT_TIMESTAMP 精度不同 / now() 仅 PG 有）
//   - 布尔表示（SQLite 无 BOOLEAN，存 0/1）
//   - 时间戳类型（TIMESTAMPTZ 仅 PG 有）
//   - UPSERT 的冲突目标写法
//   - 连接池的并发约束（SQLite 单写者）
//
// 不抽象（强行统一会得不偿失）：
//   - 全文检索、JSONB 运算符、窗口函数的细节
//   - 事务隔离级别的语义（SQLite 只有串行化写）
//   - 迁移工具本身（用一套自研的、最简的）
//
// 后一类如果将来真需要，应当在 Dialect 上加具体的能力查询方法
// （如 SupportsJSONB()），而不是试图做一个「万能 SQL 生成器」。
package dialect

import (
	"fmt"
	"strings"
	"time"
)

// Kind 是数据库类型。
type Kind string

const (
	// SQLite 是单文件嵌入式库。适合单机、开发、边缘部署。
	SQLite Kind = "sqlite"
	// Postgres 是服务端库。适合多副本、需要行级锁与 JSONB 的部署。
	Postgres Kind = "postgres"
)

// Dialect 描述一种数据库的方言差异。
//
// 所有方法都必须是**纯函数**（无 IO），这样可以在测试里直接断言生成结果，
// 不需要真连数据库。
type Dialect interface {
	// Kind 返回数据库类型。
	Kind() Kind

	// DriverName 返回 database/sql 的驱动名（sql.Open 的第一个参数）。
	DriverName() string

	// AutoIncrement 返回「自增整数主键」的列定义片段。
	//
	// 调用方拼接：`id ` + d.AutoIncrement() + ` PRIMARY KEY`
	AutoIncrement() string

	// Now 返回「当前时刻」的 SQL 表达式。
	//
	// 为什么不用 CURRENT_TIMESTAMP：SQLite 的它只到秒级，且返回 TEXT；
	// PG 的它返回 timestamptz。用各自的毫秒级表达式更可控。
	Now() string

	// BoolType 返回布尔列的类型名。
	BoolType() string

	// TimestampType 返回「带时区时间戳」的列类型名。
	TimestampType() string

	// Placeholder 返回第 n 个（从 1 开始）绑定参数占位符。
	//
	// SQLite: ? （不区分序号）
	// PG:     $1, $2, ...
	Placeholder(n int) string

	// UpsertClause 返回 INSERT 的冲突处理子句。
	//
	// conflictCols 是冲突判定列（如 ["session_id", "scope"]）。
	// 返回空串表示该方言不支持，调用方须退化为「先查后写」。
	//
	// 调用方拼接：
	//   INSERT INTO t (...) VALUES (...) + d.UpsertClause(cols) + " SET ..."
	UpsertClause(conflictCols []string) string

	// MaxOpenConns 返回建议的连接池上限。
	//
	// SQLite 没有真正的并发写（写操作串行），开太多连接只会增加
	// SQLITE_BUSY 概率，因此给 1～2。PG 可以开大。
	MaxOpenConns() int

	// SupportsConcurrentWrite 报告是否支持多连接并发写。
	//
	// SQLite 全库写锁 —— 上层据此决定要不要把「大批量写入」串行化。
	SupportsConcurrentWrite() bool

	// JSONType 返回 JSON 列类型（SQLite: TEXT，PG: JSONB）。
	JSONType() string

	// SupportsPartialIndex 报告是否支持 CREATE INDEX ... WHERE。
	SupportsPartialIndex() bool
}

// ForKind 按类型返回方言实现。
func ForKind(k Kind) (Dialect, error) {
	switch k {
	case SQLite:
		return sqliteDialect{}, nil
	case Postgres:
		return postgresDialect{}, nil
	default:
		return nil, fmt.Errorf("dialect: unknown database kind %q (want %q or %q)",
			k, SQLite, Postgres)
	}
}

// ParseKind 解析配置里的数据库类型字符串（大小写不敏感，容忍别名）。
func ParseKind(raw string) (Kind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sqlite", "sqlite3":
		return SQLite, nil
	case "postgres", "postgresql", "pg", "pgsql":
		return Postgres, nil
	default:
		return "", fmt.Errorf("dialect: unknown database kind %q", raw)
	}
}

// ---- SQLite ----

type sqliteDialect struct{}

func (sqliteDialect) Kind() Kind         { return SQLite }
func (sqliteDialect) DriverName() string { return "sqlite" }

// AutoIncrement SQLite 用 AUTOINCREMENT（INTEGER PRIMARY KEY 已是 rowid 别名）。
func (sqliteDialect) AutoIncrement() string { return "INTEGER" }

// Now SQLite 的 CURRENT_TIMESTAMP 只有秒级精度且返回 TEXT。
// strftime 给毫秒级，格式与 PG 的 timestamptz 文本表示兼容。
func (sqliteDialect) Now() string {
	return `strftime('%Y-%m-%d %H:%M:%f+00:00', 'now')`
}

// BoolType SQLite 无 BOOLEAN（3.23+ 有但存的是 0/1，类型亲和性模糊）。
// 用 INTEGER 显式表达，避免「看起来是布尔其实是文本」的意外。
func (sqliteDialect) BoolType() string { return "INTEGER" }

func (sqliteDialect) TimestampType() string { return "TEXT" }

// Placeholder SQLite 用匿名 ?，与序号无关。
func (sqliteDialect) Placeholder(int) string { return "?" }

// UpsertClause SQLite 3.24+ 支持 ON CONFLICT。
func (sqliteDialect) UpsertClause(cols []string) string {
	if len(cols) == 0 {
		return ""
	}
	return " ON CONFLICT (" + strings.Join(cols, ", ") + ")"
}

// MaxOpenConns SQLite 写操作串行；保留 1 个写连接 + 少量读连接。
//
// 注意 actual 上限还要靠 DSN 的 busy_timeout 配合，否则并发写会直接
// 返回 SQLITE_BUSY 而不是等待。
func (sqliteDialect) MaxOpenConns() int { return 1 }

func (sqliteDialect) SupportsConcurrentWrite() bool { return false }

// ---- PostgreSQL ----

type postgresDialect struct{}

func (postgresDialect) Kind() Kind         { return Postgres }
func (postgresDialect) DriverName() string { return "pgx" }

// AutoIncrement PG 的 SERIAL 已不推荐，用 IDENTITY 标准形式。
func (postgresDialect) AutoIncrement() string { return "BIGINT GENERATED ALWAYS AS IDENTITY" }

func (postgresDialect) Now() string { return "now()" }

func (postgresDialect) BoolType() string { return "BOOLEAN" }

func (postgresDialect) TimestampType() string { return "TIMESTAMPTZ" }

// Placeholder PG 用 $n，必须与参数顺序一致。
func (postgresDialect) Placeholder(n int) string { return fmt.Sprintf("$%d", n) }

// UpsertClause PG 与 SQLite 语法一致（PG 9.5+）。
func (postgresDialect) UpsertClause(cols []string) string {
	if len(cols) == 0 {
		return ""
	}
	return " ON CONFLICT (" + strings.Join(cols, ", ") + ")"
}

func (postgresDialect) MaxOpenConns() int { return 20 }

func (postgresDialect) SupportsConcurrentWrite() bool { return true }

// DefaultBusyTimeout 是 SQLite 等锁的默认时长。
//
// 没有它并发写会立刻失败而不是等待 —— 这是 SQLite 最常见的部署问题。
// 上层在拼 DSN 时应当带上。
const DefaultBusyTimeout = 5 * time.Second

// JSONType 返回 JSON 列的类型名。
//
// SQLite 无原生 JSON 类型（3.38+ 的 JSONB 是 BLOB 的别名，读写行为不同），
// 用 TEXT 存 JSON 文本最稳妥。PG 用 JSONB 以获得索引与运算符能力。
//
// 迁移里存审计 payload 等半结构化数据时用它。
func (sqliteDialect) JSONType() string { return "TEXT" }

// JSONType PostgreSQL 用 JSONB（可索引、可查询内部字段）。
func (postgresDialect) JSONType() string { return "JSONB" }

// PartialIndexPredicate 返回「部分索引」可用的谓词写法。
//
// 两个库都支持 CREATE INDEX ... WHERE <pred>，语法一致，
// 因此这里只为对齐调用方的写法（避免有人误以为 SQLite 不支持）。
func (sqliteDialect) SupportsPartialIndex() bool   { return true }
func (postgresDialect) SupportsPartialIndex() bool { return true }
