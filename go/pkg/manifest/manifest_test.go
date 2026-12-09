package manifest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAIBridgeManifestIsValid 断言内置 manifest 通过本地校验。
//
// 这是最基本的门禁：如果这个测试挂了，说明我们推送的 manifest
// 必然会被平台判 Error。
func TestAIBridgeManifestIsValid(t *testing.T) {
	m := AIBridge("aibridge", "https://aibridge.example.com", "1.4.0")
	if errs := m.Validate(); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = "  " + e.Error()
		}
		t.Fatalf("built-in manifest is invalid:\n%s", strings.Join(msgs, "\n"))
	}
}

// TestAIBridgeDeclaresOnlyImplementedCapabilities 断言只声明已实现的能力。
//
// 声明了却用不好，比不声明更糟（INTEGRATION-GUIDE 步骤 1）。
func TestAIBridgeDeclaresOnlyImplementedCapabilities(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")

	declared := map[string]bool{}
	for _, c := range m.Capabilities {
		declared[c] = true
	}

	// 必须声明
	for _, want := range []string{CapManifest, CapConfig} {
		if !declared[want] {
			t.Errorf("missing required capability %q", want)
		}
	}
	// 平台无运行时 / 违反红线，不应声明
	for _, forbidden := range []string{CapProxyHTTP, CapIdentity, CapAuthorization} {
		if declared[forbidden] {
			t.Errorf("capability %q must NOT be declared "+
				"(platform has no runtime / violates design red lines)", forbidden)
		}
	}
}

// TestAIBridgeConfigKeysHavePrefix 断言配置键前缀正确。
//
// 平台会拒绝没有 app.<appId>. 前缀的键。
func TestAIBridgeConfigKeysHavePrefix(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	const prefix = "app.aibridge."
	if len(m.Config) == 0 {
		t.Fatal("manifest should declare config keys")
	}
	for k := range m.Config {
		if !strings.HasPrefix(k, prefix) {
			t.Errorf("config key %q must start with %q", k, prefix)
		}
	}
}

// TestAIBridgeRouteConsistency 断言 outbound-only 下不声明路由。
//
// 我们没有 /api/aibridge/* 端点（平台无入站签名），
// 因此 runtime.routes 必须为空。声明了却不存在会让网关 404。
func TestAIBridgeRouteConsistency(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	if m.Runtime.Reachability != "outbound-only" {
		t.Fatalf("reachability = %q, want outbound-only", m.Runtime.Reachability)
	}
	if len(m.Runtime.Routes) != 0 {
		t.Fatalf("routes must be empty in outbound-only mode, got %v", m.Runtime.Routes)
	}
}

// TestAdminUsesOnlyConfigSource 断言管理页只用 config 数据源。
//
// proxy / action 数据源需要平台入站，我们没有。
func TestAdminUsesOnlyConfigSource(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	if m.Admin == nil {
		t.Fatal("admin spec missing")
	}
	for _, p := range m.Admin.Pages {
		for _, s := range p.Sections {
			if s.Source == nil {
				continue
			}
			if s.Source.Type != "config" {
				t.Errorf("section %q uses data source %q; "+
					"only config is usable without platform ingress", s.Title, s.Source.Type)
			}
		}
	}
}

// TestContentHashIsStable 断言同一内容的 hash 稳定。
//
// 这是幂等的基础：hash 抖动会让每次推送都被当成新内容，
// 同 version 不同 hash 直接 409。
func TestContentHashIsStable(t *testing.T) {
	m1 := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	m2 := AIBridge("aibridge", "https://x.example.com", "1.0.0")

	h1, err := ContentHash(m1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := ContentHash(m2)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("hash must be stable across equal manifests:\n  %s\n  %s", h1, h2)
	}
	if !strings.HasPrefix(h1, "sha256:") {
		t.Fatalf("hash format = %q, want sha256: prefix", h1)
	}
}

// TestContentHashChangesWithContent 断言内容变了 hash 也变。
func TestContentHashChangesWithContent(t *testing.T) {
	m1 := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	m2 := AIBridge("aibridge", "https://x.example.com", "1.0.1")

	h1, _ := ContentHash(m1)
	h2, _ := ContentHash(m2)
	if h1 == h2 {
		t.Fatal("different versions must yield different hashes")
	}
}

