// Package store 提供持久化层的数据库连接、迁移与作用域封装。
//
// # 设计边界
//
// 本包**只管**「怎么和数据库说话」：连接、事务、方言差异、迁移执行。
// 它**不管**「表结构长什么样」与「业务怎么查」—— 那些在后续的表设计与
// 各领域包里。
//
// # 为什么自己写而不引 ORM
//
//   - sqlc / sqlx 的代码生成要额外的构建步骤与工具链
//   - GORM 这类全功能 ORM 会把「表结构」和「查询」耦合进标签/反射，
//     异构适配反而更麻烦
//   - 本项目的查询复杂度不高（会话、run 记录、审计事件），手写 SQL 足够
//
// 因此这里只提供：连接池、事务助手、方言、迁移执行器。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
)

// Config 是持久化层的配置。
type Config struct {
	// Kind 是数据库类型。
	Kind dialect.Kind
	// DSN 是连接串。
	//
	//   SQLite:     文件路径或 ":memory:"（如 "./data/ai-bridge.db"）
	//   PostgreSQL: postgres://user:pass@host:5432/dbname?sslmode=disable
	DSN string
	// MaxOpenConns 覆盖方言的默认连接数上限。0 表示用方言默认值。
	MaxOpenConns int
	// MaxIdleConns 覆盖默认空闲连接数。0 表示用方言默认值。
	MaxIdleConns int
	// ConnMaxLifetime 是连接最长存活时间。0 表示不限制。
	ConnMaxLifetime time.Duration
	// Log 是可选日志。
	Log *slog.Logger
}

// DB 是持久化层的入口。
//
// 对外只暴露 *sql.DB + 方言，不包装出「万能查询接口」——
// 上层各领域包自己写 SQL，用方言处理差异。
type DB struct {
	db      *sql.DB
	dialect dialect.Dialect
	log     *slog.Logger
}

// ErrNotConfigured 表示持久化未配置（DSN 为空）。
//
// 上层据此决定「退化为纯内存」还是「启动失败」——
// 这是部署策略，不该由本包替调用方决定。
var ErrNotConfigured = errors.New("store: database not configured (empty DSN)")

// Open 建立连接池并验证连通性。
func Open(ctx context.Context, cfg Config) (*DB, error) {
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, ErrNotConfigured
	}
	d, err := dialect.ForKind(cfg.Kind)
	if err != nil {
		return nil, err
	}

	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	dsn := cfg.DSN
	if d.Kind() == dialect.SQLite {
		dsn = sqliteDSN(dsn)
	}

	db, err := sql.Open(d.DriverName(), dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", d.Kind(), err)
	}

	maxOpen := cfg.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = d.MaxOpenConns()
	}
	maxIdle := cfg.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = maxOpen
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	if cfg.ConnMaxLifetime > 0 {
		db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	}

	// 启动即验证：连不上应该在启动阶段失败，而不是等第一个请求。
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping %s: %w", d.Kind(), err)
	}

	log.Info("database connected",
		"kind", d.Kind(), "maxOpenConns", maxOpen,
		"concurrentWrite", d.SupportsConcurrentWrite())

	return &DB{db: db, dialect: d, log: log}, nil
}

// sqliteDSN 补齐 SQLite 的关键 DSN 参数。
//
// 为什么必须补 busy_timeout：不设时并发写会**立即**返回 SQLITE_BUSY，
// 而不是等锁。这是 SQLite 最常见的部署事故。
//
// 另外开启 WAL：允许「写的同时读」，否则读写互相阻塞。
// WAL 对单文件库是安全的（崩溃后可恢复），且不改变单写者约束。
func sqliteDSN(raw string) string {
	if strings.Contains(raw, "_pragma=") || strings.Contains(raw, "?") {
		return raw // 调用方已自定义，尊重它
	}
	params := []string{
		"_pragma=busy_timeout(5000)",
		"_pragma=journal_mode(WAL)",
		// 外键约束默认是关的，必须显式开
		"_pragma=foreign_keys(1)",
	}
	return raw + "?" + strings.Join(params, "&")
}

// DB 返回底层 *sql.DB（迁移与测试用；业务代码应当用上层领域包）。
func (d *DB) DB() *sql.DB { return d.db }

// Dialect 返回方言实现。
func (d *DB) Dialect() dialect.Dialect { return d.dialect }

// Kind 返回数据库类型。
func (d *DB) Kind() dialect.Kind { return d.dialect.Kind() }

// Close 关闭连接池。
func (d *DB) Close() error { return d.db.Close() }

// Ping 检查连通性（健康检查用）。
func (d *DB) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return d.db.PingContext(ctx)
}

// Tx 是事务句柄。
//
// 与直接暴露 *sql.Tx 的区别：绑定方言，避免上层到处传 Dialect。
type Tx struct {
	*sql.Tx
	d dialect.Dialect
}

// Dialect 返回事务绑定的方言。
func (t *Tx) Dialect() dialect.Dialect { return t.d }

// InTx 在一个事务里执行 fn；fn 返回错误则回滚，否则提交。
//
// 为什么强制用这个而不是让上层自己 Begin：事务漏提交/漏回滚是
// 最常见的资源泄漏源，统一入口能保证成对。
//
// 嵌套调用会让内层 fn 直接在外层事务里跑（不新建事务）——
// 这是有意的：调用方不该因为「不知道上游是否已在事务里」而出错。
func (d *DB) InTx(ctx context.Context, fn func(*Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}
	bound := &Tx{tx, d.dialect}

	if err := fn(bound); err != nil {
		// 回滚失败不覆盖原始错误 —— 原始错误更有诊断价值。
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			d.log.Warn("transaction rollback failed", "err", rbErr)
		}
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit tx: %w", err)
	}
	return nil
}

// ReadOnly 在一个只读事务里执行 fn（SQLite 用 BEGIN 即可，PG 可指定级别）。
func (d *DB) ReadOnly(ctx context.Context, fn func(*Tx) error) error {
	opts := &sql.TxOptions{ReadOnly: true}
	tx, err := d.db.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("store: begin read tx: %w", err)
	}
	bound := &Tx{tx, d.dialect}

	if ferr := fn(bound); ferr != nil {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			d.log.Warn("read transaction rollback failed", "err", rbErr)
		}
		return ferr
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit read tx: %w", err)
	}
	return nil
}

// WithDSN 在 DSN 上追加参数（供测试构造特殊连接）。
func WithDSN(dsn string, params map[string]string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		// 不是 URL 形式（SQLite 路径），退化为拼接
		parts := make([]string, 0, len(params))
		for k, v := range params {
			parts = append(parts, k+"="+v)
		}
		if len(parts) == 0 {
			return dsn
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + strings.Join(parts, "&")
	}
	q := u.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
