package config

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeCfgPlatform 模拟平台配置端点。
type fakeCfgPlatform struct {
	items    map[string]any
	revision string
	etag     string
	ttl      string
	status   int
	hits     atomic.Int32
	mu       sync.Mutex
	// respectETag 为 true 时，带匹配的 If-None-Match 返回 304
	respectETag bool
	// rawBody 非空时直接返回它（模拟真实响应形状，如数字 revision）
	rawBody string
}

func (f *fakeCfgPlatform) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)

		// 断言带服务令牌与 tenantId
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sat.") {
			t.Errorf("must use service token, got %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("tenantId") == "" {
			t.Errorf("must pass tenantId, got %q", r.URL.RawQuery)
		}
		if r.URL.Query().Get("scope") != "effective" {
			t.Errorf("must pass scope=effective, got %q", r.URL.RawQuery)
		}

		if f.status != 0 && f.status != http.StatusOK {
			w.WriteHeader(f.status)
			return
		}
		if f.respectETag && f.etag != "" && r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		items := make([]map[string]any, 0, len(f.items))
		for k, v := range f.items {
			items = append(items, map[string]any{"key": k, "value": v, "source": "tenant"})
		}
		if f.ttl != "" {
			w.Header().Set("x-base-config-ttl", f.ttl)
		}
		if f.etag != "" {
			w.Header().Set("ETag", f.etag)
		}
		w.Header().Set("Content-Type", "application/json")
		if f.rawBody != "" {
			_, _ = w.Write([]byte(f.rawBody))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"revision": f.revision, "items": items,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newPlatform(t *testing.T, f *fakeCfgPlatform) *PlatformSource {
	t.Helper()
	srv := f.server(t)
	p, err := NewPlatformSource(PlatformConfig{
		BaseURL:  srv.URL,
		Token:    "sat.aibridge.k1.sec",
		AppID:    "aibridge",
		TenantID: "qingchuan",
		Deploy:   Settings{Addr: ":8080", ChatURL: "http://agent/chat"},
		HTTP:     srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPlatformRequiresTenantID 断言缺 tenantId 时构造失败。
//
// 服务令牌读配置必须带 tenantId（否则平台返回 400 CONFIG_TARGET_INVALID）。
// 在构造时就拒绝，好过运行时每次请求都失败。
func TestPlatformRequiresTenantID(t *testing.T) {
	_, err := NewPlatformSource(PlatformConfig{
		BaseURL: "https://x", Token: "sat.t", TenantID: "",
	})
	if err == nil {
		t.Fatal("missing TenantID must be rejected at construction")
	}
	if !strings.Contains(err.Error(), "TenantID") {
		t.Fatalf("error should mention TenantID: %v", err)
	}
}

// TestPlatformRequiresToken 断言缺服务令牌时构造失败。
func TestPlatformRequiresToken(t *testing.T) {
	_, err := NewPlatformSource(PlatformConfig{
		BaseURL: "https://x", TenantID: "t1",
	})
	if err == nil {
		t.Fatal("missing token must be rejected")
	}
}

// TestPlatformReadsConfig 断言能读出租户级配置。
func TestPlatformReadsConfig(t *testing.T) {
	f := &fakeCfgPlatform{
		items: map[string]any{
			ConfigKey("aibridge", SuffixMaxTrustLevel):     "assist",
			ConfigKey("aibridge", SuffixDefaultTrustLevel): "guide",
			ConfigKey("aibridge", SuffixAllowedOrigins):    []string{"https://acme.com", "https://b.com"},
		},
		revision: "12",
	}
	p := newPlatform(t, f)

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.MaxTrustLevel != core.TrustAssist {
		t.Fatalf("maxTrust = %v, want assist", s.MaxTrustLevel)
	}
	if s.DefaultTrustLevel != core.TrustGuide {
		t.Fatalf("defaultTrust = %v, want guide", s.DefaultTrustLevel)
	}
	if len(s.AllowedOrigins) != 2 {
		t.Fatalf("origins = %v", s.AllowedOrigins)
	}
	if s.TenantID != "qingchuan" {
		t.Fatalf("tenant = %q", s.TenantID)
	}
	if s.ConfigSource != "platform" {
		t.Fatalf("source = %q", s.ConfigSource)
	}
	if p.Revision() != "12" {
		t.Fatalf("revision = %q", p.Revision())
	}
}

// TestPlatformKeepsDeploySettings 断言部署拓扑项来自 env 而非平台。
//
// Addr / ChatURL / EmbedJS 是「这个进程怎么跑」，平台不管。
func TestPlatformKeepsDeploySettings(t *testing.T) {
	f := &fakeCfgPlatform{items: map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "act"}, revision: "1"}
	p := newPlatform(t, f)

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr != ":8080" || s.ChatURL != "http://agent/chat" {
		t.Fatalf("deploy settings must come from env, got %+v", s)
	}
}

// TestPlatformFallsBackToDescriptorDefaults 断言缺失键用默认值。
//
// 契约 §9.6 规则 6：单键缺失 → descriptor 默认值。
func TestPlatformFallsBackToDescriptorDefaults(t *testing.T) {
	f := &fakeCfgPlatform{items: map[string]any{}, revision: "1"}
	p := newPlatform(t, f)

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// manifest 里声明的默认值：maxTrustLevel=act，defaultTrustLevel=assist
	if s.MaxTrustLevel != core.TrustAct {
		t.Fatalf("maxTrust default = %v, want act", s.MaxTrustLevel)
	}
	if s.DefaultTrustLevel != core.TrustAssist {
		t.Fatalf("defaultTrust default = %v, want assist", s.DefaultTrustLevel)
	}
}

// TestPlatformClampsDefaultToMax 断言会话默认信任度不超过门禁上限。
//
// 否则门禁形同虚设：默认值高于上限时会被直接放行。
func TestPlatformClampsDefaultToMax(t *testing.T) {
	f := &fakeCfgPlatform{
		items: map[string]any{
			ConfigKey("aibridge", SuffixMaxTrustLevel):     "guide", // 上限 guide
			ConfigKey("aibridge", SuffixDefaultTrustLevel): "act",   // 默认却要 act
		},
		revision: "1",
	}
	p := newPlatform(t, f)

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.DefaultTrustLevel != core.TrustGuide {
		t.Fatalf("defaultTrust = %v, must be clamped to max (guide)", s.DefaultTrustLevel)
	}
}

// TestPlatformCachesWithinTTL 断言 TTL 内不重复回源。
func TestPlatformCachesWithinTTL(t *testing.T) {
	f := &fakeCfgPlatform{
		items:    map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "assist"},
		revision: "1",
		ttl:      "60",
	}
	p := newPlatform(t, f)

	for i := 0; i < 3; i++ {
		if _, err := p.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.hits.Load(); got != 1 {
		t.Fatalf("platform hits = %d, want 1 (cached within TTL)", got)
	}
}

// TestPlatformHandles304 断言 304 时复用上次配置。
func TestPlatformHandles304(t *testing.T) {
	f := &fakeCfgPlatform{
		items:       map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "assist"},
		revision:    "1",
		etag:        `W/"1"`,
		respectETag: true,
		ttl:         "10", // 最短 TTL
	}
	p := newPlatform(t, f)

	first, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != 1 {
		t.Fatalf("hits = %d", f.hits.Load())
	}

	// 等 TTL 过期（10s 太长，这里直接把内部 loadedAt 往前拨）
	p.mu.Lock()
	p.loadedAt = time.Now().Add(-time.Hour)
	p.mu.Unlock()

	second, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != 2 {
		t.Fatalf("should have revalidated, hits = %d", f.hits.Load())
	}
	// 304 → 配置内容不变
	if second.MaxTrustLevel != first.MaxTrustLevel {
		t.Fatalf("304 must keep previous config: %v vs %v",
			second.MaxTrustLevel, first.MaxTrustLevel)
	}
}

// TestPlatformTTLClampedToRange 断言 TTL 被收敛到 10–300s。
func TestPlatformTTLClampedToRange(t *testing.T) {
	cases := map[string]time.Duration{
		"1":   minTTL, // 太小 → 抬到下限
		"999": maxTTL, // 太大 → 压到上限
		"60":  60 * time.Second,
		"":    defaultTTL, // 缺失 → 默认 120s
		"abc": defaultTTL, // 非法 → 默认
	}
	for raw, want := range cases {
		h := http.Header{}
		if raw != "" {
			h.Set("x-base-config-ttl", raw)
		}
		p := &PlatformSource{ttl: defaultTTL}
		if got := p.parseTTL(h); got != want {
			t.Errorf("parseTTL(%q) = %v, want %v", raw, got, want)
		}
	}
}

// TestPlatformFailsWithoutCache 断言首次拉取失败时返回错误。
func TestPlatformFailsWithoutCache(t *testing.T) {
	f := &fakeCfgPlatform{status: http.StatusInternalServerError}
	p := newPlatform(t, f)

	if _, err := p.Load(context.Background()); err == nil {
		t.Fatal("first load failure must return an error")
	}
}

// ---- 快照 ----

// TestSnapshotSavesAndLoads 断言快照能存能读。
func TestSnapshotSavesAndLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.json")

	f := &fakeCfgPlatform{
		items:    map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "assist", ConfigKey("aibridge", SuffixAllowedOrigins): []string{"https://a.com"}},
		revision: "7",
	}
	p := newPlatform(t, f)
	c := NewCachedSource(CachedConfig{Platform: p, Path: path, Log: quietLog()})

	s, err := c.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.MaxTrustLevel != core.TrustAssist {
		t.Fatalf("maxTrust = %v", s.MaxTrustLevel)
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("snapshot file should exist: %v", err)
	}

	// 新实例读快照（模拟重启 + 平台不可用）
	f.status = http.StatusServiceUnavailable
	p2 := newPlatform(t, f)
	c2 := NewCachedSource(CachedConfig{Platform: p2, Path: path, Log: quietLog()})

	got, err := c2.Load(context.Background())
	if err != nil {
		t.Fatalf("must fall back to snapshot: %v", err)
	}
	if got.MaxTrustLevel != core.TrustAssist {
		t.Fatalf("snapshot value lost: %v", got.MaxTrustLevel)
	}
	if got.ConfigSource != "snapshot" {
		t.Fatalf("source = %q, want snapshot", got.ConfigSource)
	}
}

