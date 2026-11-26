package core

import "testing"

func TestToolSpecCloneIsDeepForAnnotations(t *testing.T) {
	s := &ToolSpec{Name: "a.b", Annotations: &Annotations{ReadOnlyHint: true}}
	c := s.Clone()
	c.Annotations.ReadOnlyHint = false
	if !s.Annotations.ReadOnlyHint {
		t.Fatal("Clone must not share the Annotations pointer")
	}
}

func TestToolSpecCloneNil(t *testing.T) {
	if (*ToolSpec)(nil).Clone() != nil {
		t.Fatal("Clone of nil must be nil")
	}
}
