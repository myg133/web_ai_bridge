package core

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestTrustLevelString(t *testing.T) {
	cases := map[TrustLevel]string{
		TrustGuide:     "guide",
		TrustAssist:    "assist",
		TrustAct:       "act",
		TrustLevel(0):  "trust(0)",
		TrustLevel(99): "trust(99)",
	}
	for lvl, want := range cases {
		if got := lvl.String(); got != want {
			t.Errorf("TrustLevel(%d).String() = %q, want %q", int(lvl), got, want)
		}
	}
}

func TestParseTrustLevel(t *testing.T) {
	ok := map[string]TrustLevel{
		"":       0,
		"guide":  TrustGuide,
		"assist": TrustAssist,
		"act":    TrustAct,
	}
	for in, want := range ok {
		got, err := ParseTrustLevel(in)
		if err != nil || got != want {
			t.Errorf("ParseTrustLevel(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseTrustLevel("god"); err == nil {
		t.Error("expected error for invalid level")
	}
}

func TestTrustLevelAllows(t *testing.T) {
	if !TrustGuide.Allows(TrustGuide) {
		t.Error("guide should allow guide")
	}
	if TrustGuide.Allows(TrustAssist) {
		t.Error("guide must not allow assist")
	}
	if TrustGuide.Allows(TrustAct) {
		t.Error("guide must not allow act")
	}
	if !TrustAct.Allows(TrustGuide) || !TrustAct.Allows(TrustAssist) || !TrustAct.Allows(TrustAct) {
		t.Error("act should allow everything")
	}
	// 越界值被 Clamp
	if !TrustLevel(99).Allows(TrustAct) {
		t.Error("over-range trust should clamp to act")
	}
	if !TrustLevel(-5).Allows(TrustGuide) {
		// -5 clamp 到 guide，应允许 guide
		t.Error("under-range trust should clamp up to guide")
	}
	if !TrustLevel(0).Allows(TrustGuide) {
		t.Error("0 should clamp to guide")
	}
}

func TestEffectiveMinTrustInference(t *testing.T) {
	cases := []struct {
		name string
		spec *ToolSpec
		want TrustLevel
	}{
		{"explicit", &ToolSpec{MinTrust: TrustGuide, Scope: ScopePage}, TrustGuide},
		{"readOnly", &ToolSpec{Scope: ScopePage, Annotations: &Annotations{ReadOnlyHint: true}}, TrustGuide},
		{"destructive", &ToolSpec{Scope: ScopePage, Annotations: &Annotations{DestructiveHint: true}}, TrustAct},
		{"destructive beats readOnly", &ToolSpec{Scope: ScopePage,
			Annotations: &Annotations{ReadOnlyHint: true, DestructiveHint: true}}, TrustAct},
		{"page default", &ToolSpec{Scope: ScopePage}, TrustAssist},
		{"server default", &ToolSpec{Scope: ScopeServer}, TrustAct},
		{"explicit wins over inference", &ToolSpec{MinTrust: TrustGuide, Scope: ScopeServer,
			Annotations: &Annotations{DestructiveHint: true}}, TrustGuide},
	}
	for _, c := range cases {
		if got := c.spec.EffectiveMinTrust(); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// --- Executor 强制校验 ---

func newTrustExecutor(t *testing.T) (*Executor, *Registry, *fakeTransport) {
	t.Helper()
	reg := NewRegistry()
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "页面"},
	}
	cat := NewCatalog(reg, pages)
	tr := &fakeTransport{}
	store := &fakeStore{sess: &ConversationSession{ID: "s1", TrustLevel: TrustGuide}}
	return NewExecutor(cat, store, tr, 50*time.Millisecond), reg, tr
}

func TestExecutorRejectsToolBelowTrust(t *testing.T) {
	// Catalog 会过滤掉不可见的工具（第一道防线），
	// 因此这里直接构造 exposed 工具来验证 Executor 的第二道防线：
	// 即使工具被强行送到 Executor，信任度不足也必须拒绝。
	reg := NewRegistry()
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "页面"},
	}
	cat := NewCatalog(reg, pages)
	tr := &fakeTransport{}
	store := &fakeStore{sess: &ConversationSession{ID: "s1", TrustLevel: TrustGuide}}
	ex := NewExecutor(cat, store, tr, 50*time.Millisecond)

	_ = reg.RegisterPageTool("p1", &ToolSpec{
		Name: "click", Description: "click", MinTrust: TrustAct,
	})
	// 工具在 catalog 中不可见（验证第一道防线）
	if found := findTool(cat.Expose(store.sess), "click"); found != nil {
		t.Fatal("catalog should already hide the tool")
	}

	// Executor 直接调用（绕过 catalog）：仍必须拒绝（第二道防线）
	res := ex.Invoke(context.Background(), "s1", "click", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK {
		t.Fatal("should be rejected")
	}
	// 工具不在 exposed 表里 => INVALID_TOOL；这是两层防线的叠加结果。
	// 关键断言是「不会被执行」而不是具体错误码。
	if res.Error.Code != ErrInvalidTool && res.Error.Code != ErrTrustInsufficient {
		t.Fatalf("code = %q, want INVALID_TOOL or TRUST_INSUFFICIENT", res.Error.Code)
	}
	// TRUST_INSUFFICIENT 是可重试的（用户提升信任度后重试应当成功）；
	// 但若被 Catalog 先过滤，会得到 INVALID_TOOL（不可重试）。
	// 两种都表示「未执行」，语义上等价。
	if res.Error.Code == ErrTrustInsufficient && !res.Error.Retriable {
		t.Fatal("TRUST_INSUFFICIENT should be retriable")
	}
}

func TestExecutorAllowsToolAtTrust(t *testing.T) {
	ex, reg, tr := newTrustExecutor(t) // guide
	_ = reg.RegisterPageTool("p1", &ToolSpec{
		Name: "read_page", Description: "read", MinTrust: TrustGuide,
	})

	go func() {
		time.Sleep(5 * time.Millisecond)
		if req, ok := tr.last(); ok {
			ex.Deliver(req.InvokeID, OKResult(map[string]any{"ok": true}))
		}
	}()
	res := ex.Invoke(context.Background(), "s1", "read_page", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK {
		t.Fatalf("guide tool should be allowed at guide trust: %+v", res)
	}
}

func TestExecutorTrustAppliesToServerToolsToo(t *testing.T) {
	// 关键：信任度必须同时约束服务端工具，
	// 否则「只拦页面操作」的假设会让服务端副作用漏网。
	ex, reg, _ := newTrustExecutor(t)
	called := false
	_ = reg.RegisterServerTool(&ToolSpec{
		Name: "api.charge", Description: "charge", MinTrust: TrustAct,
		Handler: func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult {
			called = true
			return OKResult(nil)
		},
	})

	res := ex.Invoke(context.Background(), "s1", "api.charge", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK {
		t.Fatal("server tool above trust must be rejected")
	}
	// 期望 INVALID_TOOL 而非 TRUST_INSUFFICIENT：
	// 信任度不足的工具在 Catalog 里就不可见（模型看不到也调不到），
	// 因此到达 Executor 时已是"未知工具"。
	// 只靠 Executor 拦截会让模型反复重试，浪费回合。
	if res.Error.Code != ErrInvalidTool {
		t.Fatalf("code = %q, want INVALID_TOOL", res.Error.Code)
	}
	if called {
		t.Fatal("handler must NOT run when trust is insufficient")
	}
}

func TestExecutorReadOnlyServerToolAllowedAtGuide(t *testing.T) {
	// 只读的服务端工具即使 scope=server 也应允许 guide 信任度
	ex, reg, _ := newTrustExecutor(t)
	_ = reg.RegisterServerTool(&ToolSpec{
		Name: "order.query", Description: "query",
		Annotations: &Annotations{ReadOnlyHint: true},
		Handler: func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult {
			return OKResult("data")
		},
	})

	res := ex.Invoke(context.Background(), "s1", "order.query", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK {
		t.Fatalf("read-only server tool should be allowed at guide: %+v", res)
	}
}

// --- Catalog 过滤 ---

func TestCatalogHidesToolsAboveTrust(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "read_page", Scope: ScopePage, MinTrust: TrustGuide})
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "fill", Scope: ScopePage, MinTrust: TrustAssist})
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "click", Scope: ScopePage, MinTrust: TrustAct})

	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "页面"},
	}
	cat := NewCatalog(reg, pages)

	tools := cat.Expose(&ConversationSession{ID: "s1", TrustLevel: TrustGuide})
	names := map[string]bool{}
	for _, et := range tools {
		names[et.ToolName] = true
	}
	if !names["read_page"] {
		t.Error("read_page should be visible at guide")
	}
	if names["fill"] || names["click"] {
		t.Errorf("higher-trust tools must be hidden at guide: %v", names)
	}
}

