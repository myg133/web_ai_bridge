package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// IngestResponse 是平台 /api/audit/ingest 的响应（契约 §5）。
type IngestResponse struct {
	Accepted   []string    `json:"accepted"`
	Duplicates []string    `json:"duplicates"`
	Rejected   []Rejection `json:"rejected"`
}

// Rejection 是一条被拒的事件。
type Rejection struct {
	EventID string `json:"eventId"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Dispatcher 把 outbox 里的事件投递到平台。
//
// 投递语义（契约 §5 / §8.2）：
//   - 批量上限 100（超过整批 400）
//   - 500 / 429 **必须重试**（写链故障，事件未入链）
//   - 4xx（除 429）不重试 —— 是配置或实现错误，重试也是白费
//   - duplicates 视为成功（平台已入链过）
type Dispatcher struct {
	outbox *Outbox
	url    string
	token  string
	client *http.Client
	log    *slog.Logger

	// MaxAttempts 超过后退避到"死信"（默认 10）。
	MaxAttempts int
	// BatchSize 单批条数（默认 20，留余量给 100 的硬上限）。
	BatchSize int
}

// DispatcherConfig 是 Dispatcher 的构造参数。
type DispatcherConfig struct {
	Outbox *Outbox
	// BaseURL 是平台根地址，如 https://platform.internal。
	BaseURL string
	// Token 是服务令牌（sat.…）。
	Token string
	// Client 可替换（测试用）。
	Client *http.Client
	// Log 可选。
	Log *slog.Logger
	// MaxAttempts 重试上限，0 用默认 10。
	MaxAttempts int
	// BatchSize 单批条数，0 用默认 20；超过 100 会被收敛。
	BatchSize int
}

// NewDispatcher 创建投递器。
func NewDispatcher(cfg DispatcherConfig) *Dispatcher {
	c := cfg.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	batch := cfg.BatchSize
	if batch <= 0 {
		batch = 20
	}
	if batch > MaxBatchSize {
		batch = MaxBatchSize
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 10
	}
	return &Dispatcher{
		outbox:      cfg.Outbox,
		url:         trimSlash(cfg.BaseURL) + "/api/audit/ingest",
		token:       cfg.Token,
		client:      c,
		log:         log,
		MaxAttempts: maxAttempts,
		BatchSize:   batch,
	}
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// FlushOnce 执行一轮投递，返回投递成功的事件数。
//
// 不睡眠、不重试循环 —— 由调用方按间隔反复调用（便于测试与优雅关闭）。
func (d *Dispatcher) FlushOnce(ctx context.Context) (int, error) {
	events, err := d.outbox.Pending(ctx, d.BatchSize)
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}

	ids := make([]string, len(events))
	payloads := make([]json.RawMessage, len(events))
	for i, e := range events {
		ids[i] = e.EventID
		payloads[i] = json.RawMessage(e.Payload)
	}

	body, err := json.Marshal(map[string]any{"events": payloads})
	if err != nil {
		return 0, fmt.Errorf("audit: marshal batch: %w", err)
	}

	status, resp, err := d.post(ctx, body)
	switch {
	case err != nil:
		// 网络错误：当作可重试
		_ = d.outbox.MarkFailed(ctx, ids, d.MaxAttempts, err)
		return 0, err

	case status == http.StatusOK:
		// 部分成功也是 200：accepted + duplicates 都算成功，rejected 是逐条失败
		delivered := append(append([]string{}, resp.Accepted...), resp.Duplicates...)
		if err := d.outbox.MarkDelivered(ctx, delivered); err != nil {
			return 0, err
		}
		if len(resp.Rejected) > 0 {
			// 被拒的事件重试也不会成功（是内容问题），标记为失败并计入 attempts
			rejIDs := make([]string, len(resp.Rejected))
			var firstMsg string
			for i, r := range resp.Rejected {
				rejIDs[i] = r.EventID
				if i == 0 {
					firstMsg = r.Code + ": " + r.Message
				}
			}
			// 用 maxAttempts-1 让它很快进死信：内容错误重试无意义
			_ = d.outbox.MarkFailed(ctx, rejIDs, 1, fmt.Errorf("rejected: %s", firstMsg))
			d.log.Warn("audit events rejected by platform",
				"count", len(resp.Rejected), "firstCode", resp.Rejected[0].Code)
		}
		return len(delivered), nil

	case status == http.StatusTooManyRequests:
		// 限流：退避重试（配额 600/分钟/应用）
		err := fmt.Errorf("audit: rate limited (429)")
		_ = d.outbox.MarkFailed(ctx, ids, d.MaxAttempts, err)
		return 0, err

	case status >= 500:
		// 写链故障：**必须重试**（契约：此时事件没入链）
		err := fmt.Errorf("audit: platform unavailable (%d)", status)
		_ = d.outbox.MarkFailed(ctx, ids, d.MaxAttempts, err)
		return 0, err

	default:
		// 4xx（除 429）：配置或实现错误，重试无意义 → 快速进死信
		err := fmt.Errorf("audit: rejected with %d", status)
		_ = d.outbox.MarkFailed(ctx, ids, 1, err)
		return 0, err
	}
}

// post 发一次 ingest 请求。
func (d *Dispatcher) post(ctx context.Context, body []byte) (int, IngestResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return 0, IngestResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.token)

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, IngestResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// 读一点 body 便于排障，但不当作响应解析
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, IngestResponse{},
			fmt.Errorf("audit ingest %d: %s", resp.StatusCode, string(bytes.TrimSpace(detail)))
	}

	var parsed IngestResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return resp.StatusCode, IngestResponse{}, fmt.Errorf("audit: decode ingest response: %w", err)
	}
	return resp.StatusCode, parsed, nil
}

// Run 启动投递循环，直到 ctx 取消。
//
// interval 是轮询间隔（建议 2s——outbox 是本地表，查询很便宜）。
// 用轮询而不是信号驱动：outbox 可能被其他进程/协程写入，
// 轮询能自然覆盖"写入后没通知"的情况。
func (d *Dispatcher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := d.FlushOnce(ctx)
			if err != nil {
				// 不刷屏：投递失败是常态（平台可能短暂不可用），
				// 用 Debug 级别，真正的告警靠 DeadLetterCount 指标。
				d.log.Debug("audit flush failed", "err", err.Error())
				continue
			}
			if n > 0 {
				d.log.Debug("audit events delivered", "count", n)
			}
		}
	}
}