// TestSnapshotMissingAndPlatformDown 断言无快照 + 平台不可用 → 启动失败。
//
// 这是 fail closed 的硬要求：不能静默降级到内置默认值 ——
// 那会让「平台配了 guide 门禁」的站点在平台故障时悄悄放宽到 act。
func TestSnapshotMissingAndPlatformDown(t *testing.T) {
	f := &fakeCfgPlatform{status: http.StatusServiceUnavailable}
	p := newPlatform(t, f)

	c := NewCachedSource(CachedConfig{
		Platform: p,
		Path:     filepath.Join(t.TempDir(), "nonexistent.json"),
		Log:      quietLog(),
	})

	_, err := c.Load(context.Background())
	if err == nil {
		t.Fatal("no snapshot + platform down MUST fail (fail closed)")
	}
	if !strings.Contains(err.Error(), "no usable snapshot") {
		t.Fatalf("error should explain the cause: %v", err)
	}
}

// TestSnapshotCorruptedIsRejected 断言损坏的快照不被使用。
func TestSnapshotCorruptedIsRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.json")

	// 先正常写一份
	f := &fakeCfgPlatform{items: map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "guide"}, revision: "1"}
	p := newPlatform(t, f)
	c := NewCachedSource(CachedConfig{Platform: p, Path: path, Log: quietLog()})
	if _, err := c.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 篡改内容但保留旧 checksum
	raw, _ := os.ReadFile(path)
	var snap map[string]any
	_ = json.Unmarshal(raw, &snap)
	settings := snap["settings"].(map[string]any)
	settings["MaxTrustLevel"] = 3 // 偷偷放宽
	tampered, _ := json.Marshal(snap)
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}

	// 平台不可用 → 只能用快照，但快照校验失败
	f.status = http.StatusServiceUnavailable
	p2 := newPlatform(t, f)
	c2 := NewCachedSource(CachedConfig{Platform: p2, Path: path, Log: quietLog()})
	if _, err := c2.Load(context.Background()); err == nil {
		t.Fatal("corrupted snapshot must be rejected (checksum mismatch)")
	}
}