// TestContentHashIgnoresMapOrder 断言 map 键序不影响 hash。
//
// 配置项是 map，Go 的迭代顺序随机 —— 若 hash 依赖迭代顺序，
// 每次运行结果都不同。
func TestContentHashIgnoresMapOrder(t *testing.T) {
	a := map[string]any{"b": 2, "a": 1, "c": 3}
	b := map[string]any{"c": 3, "a": 1, "b": 2}
	ha, _ := ContentHash(a)
	hb, _ := ContentHash(b)
	if ha != hb {
		t.Fatalf("hash must not depend on map iteration order:\n  %s\n  %s", ha, hb)
	}
}

// TestValidateRejectsBadAppID 断言含点号的 appId 被拒。
func TestValidateRejectsBadAppID(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	m.ID = "ai.bridge"
	if errs := m.Validate(); len(errs) == 0 {
		t.Fatal("appId with dot must be rejected")
	}
}

// TestValidateRejectsBadVersion 断言 version 必须 x.y.z。
func TestValidateRejectsBadVersion(t *testing.T) {
	for _, bad := range []string{"1.0", "v1.0.0", "1.0.0.0", ""} {
		m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
		m.Version = bad
		if errs := m.Validate(); len(errs) == 0 {
			t.Errorf("version %q should be rejected", bad)
		}
	}
}

// TestValidateRejectsEnumWithoutOptions 断言 enum 必须给 options。
func TestValidateRejectsEnumWithoutOptions(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	d := m.Config["app.aibridge.maxTrustLevel"]
	d.Options = nil
	m.Config["app.aibridge.maxTrustLevel"] = d

	found := false
	for _, e := range m.Validate() {
		if strings.Contains(e.Error(), "enum but has no options") {
			found = true
		}
	}
	if !found {
		t.Fatal("enum without options must be rejected")
	}
}

// TestValidateRejectsProfileWithNonUserEditable 断言 profile 页不能引用非用户可编辑键。
func TestValidateRejectsProfileWithNonUserEditable(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	m.Admin.Pages = append(m.Admin.Pages, Page{
		ID:        "my-prefs",
		Placement: "profile",
		Title:     "我的偏好",
		Sections: []Section{{
			Component: "form",
			Source:    &DataSource{Type: "config", Scope: "user"},
			Fields: []Field{
				// maxTrustLevel 是 userEditable: false
				{Key: "app.aibridge.maxTrustLevel", Label: "信任度", Type: "select"},
			},
		}},
	})
	found := false
	for _, e := range m.Validate() {
		if strings.Contains(e.Error(), "not userEditable") {
			found = true
		}
	}
	if !found {
		t.Fatal("profile page referencing non-userEditable key must be rejected")
	}
}

// TestValidateRejectsUnknownComponent 断言白名单外的组件被拒。
func TestValidateRejectsUnknownComponent(t *testing.T) {
	m := AIBridge("aibridge", "https://x.example.com", "1.0.0")
	m.Admin.Pages[0].Sections[0].Component = "chart" // v1 不支持
	found := false
	for _, e := range m.Validate() {
		if strings.Contains(e.Error(), "unknown component") {
			found = true
		}
	}
	if !found {
		t.Fatal("unknown component must be rejected")
	}
}

// ---- 推送客户端 ----

// fakePlatform 模拟 manifest 端点。
type fakePlatform struct {
	publishStatus  int
	publishResp    string
	activateResp   string
	activeResp     string
	lastBundle     Bundle
	lastAuthHeader string
}

