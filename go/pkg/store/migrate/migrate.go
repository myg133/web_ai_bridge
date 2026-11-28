// Package migrate 是一个最小的数据库迁移执行器。
//
// # 为什么自己写
//
// golang-migrate / goose 这类工具都假定「一份 SQL 迁移文件跑一种数据库」。
// 而本项目需要**同一份业务 schema 在 SQLite 与 PostgreSQL 上都能建起来**，
// 语法差异必须由方言层处理。外部工具做不到这点，所以自己写一个最简执行器：
//
//   - 迁移是 Go 代码（不是一个 .sql 文件），因此可以用方言拼 SQL
//   - 版本记录在 schema_migrations 表
//   - 按版本号顺序应用，记录每个版本的描述与时间
//
// # 不做的事
//
//   - 不生成迁移文件（手写 Go 函数）
//   - 不解析 SQL（各迁移自己保证方言兼容）
//   - 不支持回滚到任意版本（只支持迁移到最新；回滚靠备份）
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
)

// Migrate 是一个迁移条目。
type Migrate struct {
	// Version 是版本号。用可排序的单调递增数字（如 20261128000100）。
	Version int64
	// Name 是人类可读名字（写进 schema_migrations）。
	Name string
	// Up 执行正向迁移。必须幂等：重跑同版本不应报错
	//（执行器保证不重跑，但手工调用时要能容忍）。
	Up func(ctx context.Context, tx *store.Tx) error
}

// ErrDuplicateVersion 表示迁移版本号重复。
var ErrDuplicateVersion = errors.New("migrate: duplicate version")

// Runner 执行迁移。
type Runner struct {
	db      *store.DB
	log     *slog.Logger
	entries []Migrate
}

// New 创建执行器。版本号必须唯一，否则立即报错（启动阶段就该发现）。
func New(db *store.DB, log *slog.Logger, entries []Migrate) (*Runner, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	seen := make(map[int64]bool, len(entries))
	for _, m := range entries {
		if m.Version <= 0 {
			return nil, fmt.Errorf("migrate: %s has invalid version %d", m.Name, m.Version)
		}
		if seen[m.Version] {
			return nil, fmt.Errorf("%w: %d", ErrDuplicateVersion, m.Version)
		}
		if m.Up == nil {
			return nil, fmt.Errorf("migrate: %s has nil Up", m.Name)
		}
		seen[m.Version] = true
	}
	sorted := make([]Migrate, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Version < sorted[j].Version })

	return &Runner{db: db, log: log, entries: sorted}, nil
}

// Applied 返回已应用的版本号（升序）。
func (r *Runner) Applied(ctx context.Context) ([]int64, error) {
	if err := r.ensureTable(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.DB().QueryContext(ctx,
		"SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("migrate: read applied: %w", err)
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ensureTable 建版本记录表（幂等）。
//
// 两个库都支持 IF NOT EXISTS，因此不需要方言分支。
func (r *Runner) ensureTable(ctx context.Context) error {
	const ddl = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`
	if _, err := r.db.DB().ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("migrate: create schema_migrations: %w", err)
	}
	return nil
}

// Up 应用所有未执行的迁移。返回实际执行的数量。
//
// 每个迁移在**独立事务**里执行：一个失败不会留下半截 schema，
// 且已成功的版本保持已应用状态（重试时只跑剩下的）。
func (r *Runner) Up(ctx context.Context) (int, error) {
	if err := r.ensureTable(ctx); err != nil {
		return 0, err
	}
	applied, err := r.Applied(ctx)
	if err != nil {
		return 0, err
	}
	done := make(map[int64]bool, len(applied))
	for _, v := range applied {
		done[v] = true
	}

	count := 0
	for _, m := range r.entries {
		if done[m.Version] {
			continue
		}
		start := time.Now()
		err := r.db.InTx(ctx, func(tx *store.Tx) error {
			if err := m.Up(ctx, tx); err != nil {
				return fmt.Errorf("migrate %d (%s): %w", m.Version, m.Name, err)
			}
			// 迁移代码统一写 ?，这里按方言改写为 $1/$2（PG 要求）
			q := bind("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
				tx.Dialect())
			_, err := tx.ExecContext(ctx, q,
				m.Version, m.Name, time.Now().UTC().Format(time.RFC3339))
			return err
		})
		if err != nil {
			return count, err
		}
		count++
		r.log.Info("migration applied",
			"version", m.Version, "name", m.Name,
			"durationMs", time.Since(start).Milliseconds())
	}
	if count == 0 {
		r.log.Debug("database schema up to date", "versions", len(r.entries))
	}
	return count, nil
}

// Pending 返回尚未应用的版本号（诊断用）。
func (r *Runner) Pending(ctx context.Context) ([]int64, error) {
	applied, err := r.Applied(ctx)
	if err != nil {
		return nil, err
	}
	done := make(map[int64]bool, len(applied))
	for _, v := range applied {
		done[v] = true
	}
	var out []int64
	for _, m := range r.entries {
		if !done[m.Version] {
			out = append(out, m.Version)
		}
	}
	return out, nil
}

// bind 把 "?" 占位符替换为方言对应的形式。
//
// 为什么迁移里统一写 "?"：手写 $1/$2 容易数错，而 SQLite 侧又必须是 ?。
// 迁移代码写 ?，这里按方言改写。替换是**位置无关**的（逐个扫描）。
func bind(query string, d dialect.Dialect) string {
	var b []byte
	n := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		if c == '?' {
			n++
			b = append(b, d.Placeholder(n)...)
			continue
		}
		b = append(b, c)
	}
	return string(b)
}

// Bind 把迁移 SQL 里的 "?" 占位符改写为方言对应的形式。
//
// 迁移代码一律写 "?"：手写 $1/$2 容易数错，而 SQLite 侧必须是 ?。
// Exec / Query 前必须过这一层，否则 PG 会报「syntax error at or near ?」。
func Bind(query string, d dialect.Dialect) string { return bind(query, d) }

// Exec 执行一条方言无关的 SQL（自动改写占位符）。
func Exec(ctx context.Context, tx *store.Tx, query string, args ...any) error {
	_, err := tx.ExecContext(ctx, Bind(query, tx.Dialect()), args...)
	return err
}

// Query 执行一条方言无关的查询。
func Query(ctx context.Context, tx *store.Tx, query string, args ...any) (*sql.Rows, error) {
	return tx.QueryContext(ctx, Bind(query, tx.Dialect()), args...)
}

// DDL 描述一段建表语句，按方言组装。
//
// 迁移里最容易出方言差异的就是类型名与自增主键写法，
// 这里把它们收进一处，避免每个迁移各写一遍 if。
type DDL struct {
	d dialect.Dialect
}

// NewDDL 创建 DDL 助手。
func NewDDL(tx *store.Tx) *DDL { return &DDL{d: tx.Dialect()} }

// AutoID 返回自增主键列定义（含 PRIMARY KEY）。
func (g *DDL) AutoID() string { return g.d.AutoIncrement() + " PRIMARY KEY" }

// Bool 返回布尔列类型。
func (g *DDL) Bool() string { return g.d.BoolType() }

// Timestamp 返回带时区时间戳列类型。
func (g *DDL) Timestamp() string { return g.d.TimestampType() }

// Now 返回当前时刻表达式。
func (g *DDL) Now() string { return g.d.Now() }