func TestCatalogShowsAllAtAct(t *testing.T) {
	reg := NewRegistry()
	for _, n := range []string{"read_page", "fill", "click"} {
		_ = reg.RegisterPageTool("p1", &ToolSpec{Name: n, Scope: ScopePage})
	}
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "页面"},
	}
	cat := NewCatalog(reg, pages)

	tools := cat.Expose(&ConversationSession{ID: "s1", TrustLevel: TrustAct})
	if len(tools) != 3 {
		t.Fatalf("expected all 3 tools at act trust, got %d", len(tools))
	}
}

// TestParseTrustJSONAcceptsBothForms 断言 trustLevel 字段既能收字符串
// 也能收数字。
//
// 历史 bug：Inbound.TrustLevel 声明为 string，前端发 {"trustLevel":3}
// 时整条消息 JSON 解码失败并被丢弃 —— trust.set 从未生效，
// 表现为「点按钮没反应」，且服务端只留一条 debug 级日志。
func TestParseTrustJSONAcceptsBothForms(t *testing.T) {
	cases := []struct {
		raw  string
		want TrustLevel
	}{
		{`"act"`, TrustAct},
		{`"guide"`, TrustGuide},
		{`"assist"`, TrustAssist},
		{`3`, TrustAct},
		{`1`, TrustGuide},
		{`2`, TrustAssist},
		{``, 0},
	}
	for _, c := range cases {
		got, err := ParseTrustJSON([]byte(c.raw))
		if c.raw == `` {
			if err != nil {
				t.Errorf("empty should not error: %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseTrustJSON(%s) error: %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseTrustJSON(%s) = %v, want %v", c.raw, got, c.want)
		}
	}

	// 非法值
	for _, bad := range []string{`9`, `-1`, `"god"`} {
		if _, err := ParseTrustJSON([]byte(bad)); err == nil {
			t.Errorf("ParseTrustJSON(%s) should error", bad)
		}
	}
}