func (f *fakePlatform) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/apps/aibridge/manifest", func(w http.ResponseWriter, r *http.Request) {
		f.lastAuthHeader = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &f.lastBundle)

		if f.publishStatus != 0 && f.publishStatus != http.StatusOK {
			w.WriteHeader(f.publishStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if f.publishResp != "" {
			_, _ = w.Write([]byte(f.publishResp))
			return
		}
		_ = json.NewEncoder(w).Encode(PublishResult{
			Version: f.lastBundle.Version, Action: "app.manifest.publish", Revision: 7,
		})
	})
	mux.HandleFunc("POST /api/apps/aibridge/manifest/activate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if f.activateResp != "" {
			_, _ = w.Write([]byte(f.activateResp))
			return
		}
		_, _ = w.Write([]byte(`{"appId":"aibridge","version":"1.0.0","action":"app.manifest.activate","revision":8}`))
	})
	mux.HandleFunc("GET /api/apps/aibridge/manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if f.activeResp != "" {
			_, _ = w.Write([]byte(f.activeResp))
			return
		}
		_, _ = w.Write([]byte(`{"appId":"aibridge","version":"1.0.0","contract":"1.0","status":"active"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestPublishSendsServiceToken 断言用服务令牌（不是用户 JWT）。
func TestPublishSendsServiceToken(t *testing.T) {
	f := &fakePlatform{}
	srv := f.server(t)

	c := NewClient(ClientConfig{BaseURL: srv.URL, Token: "sat.aibridge.k1.sec", AppID: "aibridge"})
	m := AIBridge("aibridge", "https://x.example.com", "1.4.0")

	if _, err := c.Publish(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if f.lastAuthHeader != "Bearer sat.aibridge.k1.sec" {
		t.Fatalf("auth = %q, want service token", f.lastAuthHeader)
	}
	// bundle 结构正确
	if f.lastBundle.AppID != "aibridge" || f.lastBundle.Contract != "1.0" {
		t.Fatalf("bundle = %+v", f.lastBundle)
	}
	if !strings.HasPrefix(f.lastBundle.ContentHash, "sha256:") {
		t.Fatalf("contentHash = %q", f.lastBundle.ContentHash)
	}
}

// TestPublishDetectsRejection 断言能识别 200 + reject。
//
// 这是最容易踩的坑：平台对内容错误**不返回 4xx**，
// 而是 200 + action=app.manifest.reject。只看状态码会误判成功。
func TestPublishDetectsRejection(t *testing.T) {
	f := &fakePlatform{
		publishResp: `{"version":"1.4.0","action":"app.manifest.reject",` +
			`"issues":["config.aibridge.x: key must start with app.aibridge."]}`,
	}
	srv := f.server(t)

	c := NewClient(ClientConfig{BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge"})
	m := AIBridge("aibridge", "https://x.example.com", "1.4.0")

	res, err := c.Publish(context.Background(), m)
	if err != nil {
		t.Fatalf("200 response should not be an error: %v", err)
	}
	if res.Published() {
		t.Fatal("Published() must be false for app.manifest.reject")
	}
	if len(res.Issues) == 0 {
		t.Fatal("issues must be surfaced to the caller")
	}
}

// TestPublishFailsFastOnLocalValidation 断言本地校验失败时不发请求。
//
// 省配额（60/分钟）也省往返。
func TestPublishFailsFastOnLocalValidation(t *testing.T) {
	f := &fakePlatform{}
	srv := f.server(t)

	c := NewClient(ClientConfig{BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge"})
	m := AIBridge("aibridge", "https://x.example.com", "bad-version")

	_, err := c.Publish(context.Background(), m)
	if err == nil {
		t.Fatal("invalid manifest should fail locally")
	}
	if f.lastBundle.AppID != "" {
		t.Fatal("invalid manifest must not reach the platform")
	}
}

// TestActivateAndGetActive 断言激活与查询。
func TestActivateAndGetActive(t *testing.T) {
	f := &fakePlatform{}
	srv := f.server(t)
	c := NewClient(ClientConfig{BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge"})

	res, err := c.Activate(context.Background(), "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "app.manifest.activate" {
		t.Fatalf("action = %q", res.Action)
	}

	active, err := c.GetActive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if active.Version != "1.0.0" || active.Status != "active" {
		t.Fatalf("active = %+v", active)
	}
}

// TestUUIDAppIDDerivesEverything 断言 UUID 形态的 appId 能正确派生
// 配置键、权限点、菜单路由。
//
// 平台分配的 appId 可能是 `app-0e9cfb36-1211-409d-b945-1efefc4c854a`
// 这种形态（自带 "app-" 前缀），因此配置键会变成
// `app.app-0e9cfb36-...maxTrustLevel` —— 看着冗余，但契约明确要求
// 键以 `app.<appId>.` 开头，不能为了好看固定前缀。
func TestUUIDAppIDDerivesEverything(t *testing.T) {
	const uid = "app-0e9cfb36-1211-409d-b945-1efefc4c854a"
	m := AIBridge(uid, "http://172.25.100.189:8090", "1.0.0")

	if errs := m.Validate(); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		t.Fatalf("UUID appID manifest must be valid:\n  %s", strings.Join(msgs, "\n  "))
	}

	if m.ID != uid {
		t.Fatalf("id = %q", m.ID)
	}
	// 权限点 module 段必须是 appId
	// 契约 §6（2026-12-08 修订）：module 段**必须**等于 appId
	wantPerm := uid + ":config:read"
	found := false
	for _, p := range m.Permissions {
		if p.Code == wantPerm {
			found = true
		}
	}
	if !found {
		t.Fatalf("permissions = %+v, want one with code %q", m.Permissions, wantPerm)
	}
	// 配置键前缀必须是 app.<appId>.
	wantPrefix := "app." + uid + "."
	for k := range m.Config {
		if !strings.HasPrefix(k, wantPrefix) {
			t.Fatalf("config key %q must start with %q", k, wantPrefix)
		}
	}
	// 菜单路由含 appId
	if !strings.Contains(m.Menus[0].Route, uid) {
		t.Fatalf("menu route = %q, must contain appID", m.Menus[0].Route)
	}
	// admin 字段 key 与 config key 一致（否则平台渲染时找不到 descriptor）
	cfgKeys := map[string]bool{}
	for k := range m.Config {
		cfgKeys[k] = true
	}
	for _, p := range m.Admin.Pages {
		for _, s := range p.Sections {
			for _, f := range s.Fields {
				if !cfgKeys[f.Key] {
					t.Fatalf("admin field key %q not in config spec", f.Key)
				}
			}
		}
	}
}

// TestLegacyAppIDUnchanged 断言不传 appId 时行为与改造前完全一致。
//
// 向后兼容的硬要求：已部署的实例（配置键 app.aibridge.*）不能被这次
// 改造打断。
func TestLegacyAppIDUnchanged(t *testing.T) {
	m := AIBridge("", "https://x.example.com", "1.0.0")
	if m.ID != "aibridge" {
		t.Fatalf("empty appID must fall back to legacy, got %q", m.ID)
	}
	if _, ok := m.Config["app.aibridge.maxTrustLevel"]; !ok {
		t.Fatalf("legacy config key missing, got keys: %v", keysOf(m.Config))
	}
}

func keysOf(m ConfigSpec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestPermissionModuleMustEqualAppID 断言权限点 module 段等于 appId。
//
// 契约 §6（2026-12-08 修订）：
//
//	> `<module>` 必须等于该应用的 `appId` …… 声明成 `aibridge:config:*`
//	> 不会获得授权，只会误导接入方。
//
// 早期版本提供过 PLATFORM_PERMISSION_PREFIX 配置项（因为平台实例上
// 该应用的权限点确实叫 aibridge:config:read），但契约明确后已移除 ——
// 允许配置就允许配错，而配错的后果是"权限点静默不生效"。
func TestPermissionModuleMustEqualAppID(t *testing.T) {
	for _, appID := range []string{"aibridge-anchnet", "hello", "my-app"} {
		m := AIBridge(appID, "https://x.example.com", "1.0.0")
		for _, p := range m.Permissions {
			want := appID + ":config:"
			if !strings.HasPrefix(p.Code, want) {
				t.Errorf("app %q: permission %q must start with %q", appID, p.Code, want)
			}
		}
		// admin 页引用的权限点也必须用 appId 前缀
		for _, pg := range m.Admin.Pages {
			if !strings.HasPrefix(pg.Permission, appID+":") {
				t.Errorf("app %q: admin page permission %q must use appID prefix",
					appID, pg.Permission)
			}
		}
	}
}

// TestOutboundOnlyUsesNonRoutableBaseURL 断言 outbound-only 场景下
// baseUrl 不用平台地址（否则平台误发 webhook 会静默"投递成功"）。
//
// 实测背景：平台的 /internal/events 被 SPA catch-all 接管，返回 200 + HTML。
// 我们的 baseUrl 若指向平台自身，一旦平台启用 webhook 投递
// （BASE_EVENT_OUTBOX=1）就会 POST 到自己 → 200 → 判定成功 →
// 事件静默丢失且无死信告警。用 .invalid 保证误发时立即失败并进死信。
func TestOutboundOnlyUsesNonRoutableBaseURL(t *testing.T) {
	m := AIBridge("aibridge-anchnet", "", "1.0.0")

	if m.Runtime.Reachability != "outbound-only" {
		t.Fatalf("reachability = %q", m.Runtime.Reachability)
	}
	if m.Runtime.BaseURL != PlaceholderBaseURL {
		t.Fatalf("baseUrl = %q, want placeholder %q", m.Runtime.BaseURL, PlaceholderBaseURL)
	}
	// 必须不可路由：.invalid 是 RFC 2606 保留 TLD
	if !strings.HasSuffix(m.Runtime.BaseURL, ".invalid") {
		t.Fatalf("baseUrl must use a reserved non-routable TLD, got %q", m.Runtime.BaseURL)
	}
	// 仍要是合法 URI（schema 要求 kind=remote 有合法 baseUrl）
	if !strings.HasPrefix(m.Runtime.BaseURL, "http://") {
		t.Fatalf("baseUrl must be a valid http URL, got %q", m.Runtime.BaseURL)
	}
}