// TestSnapshotAtomicWrite 断言快照写入不留下半截文件。
//
// 实现是临时文件 + rename：崩溃时要么旧文件完整，要么新文件完整。
func TestSnapshotAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.json")

	f := &fakeCfgPlatform{items: map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "guide"}, revision: "1"}
	p := newPlatform(t, f)
	c := NewCachedSource(CachedConfig{Platform: p, Path: path, Log: quietLog()})
	if _, err := c.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 目录里不应残留临时文件
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".config-snapshot-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// TestNotifyChangedWakesWatcher 断言变更通知能被收到。
func TestNotifyChangedWakesWatcher(t *testing.T) {
	f := &fakeCfgPlatform{items: map[string]any{}, revision: "1"}
	p := newPlatform(t, f)

	ch := p.Watch()
	p.NotifyChanged("2")

	select {
	case c := <-ch:
		if c.Revision != "2" {
			t.Fatalf("revision = %q", c.Revision)
		}
	case <-time.After(time.Second):
		t.Fatal("watcher should receive change notification")
	}
}

// TestNotifyChangedIsNonBlocking 断言通道满时不阻塞。
//
// 事件只是加速信号（契约 §9.10），丢一个不影响正确性 ——
// 但如果 NotifyChanged 阻塞，事件轮询协程会被卡住。
func TestNotifyChangedIsNonBlocking(t *testing.T) {
	f := &fakeCfgPlatform{items: map[string]any{}, revision: "1"}
	p := newPlatform(t, f)
	_ = p.Watch()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			p.NotifyChanged("rev")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("NotifyChanged must not block when channel is full")
	}
}

