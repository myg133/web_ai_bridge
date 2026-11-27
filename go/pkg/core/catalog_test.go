package core

import "testing"

type fakePages struct {
	pages  map[string][]string
	active map[string]string
	labels map[string]string
}

func (f *fakePages) PagesOfSession(sessionID string) []string { return f.pages[sessionID] }
func (f *fakePages) ActivePageOfSession(sessionID string) string {
	return f.active[sessionID]
}
func (f *fakePages) LabelOfPage(pageID string) string { return f.labels[pageID] }

func findTool(tools []ExposedTool, name string) *ExposedTool {
	for i := range tools {
		if tools[i].ToolName == name {
			return &tools[i]
		}
	}
	return nil
}

func TestExposeServerToolKeepsName(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterServerTool(&ToolSpec{Name: "order.submit", Description: "提交订单"})
	c := NewCatalog(reg, &fakePages{})
	sess := &ConversationSession{TrustLevel: TrustAct, ID: "s1"}
	tools := c.Expose(sess)
	if len(tools) != 1 || tools[0].ToolName != "order.submit" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	if tools[0].Description != "提交订单" {
		t.Fatalf("server tool description must not be annotated: %q", tools[0].Description)
	}
}

func TestExposeSinglePageToolUsesBaseName(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	pages := &fakePages{pages: map[string][]string{"s1": {"p1"}}, labels: map[string]string{"p1": "订单详情"}}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{TrustLevel: TrustAct, ID: "s1"})
	got := findTool(tools, "order.submit")
	if got == nil {
		t.Fatalf("base name expected, got %+v", tools)
	}
	if got.Description != "提交订单【执行页面：订单详情 (p1)】" {
		t.Fatalf("unexpected description: %q", got.Description)
	}
}

func TestExposeDuplicatePageToolsGetSuffix(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	_ = reg.RegisterPageTool("p2", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1", "p2"}},
		active: map[string]string{"s1": "p2"},
		labels: map[string]string{"p1": "订单A", "p2": "订单B"},
	}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{TrustLevel: TrustAct, ID: "s1"})
	if findTool(tools, "order.submit") != nil {
		t.Fatal("base name must be disambiguated when duplicated")
	}
	a := findTool(tools, "order.submit@p1")
	b := findTool(tools, "order.submit@p2")
	if a == nil || b == nil {
		t.Fatalf("expected suffixed tools, got %+v", tools)
	}
	if b.Description != "提交订单【执行页面：订单B (p2，当前页面)】" {
		t.Fatalf("active page must be marked: %q", b.Description)
	}
	if a.Description != "提交订单【执行页面：订单A (p1)】" {
		t.Fatalf("unexpected description: %q", a.Description)
	}
}

func TestExposePageToolCollidingWithServerToolGetsSuffix(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterServerTool(&ToolSpec{Name: "order.submit", Description: "服务端提交"})
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "页面提交"})
	pages := &fakePages{pages: map[string][]string{"s1": {"p1"}}, labels: map[string]string{"p1": "订单详情"}}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{TrustLevel: TrustAct, ID: "s1"})
	if findTool(tools, "order.submit") == nil {
		t.Fatal("server tool must keep base name")
	}
	if findTool(tools, "order.submit@p1") == nil {
		t.Fatalf("page tool must be suffixed, got %+v", tools)
	}
}

func TestExposeNilSession(t *testing.T) {
	reg := NewRegistry()
	c := NewCatalog(reg, &fakePages{})
	if got := c.Expose(nil); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}
