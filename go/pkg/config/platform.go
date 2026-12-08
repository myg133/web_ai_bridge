package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// 平台配置读取的默认值（契约 §9.6）。
const (
	// defaultTTL 是平台未下发 x-base-config-ttl 时的缓存有效期。
	defaultTTL = 120 * time.Second
	// minTTL / maxTTL 是平台侧限定范围（INTEGRATION-GUIDE §4.2）。
	minTTL = 10 * time.Second
	maxTTL = 300 * time.Second
	// PollInterval 是轮询间隔（契约 §9.6「运行期默认 30s 轮询」）。
	PollInterval = 30 * time.Second
)

// PlatformSource 从平台读取配置。
//
// # 定位
//
// **只读**。写入只经平台 UI（服务令牌写配置返回 403，契约 §9.7）。
//
// # 与 v1.md 的差异
//
// 契约正文说读配置用「服务间签名」，实际平台实现是**服务令牌**
// （INTEGRATION-GUIDE §4.2 标注 ✅ 已实现）。以指南为准。
//
// # 必须带 tenantId
//
// 服务令牌读配置时必须带 tenantId，缺了返回 400 CONFIG_TARGET_INVALID。
// 返回的是**租户级**有效值（default → platform → tenant，不含用户层）。
type PlatformSource struct {
	client   *http.Client
	baseURL  string
	token    string
	appID    string
	tenantID string

	// 部署拓扑配置：平台不管这些，从环境变量带过来
	deploy deploySettings

	// log 用于配置异常的告警（如配置值相互矛盾）。
	log *slog.Logger

	mu       sync.RWMutex
	settings Settings
	revision string
	etag     string
	ttl      time.Duration
	loadedAt time.Time

	watchOnce sync.Once
	watch     chan Change

	// forceNext 为 true 时，下一次 Load 会绕过 ETag 全量拉取。
	//
	// 契约 §9.6（2026-12-08 修订）已把这写成**硬要求**：
	//
	//   > 收到 config.changed → 无视 TTL / ETag，立即全量拉取并应用
	//   > 没有事件时按 TTL 轮询，If-None-Match 只用于省流量，
	//   > **不要**用 ETag 或 revision 的值判断"变没变"
	//   > 重连/重启后第一次拉取**不要**带 If-None-Match
	//
	// 早期草案用 `W/"<revision>"` 作 ETag，而 revision 进程重启后归零，
	// 会让客户端拿到 304 永远读不到新配置（我方实测发现并反馈）。
	forceNext atomic.Bool
}

type deploySettings struct {
	Addr    string
	ChatURL string
	EmbedJS string
	// UpstreamMCP 暂留环境变量：数组+对象结构，契约 schema 子集
	// 能否表达需实测，且它是运维配置而非业务策略。
	UpstreamMCP []upstream.Spec
}

// PlatformConfig 是 PlatformSource 的构造参数。
type PlatformConfig struct {
	// BaseURL 是平台根地址，如 https://platform.internal。
	BaseURL string
	// Token 是服务令牌（sat.…）。
	Token string
	// AppID 是应用标识（"aibridge"）。
	AppID string
	// TenantID 是租户标识，**必填**。
	TenantID string
	// Deploy 是部署拓扑配置（从环境变量来）。
	Deploy Settings
	// HTTP 可替换（测试用）。
	HTTP *http.Client
	// Log 可选。
	Log *slog.Logger
}

