package core

import "testing"

func TestRegisterServerToolRejectsDuplicate(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "a.b", Description: "d", InputSchema: map[string]any{}}
	if err := r.RegisterServerTool(spec); err != nil {
		t.Fatalf("first register failed: %v", err)
	}
	if err := r.RegisterServerTool(&ToolSpec{Name: "a.b"}); err == nil {
		t.Fatal("duplicate register must fail")
	}
}

func TestRegisterPageToolScopesToPage(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "x.y"}
	if err := r.RegisterPageTool("p1", spec); err != nil {
		t.Fatal(err)
	}
	if spec.Scope != ScopePage {
		t.Fatalf("scope = %q, want %q", spec.Scope, ScopePage)
	}
	got := r.PageTools("p1")
	if len(got) != 1 || got[0].Name != "x.y" {
		t.Fatalf("unexpected page tools: %+v", got)
	}
	if len(r.PageTools("p2")) != 0 {
		t.Fatal("p2 must have no tools")
	}
}

func TestRegisterPageToolClonesSpec(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "x.y", Description: "before"}
	_ = r.RegisterPageTool("p1", spec)
	spec.Description = "after"
	got := r.PageTools("p1")
	if got[0].Description != "before" {
		t.Fatalf("registry must hold a clone, got %q", got[0].Description)
	}
}

func TestUnregisterAndRemovePage(t *testing.T) {
	r := NewRegistry()
	_ = r.RegisterPageTool("p1", &ToolSpec{Name: "a.b"})
	_ = r.RegisterPageTool("p1", &ToolSpec{Name: "c.d"})
	removed := r.UnregisterPageTool("p1", []string{"a.b", "missing"})
	if len(removed) != 1 || removed[0] != "a.b" {
		t.Fatalf("unexpected removed: %+v", removed)
	}
	r.RemovePage("p1")
	if len(r.PageTools("p1")) != 0 {
		t.Fatal("RemovePage must drop all tools")
	}
}

func TestServerToolsSortedByName(t *testing.T) {
	r := NewRegistry()
	_ = r.RegisterServerTool(&ToolSpec{Name: "z.z"})
	_ = r.RegisterServerTool(&ToolSpec{Name: "a.a"})
	got := r.ServerTools()
	if len(got) != 2 || got[0].Name != "a.a" || got[1].Name != "z.z" {
		t.Fatalf("unexpected order: %+v", got)
	}
}

func TestHasServerTool(t *testing.T) {
	r := NewRegistry()
	_ = r.RegisterServerTool(&ToolSpec{Name: "a.b"})
	if !r.HasServerTool("a.b") || r.HasServerTool("nope") {
		t.Fatal("HasServerTool mismatch")
	}
}
