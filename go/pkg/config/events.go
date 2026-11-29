package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 事件常量（契约 §9.10）。
const (
	// EventConfigChanged 是平台/租户层配置变更。
	EventConfigChanged = "config.changed"
	// EventConfigUserChanged 是用户层配置变更。
	EventConfigUserChanged = "config.user.changed"
	// EventAppDisabled 表示应用被停用。
	EventAppDisabled = "app.disabled"
	// EventAppEnabled 表示应用被恢复。
	EventAppEnabled = "app.enabled"
)

// Event 是平台推送的事件（长轮询 Get 的结果）。
type Event struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Scope       string   `json:"scope"`
	OccurredAt  string   `json:"occurredAt"`
	AppID       string   `json:"appId"`
	TenantID    string   `json:"tenantId"`
	UserID      string   `json:"userId,omitempty"`
	Revision    string   `json:"revision"`
	ChangedKeys []string `json:"changedKeys,omitempty"`
	TraceID     string   `json:"traceId,omitempty"`
}

// EventPoller 用长轮询接收平台事件。
//
// # 为什么是长轮询而不是 webhook
//
// 平台没有向模块入站的链路（INTEGRATION-GUIDE §12：无 HMAC 签名头，
// 没有反代）。因此只能我们出站长轮询。
//
// # 事件是加速信号，不是正确性保证
//
// 契约 §9.10：忽略事件也能靠 TTL 收敛。所以这里的设计原则是
// 「收不到不致命」——任何错误都只记录并重试，不退出。
//
// # 多副本
//
// 平台事件总线是进程内的，轮询可能落在没有该事件的实例上。
// **每个副本都必须独立轮询**；webhook 不是可靠广播。
type EventPoller struct {
	client   *http.Client
	baseURL  string
	token    string
	appID    string
	log      *slog.Logger
	lastID   string
	waitSecs int
	// onConfigChanged 在收到配置变更事件时调用。
	onConfigChanged func(ev Event)
}

// PollerConfig 是 EventPoller 的构造参数。
type PollerConfig struct {
	// BaseURL 是平台根地址。
	BaseURL string
	// Token 是服务令牌。
	Token string
	// AppID 是应用标识。
	AppID string
	// Log 可选。
	Log *slog.Logger
	// HTTP 可替换（测试用）。注意：长轮询要求客户端超时大于 wait，
	// 因此默认 client 的超时会单独设置。
	HTTP *http.Client
	// OnConfigChanged 是配置变更回调。
	OnConfigChanged func(ev Event)
}

// NewEventPoller 创建事件轮询器。
func NewEventPoller(cfg PollerConfig) *EventPoller {
	h := cfg.HTTP
	if h == nil {
		// 长轮询 wait 最长 30s，客户端超时给 45s（留网络余量）
		h = &http.Client{Timeout: 45 * time.Second}
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	appID := cfg.AppID
	if appID == "" {
		appID = "aibridge"
	}
	return &EventPoller{
		client:          h,
		baseURL:         strings.TrimRight(cfg.BaseURL, "/"),
		token:           cfg.Token,
		appID:           appID,
		log:             log,
		waitSecs:        25,
		onConfigChanged: cfg.OnConfigChanged,
	}
}

// LastID 返回上次收到的事件 id（诊断用）。
func (p *EventPoller) LastID() string { return p.lastID }

// Run 启动轮询循环，直到 ctx 取消。
//
// 循环语义（契约 §6）：
//   - 200 → 处理事件，用新 id 作为 since 继续
//   - 204 → 超时无事件，立即重新挂起
//   - 其他错误 → 退避后重试（**不退出**，事件只是加速信号）
func (p *EventPoller) Run(ctx context.Context) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		ev, err := p.pollOnce(ctx)
		switch {
		case err == context.Canceled || err == context.DeadlineExceeded:
			return

		case err != nil:
			// 网络/服务错误：退避重试。不退出 —— 配置仍会靠 TTL 收敛。
			p.log.Debug("event poll failed", "err", err, "backoff", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < maxBackoff {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			continue

		case ev == nil:
			// 204：正常超时，立即重挂。重置退避。
			backoff = time.Second
			continue
		}

		// 收到事件
		backoff = time.Second
		p.lastID = ev.ID
		p.handle(*ev)
	}
}

// handle 分发事件。
//
// 未知类型必须忽略并正常返回（契约 §9.10）—— 平台将来会加新类型，
// 我们的旧版本不能因此报错。
func (p *EventPoller) handle(ev Event) {
	switch ev.Type {
	case EventConfigChanged, EventConfigUserChanged:
		p.log.Info("config change event",
			"type", ev.Type, "scope", ev.Scope, "revision", ev.Revision,
			"changedKeys", len(ev.ChangedKeys))
		if p.onConfigChanged != nil {
			p.onConfigChanged(ev)
		}

	case EventAppDisabled:
		// 平台已定义但**当前没有触发点**（INTEGRATION-GUIDE §6）。
		// 只记录，不做停服 —— 避免为未实现的行为写逻辑。
		p.log.Warn("received app.disabled (platform does not emit this yet)")

	case EventAppEnabled:
		p.log.Warn("received app.enabled (platform does not emit this yet)")

	default:
		// 未知类型：忽略。这是契约要求，不是妥协。
		p.log.Debug("ignoring unknown event type", "type", ev.Type, "id", ev.ID)
	}
}

// pollOnce 发一次长轮询。
//
// 返回 (nil, nil) 表示 204 超时（没有事件）。
func (p *EventPoller) pollOnce(ctx context.Context) (*Event, error) {
	u := fmt.Sprintf("%s/api/apps/%s/events?wait=%d",
		p.baseURL, p.appID, p.waitSecs)
	if p.lastID != "" {
		u += "&since=" + url.QueryEscape(p.lastID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return nil, fmt.Errorf("events: %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var ev Event
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil {
		return nil, fmt.Errorf("events: decode: %w", err)
	}
	return &ev, nil
}