// NewPlatformSource 创建平台配置来源。
func NewPlatformSource(cfg PlatformConfig) (*PlatformSource, error) {
	if strings.TrimSpace(cfg.TenantID) == "" {
		return nil, fmt.Errorf("config: platform source requires TenantID " +
			"(service token cannot read config without it)")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, fmt.Errorf("config: platform source requires a service token")
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("config: platform source requires BaseURL")
	}
	appID := ResolveAppID(cfg.AppID)
	h := cfg.HTTP
	if h == nil {
		h = &http.Client{Timeout: 15 * time.Second}
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &PlatformSource{
		log:      log,
		client:   h,
		baseURL:  strings.TrimRight(cfg.BaseURL, "/"),
		token:    cfg.Token,
		appID:    appID,
		tenantID: cfg.TenantID,
		deploy: deploySettings{
			Addr:        cfg.Deploy.Addr,
			ChatURL:     cfg.Deploy.ChatURL,
			EmbedJS:     cfg.Deploy.EmbedJS,
			UpstreamMCP: cfg.Deploy.UpstreamMCP,
		},
		ttl: defaultTTL,
	}, nil
}

// Name 返回 "platform"。
func (p *PlatformSource) Name() string { return "platform" }

// Watch 返回变更通知通道。
//
// 与 EnvSource 不同，平台配置可以热更新 —— 收到通知后调用方应重新 Load。
func (p *PlatformSource) Watch() <-chan Change {
	p.watchOnce.Do(func() { p.watch = make(chan Change, 1) })
	return p.watch
}

// NotifyChanged 由事件轮询器调用，通知有配置变更。
//
// 非阻塞：通道满时丢弃（调用方会靠 TTL 或下次轮询收敛，
// 事件只是加速信号 —— 契约 §9.10）。
func (p *PlatformSource) NotifyChanged(revision string) {
	// 强制下一次 Load 全量拉取（绕过 ETag）——
	// 事件已明确告诉我们"配置变了"，不能再信任 ETag。
	p.forceNext.Store(true)

	p.watchOnce.Do(func() { p.watch = make(chan Change, 1) })
	select {
	case p.watch <- Change{Revision: revision}:
	default:
	}
}

// Load 读取配置。
//
// 实现契约 §9.6 的规则：
//   - 带上 If-None-Match；304 时返回上次的配置（不重新解析）
//   - 成功时按 x-base-config-ttl 设置缓存有效期
//   - 单个键缺失 → 用 descriptor 默认值
func (p *PlatformSource) Load(ctx context.Context) (Settings, error) {
	p.mu.RLock()
	cached := p.settings
	etag := p.etag
	loadedAt := p.loadedAt
	ttl := p.ttl
	p.mu.RUnlock()

	// 事件说"变了"→ 无视 TTL 与 ETag，强制全量拉取
	force := p.forceNext.Swap(false)
	if force {
		loadedAt = time.Time{} // 让下面的 TTL 判断失效
		etag = ""              // 不带 If-None-Match
	}

	// TTL 内直接用缓存（不必回源）
	if !force && !loadedAt.IsZero() && time.Since(loadedAt) < ttl {
		return cached, nil
	}

	items, revision, newETag, newTTL, notModified, err := p.fetch(ctx, etag)
	if err != nil {
		// 拉取失败：有缓存就用缓存（last-known-good）
		if !loadedAt.IsZero() {
			return cached, nil
		}
		return Settings{}, err
	}
	if notModified {
		// 304：内容没变。刷新 loadedAt 让缓存继续有效 ——
		// 304 意味着平台侧 revision 未变，缓存内容仍然正确。
		p.mu.Lock()
		p.loadedAt = time.Now()
		out := p.settings
		p.mu.Unlock()
		return out, nil
	}

	settings := p.build(items)
	p.mu.Lock()
	p.settings = settings
	p.revision = revision
	p.etag = newETag
	p.ttl = newTTL
	p.loadedAt = time.Now()
	p.mu.Unlock()

	return settings, nil
}

// Revision 返回最近一次成功读取的平台 revision。
func (p *PlatformSource) Revision() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.revision
}

// TTL 返回当前生效的缓存有效期（平台下发，10–300s）。
func (p *PlatformSource) TTL() time.Duration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ttl
}

// fetch 调 GET /api/config/apps/{appId}。
func (p *PlatformSource) fetch(ctx context.Context, etag string) (
	items []configItem, revision, newETag string, ttl time.Duration, notModified bool, err error,
) {
	ttl = defaultTTL
	url := fmt.Sprintf("%s/api/config/apps/%s?scope=effective&tenantId=%s",
		p.baseURL, p.appID, p.tenantID)

	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if rerr != nil {
		return nil, "", "", ttl, false, rerr
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, rerr := p.client.Do(req)
	if rerr != nil {
		return nil, "", "", ttl, false, fmt.Errorf("config: fetch: %w", rerr)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return nil, "", etag, p.parseTTL(resp.Header), true, nil
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", "", ttl, false, fmt.Errorf(
			"config: platform returned %d: %s", resp.StatusCode,
			strings.TrimSpace(string(raw)))
	}

	// revision 的类型必须宽容：平台实测返回**数字**（`"revision":1`），
	// 而事件里的 revision 是**字符串**（`"revision":"13"`）。
	// 声明成 string 会导致整条响应解码失败
	// （实测：json: cannot unmarshal number into Go struct field
	//  .revision of type string）—— 与之前 Inbound.TrustLevel 同类问题。
	// 契约 2026-12-08 起：etag 是**内容摘要**（对有效值取哈希），
	// 且同时出现在**响应体**与 header。优先取 body（更规范），回退 header。
	var parsed struct {
		Revision flexibleString `json:"revision"`
		ETag     string         `json:"etag"`
		Items    []configItem   `json:"items"`
	}
	if derr := json.NewDecoder(resp.Body).Decode(&parsed); derr != nil {
		return nil, "", "", ttl, false, fmt.Errorf("config: decode: %w", derr)
	}

	respETag := parsed.ETag
	if respETag == "" {
		respETag = resp.Header.Get("ETag")
	}
	return parsed.Items, string(parsed.Revision), respETag,
		p.parseTTL(resp.Header), false, nil
}

