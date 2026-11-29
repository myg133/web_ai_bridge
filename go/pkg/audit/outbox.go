package audit

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/migrate"
)

// Outbox 是审计事件的本地队列。
//
// 表结构对齐契约 §8.2，仅作最小扩展：
//   - 加 tenant_id 便于按租户排查
//   - payload 用方言的 JSON 类型（SQLite TEXT / PG JSONB）
//
// 投递语义是**至少一次**：投递成功才标记 delivered_at。
// 重复投递由平台的 eventId 幂等兜住。
type Outbox struct {
	db *store.DB
}

// NewOutbox 创建 outbox 访问对象。
func NewOutbox(db *store.DB) *Outbox { return &Outbox{db: db} }

// Migration 返回建表迁移。
//
// 版本号选 20261129000100：可排序、单调递增，与既有约定一致。
func Migration() migrate.Migrate {
	return migrate.Migrate{
		Version: 20261129000100,
		Name:    "audit_outbox",
		Up: func(ctx context.Context, tx *store.Tx) error {
			g := migrate.NewDDL(tx)
			d := tx.Dialect()
			ddl := `CREATE TABLE IF NOT EXISTS aibridge_audit_outbox (
	event_id        TEXT PRIMARY KEY,
	tenant_id       TEXT NOT NULL,
	payload         ` + d.JSONType() + ` NOT NULL,
	created_at      ` + g.Timestamp() + ` NOT NULL,
	attempts        INTEGER NOT NULL DEFAULT 0,
	next_attempt_at ` + g.Timestamp() + ` NOT NULL,
	delivered_at    ` + g.Timestamp() + `,
	last_error      TEXT
)`
			if err := migrate.Exec(ctx, tx, ddl); err != nil {
				return err
			}
			// 部分索引：只索引未投递的行。
			// 已投递的行会持续累积，若全量索引，索引体积会随时间无限增长。
			idx := `CREATE INDEX IF NOT EXISTS idx_aibridge_outbox_pending
	ON aibridge_audit_outbox (next_attempt_at) WHERE delivered_at IS NULL`
			return migrate.Exec(ctx, tx, idx)
		},
	}
}

// Enqueue 把事件写入 outbox。
//
// 必须在**业务事务内**调用（契约 §8.2「业务操作与 outbox 同事务」），
// 因此参数是 *store.Tx 而不是 *store.DB。
//
// 同一 eventId 重复入队是幂等的（INSERT ... ON CONFLICT DO NOTHING），
// 这样重试路径不需要先查后写。
func Enqueue(ctx context.Context, tx *store.Tx, ev *Event) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	// 敏感键在入队前就地清理：平台会整条拒绝含敏感键的事件，
	// 与其让它在投递阶段反复失败，不如现在就脱敏并继续。
	cleanBefore, removedBefore := SanitizeMap(ev.Before)
	cleanAfter, removedAfter := SanitizeMap(ev.After)
	if len(removedBefore) > 0 || len(removedAfter) > 0 {
		ev.Before, ev.After = cleanBefore, cleanAfter
	}

	payload, err := ev.MarshalPayload()
	if err != nil {
		return fmt.Errorf("audit: marshal payload: %w", err)
	}

	now := time.Now().UTC()
	d := tx.Dialect()
	upsert := d.UpsertClause([]string{"event_id"})
	q := migrate.Bind(`INSERT INTO aibridge_audit_outbox
		(event_id, tenant_id, payload, created_at, attempts, next_attempt_at)
		VALUES (?, ?, ?, ?, 0, ?)`+upsert+` DO NOTHING`,
		d)

	_, err = tx.ExecContext(ctx, q,
		ev.EventID, ev.TenantID, string(payload), now, now)
	if err != nil {
		return fmt.Errorf("audit: enqueue: %w", err)
	}
	return nil
}