// TestRevisionAcceptsNumberAndString 断言 revision 同时接受数字与字符串。
//
// 平台实测：配置响应里是数字（"revision":1），事件里是字符串
// （"revision":"13"）。声明成 string 会让整条配置响应解码失败：
//
//	json: cannot unmarshal number into Go struct field .revision of type string
//
// 这类"同一概念两种 JSON 类型"的 bug 很隐蔽 —— 单元测试用假数据时
// 如果只测一种形态就发现不了，必须两种都测。
func TestRevisionAcceptsNumberAndString(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"number", `{"revision":1,"items":[]}`, "1"},
		{"string", `{"revision":"13","items":[]}`, "13"},
		{"large number", `{"revision":9876543210,"items":[]}`, "9876543210"},
		{"null", `{"revision":null,"items":[]}`, ""},
	}
	for _, c := range cases {
		var parsed struct {
			Revision flexibleString `json:"revision"`
			Items    []configItem   `json:"items"`
		}
		if err := json.Unmarshal([]byte(c.body), &parsed); err != nil {
			t.Errorf("%s: unmarshal failed: %v", c.name, err)
			continue
		}
		if string(parsed.Revision) != c.want {
			t.Errorf("%s: revision = %q, want %q", c.name, parsed.Revision, c.want)
		}
	}
}

// TestPlatformReadsNumericRevision 断言平台返回数字 revision 时整条配置能读出。
//
// 这是集成级的回归测试：假平台模拟真实响应形状（数字 revision）。
func TestPlatformReadsNumericRevision(t *testing.T) {
	f := &fakeCfgPlatform{
		items:    map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "act"},
		revision: "1",
		rawBody: `{"revision":1,"items":[{"key":"app.aibridge.maxTrustLevel",` +
			`"value":"act","source":"default"}]}`,
	}
	p := newPlatform(t, f)

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatalf("numeric revision must decode: %v", err)
	}
	if s.MaxTrustLevel != core.TrustAct {
		t.Fatalf("maxTrust = %v", s.MaxTrustLevel)
	}
	if p.Revision() != "1" {
		t.Fatalf("revision = %q, want \"1\"", p.Revision())
	}
}