// parseTTL 解析 x-base-config-ttl，收敛到契约限定的范围。
//
// 范围是平台侧限定（INTEGRATION-GUIDE §4.2：10–300 秒）。
// 越界时收敛而不是报错 —— 配置读失败的影响远大于 TTL 略偏。
func (p *PlatformSource) parseTTL(h http.Header) time.Duration {
	raw := h.Get("x-base-config-ttl")
	if raw == "" {
		return defaultTTL
	}
	secs := ParsePositiveInt(raw)
	if secs == 0 {
		return defaultTTL
	}
	d := time.Duration(secs) * time.Second
	if d < minTTL {
		return minTTL
	}
	if d > maxTTL {
		return maxTTL
	}
	return d
}

// configItem 是平台返回的一项配置。
type configItem struct {
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Source string          `json:"source"`
}

// build 把平台返回的 items 转换为 Settings。
//
// 部署拓扑项（Addr/ChatURL/EmbedJS/UpstreamMCP）不从平台读，
// 始终取传入的 env 值 —— 它们不是"应用配置"。
func (p *PlatformSource) build(items []configItem) Settings {
	s := Settings{
		Addr:         p.deploy.Addr,
		ChatURL:      p.deploy.ChatURL,
		EmbedJS:      p.deploy.EmbedJS,
		AppID:        p.appID,
		TenantID:     p.tenantID,
		UpstreamMCP:  p.deploy.UpstreamMCP,
		ConfigSource: "platform",
	}

	// 先填 descriptor 默认值，平台值覆盖之。
	// 这样"平台没配某一项"时仍有合理行为（契约 §9.6 规则 6）。
	s.MaxTrustLevel = core.TrustAct
	s.DefaultTrustLevel = core.TrustAssist

	// 键名含 appId，因此逐项比对完整键名
	kMax := ConfigKey(p.appID, SuffixMaxTrustLevel)
	kDef := ConfigKey(p.appID, SuffixDefaultTrustLevel)
	kOrg := ConfigKey(p.appID, SuffixAllowedOrigins)

	for _, it := range items {
		switch it.Key {
		case kMax:
			if lvl := parseTrust(it.Value); lvl != 0 {
				s.MaxTrustLevel = lvl
			}
		case kDef:
			if lvl := parseTrust(it.Value); lvl != 0 {
				s.DefaultTrustLevel = lvl
			}
		case kOrg:
			s.AllowedOrigins = parseStringList(it.Value)
		}
	}

	// 会话默认信任度不能超过门禁上限。
	//
	// 平台允许配出 defaultTrustLevel(assist) > maxTrustLevel(guide) 这种
	// 语义矛盾的组合（实测遇到）。不 clamp 的话：
	//   - 新会话被设为 assist，随后被 clampTrust 收敛到 guide
	//   - 行为其实也对，但"配置说的是 A、实际是 B"很难排障
	// 因此这里显式 clamp，并**记录下来**（否则日志与平台配置对不上，
	// 排查时会怀疑读错配置）。
	if s.DefaultTrustLevel > s.MaxTrustLevel {
		p.log.Warn("defaultTrustLevel exceeds maxTrustLevel, clamping",
			"configuredDefault", s.DefaultTrustLevel.String(),
			"maxTrustLevel", s.MaxTrustLevel.String(),
			"effectiveDefault", s.MaxTrustLevel.String())
		s.DefaultTrustLevel = s.MaxTrustLevel
	}
	return s
}

// parseTrust 解析信任度值（"act" 或 3 都接受）。
func parseTrust(raw json.RawMessage) core.TrustLevel {
	if len(raw) == 0 {
		return 0
	}
	lvl, err := core.ParseTrustJSON(bytes.TrimSpace(raw))
	if err != nil {
		return 0
	}
	return lvl
}

// parseStringList 解析字符串数组。
func parseStringList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	// 容忍单字符串（平台可能对 stringList 返回值做简化）
	var one string
	if err := json.Unmarshal(raw, &one); err == nil && one != "" {
		return []string{one}
	}
	return nil
}

// flexibleString 同时接受 JSON 字符串与数字。
//
// 为什么需要：同一概念在不同端点用了不同 JSON 类型 ——
// 配置响应里 revision 是数字（`"revision":1`），
// 事件里是字符串（`"revision":"13"`）。
// 写死任一类型都会在另一处解不出来。
type flexibleString string

func (f *flexibleString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexibleString(s)
		return nil
	}
	// 数字：保留原文（避免 1 → 1.0 这种浮点转换）
	*f = flexibleString(string(b))
	return nil
}