// Pending 返回一批待投递的事件（按 next_attempt_at 升序）。
//
// limit 会被收敛到 MaxBatchSize（契约硬上限 100）。
func (o *Outbox) Pending(ctx context.Context, limit int) ([]PendingEvent, error) {
	if limit <= 0 || limit > MaxBatchSize {
		limit = MaxBatchSize
	}
	q := migrate.Bind(`SELECT event_id, tenant_id, payload, attempts
		FROM aibridge_audit_outbox
		WHERE delivered_at IS NULL AND next_attempt_at <= ?
		ORDER BY next_attempt_at ASC
		LIMIT ?`, o.db.Dialect())

	rows, err := o.db.DB().QueryContext(ctx, q, time.Now().UTC(), limit)
	if err != nil {
		return nil, fmt.Errorf("audit: query pending: %w", err)
	}
	defer rows.Close()

	var out []PendingEvent
	for rows.Next() {
		var (
			p       PendingEvent
			payload string
		)
		if err := rows.Scan(&p.EventID, &p.TenantID, &payload, &p.Attempts); err != nil {
			return nil, err
		}
		p.Payload = []byte(payload)
		out = append(out, p)
	}
	return out, rows.Err()
}

// PendingEvent 是一条待投递事件。
type PendingEvent struct {
	EventID  string
	TenantID string
	Payload  []byte
	Attempts int
}

// MarkDelivered 标记投递成功。
func (o *Outbox) MarkDelivered(ctx context.Context, eventIDs []string) error {
	if len(eventIDs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for _, id := range eventIDs {
		q := migrate.Bind(
			`UPDATE aibridge_audit_outbox SET delivered_at = ? WHERE event_id = ?`,
			o.db.Dialect())
		if _, err := o.db.DB().ExecContext(ctx, q, now, id); err != nil {
			return fmt.Errorf("audit: mark delivered %s: %w", id, err)
		}
	}
	return nil
}

// MarkFailed 记录一次投递失败并安排下次重试。
//
// 退避：1s → 2s → 4s … 上限 5 分钟（契约 §8.2）。
// 超过 maxAttempts（默认 10）的事件仍留在表里但不再被 Pending 取出 ——
// 这样能人工排查与重放，而不是直接删掉。
func (o *Outbox) MarkFailed(ctx context.Context, eventIDs []string, maxAttempts int, cause error) error {
	if maxAttempts <= 0 {
		maxAttempts = 10
	}
	now := time.Now().UTC()
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	if len(msg) > 500 {
		msg = msg[:500]
	}

	for _, id := range eventIDs {
		// 先读当前 attempts 以算退避（并发下略有竞争，但投递器是单协程，
		// 多副本时各自持有独立 outbox，因此不构成正确性问题）
		var attempts int
		q := migrate.Bind(
			`SELECT attempts FROM aibridge_audit_outbox WHERE event_id = ?`,
			o.db.Dialect())
		if err := o.db.DB().QueryRowContext(ctx, q, id).Scan(&attempts); err != nil {
			if err == sql.ErrNoRows {
				continue
			}
			return fmt.Errorf("audit: read attempts %s: %w", id, err)
		}
		attempts++

		next := now.Add(backoff(attempts))
		if attempts > maxAttempts {
			// 超过上限：推到很远，不再被取出（等价于死信，但保留数据可重放）
			next = now.Add(100 * 365 * 24 * time.Hour)
		}

		uq := migrate.Bind(`UPDATE aibridge_audit_outbox
			SET attempts = ?, next_attempt_at = ?, last_error = ? WHERE event_id = ?`,
			o.db.Dialect())
		if _, err := o.db.DB().ExecContext(ctx, uq, attempts, next, msg, id); err != nil {
			return fmt.Errorf("audit: mark failed %s: %w", id, err)
		}
	}
	return nil
}

// backoff 返回第 n 次失败后的退避时长：1s,2s,4s,...,上限 5 分钟。
func backoff(attempts int) time.Duration {
	const (
		base = time.Second
		max  = 5 * time.Minute
	)
	if attempts <= 0 {
		return base
	}
	// 用位移算 2^(n-1)，避免溢出的保守上限
	shift := attempts - 1
	if shift > 20 {
		return max
	}
	d := base << shift
	if d > max {
		return max
	}
	return d
}

// DeadLetterCount 返回已超过重试上限的事件数（诊断用）。
func (o *Outbox) DeadLetterCount(ctx context.Context) (int, error) {
	// next_attempt_at 被推到 100 年后即视为死信
	q := migrate.Bind(`SELECT count(*) FROM aibridge_audit_outbox
		WHERE delivered_at IS NULL AND next_attempt_at > ?`, o.db.Dialect())
	far := time.Now().UTC().Add(50 * 365 * 24 * time.Hour)
	var n int
	if err := o.db.DB().QueryRowContext(ctx, q, far).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}