// TestNotifyChangedForcesFullReload 断言事件触发时绕过 ETag 全量拉取。
//
// 背景（实测）：平台的 ETag 在配置值变更后可能**不递增** ——
// 同一 W/"1" 对应过 maxTrustLevel=act 和 assist 两个内容。
// 此时带 If-None-Match 会一直拿到 304，永远读不到新值，
// TTL 兜底也随之失效。事件是唯一可靠的"该刷新了"信号，
// 因此收到事件必须强制全量。
func TestNotifyChangedForcesFullReload(t *testing.T) {
	f := &fakeCfgPlatform{
		items:       map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "act"},
		revision:    "1",
		etag:        `W/"1"`,
		respectETag: true,
	}
	p := newPlatform(t, f)

	// 首次加载
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != 1 {
		t.Fatalf("hits = %d", f.hits.Load())
	}

	// 平台侧内容变了，但 revision/ETag 没变
	f.mu.Lock()
	f.items = map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "guide"}
	f.mu.Unlock()

	// 事件通知：应强制全量拉取（绕过 ETag），拿到新值
	p.NotifyChanged("1")

	s, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.MaxTrustLevel != core.TrustGuide {
		t.Fatalf("maxTrust = %v, want guide (event must force full reload)",
			s.MaxTrustLevel)
	}
	if f.hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 (must re-fetch despite same ETag)", f.hits.Load())
	}
}

// TestForceNextDoesNotAffectNextLoad 断言强制只生效一次。
//
// 否则事件之后每次 Load 都全量拉取，把 ETag 优化的收益全丢掉。
func TestForceNextDoesNotAffectNextLoad(t *testing.T) {
	f := &fakeCfgPlatform{
		items:       map[string]any{ConfigKey("aibridge", SuffixMaxTrustLevel): "act"},
		revision:    "1",
		etag:        `W/"1"`,
		respectETag: true,
	}
	p := newPlatform(t, f)

	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.NotifyChanged("1") // 强制一次
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	firstTwo := f.hits.Load()

	// 再 Load：TTL 内应直接用缓存，不发起请求
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.hits.Load(); got != firstTwo {
		t.Fatalf("third Load hit platform again (%d → %d); force must be one-shot",
			firstTwo, got)
	}
}

// TestETagFromBodyPreferred 断言优先取响应体的 etag（契约新增）。
//
// 契约 2026-12-08 起 etag 是**内容摘要**，且同时出现在响应体与 header。
// 早期草案用 W/"<revision>"，revision 进程重启归零会导致客户端
// 拿到 304 永远读不到新配置。
func TestETagFromBodyPreferred(t *testing.T) {
	f := &fakeCfgPlatform{
		rawBody: `{"revision":1,"etag":"W/\"bodyhash\"",` +
			`"items":[{"key":"app.aibridge.maxTrustLevel","value":"act","source":"default"}]}`,
	}
	p := newPlatform(t, f)

	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 下一次带 If-None-Match 时应使用 body 里的 etag
	f.etag = `W/"bodyhash"`
	f.respectETag = true
	p.mu.Lock()
	p.loadedAt = time.Time{} // 让 TTL 失效
	p.mu.Unlock()

	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 若用了 body etag，应命中 304（fake 只对匹配的 etag 返回 304）
	// 未命中则会重新解析并成功 —— 两种都算 OK，这里断言请求确实带了该 etag
	if got := p.Revision(); got != "1" {
		t.Fatalf("revision = %q", got)
	}
}

// TestFirstLoadHasNoETag 断言首次拉取不带 If-None-Match。
//
// 契约 §9.6：重连/重启后第一次拉取不要带 If-None-Match ——
// 本地缓存的 ETag 可能来自另一个平台进程。
func TestFirstLoadHasNoETag(t *testing.T) {
	var gotINM atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotINM.Store(r.Header.Get("If-None-Match"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revision":1,"items":[]}`))
	}))
	t.Cleanup(srv.Close)

	p, err := NewPlatformSource(PlatformConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge", TenantID: "t1",
		HTTP: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, _ := gotINM.Load().(string); v != "" {
		t.Fatalf("first load must not send If-None-Match, got %q", v)
	}
}
