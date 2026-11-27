package engine

import (
	"strings"
	"testing"

	"github.com/aibridge/ai-bridge/sidecar/internal/config"
)

func TestBuildExpandsPrompt(t *testing.T) {
	e, err := New(Spec{
		Name:          "test",
		Command:       "agent",
		Args:          []string{"--json", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})
	if err != nil {
		t.Fatal(err)
	}

	argv, _, err := e.Build(TurnInput{Prompt: "帮我下单"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agent", "--json", "帮我下单"}
	if len(argv) != len(want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, argv[i], want[i])
		}
	}
}

func TestBuildKeepsPromptAsSingleArgument(t *testing.T) {
	// prompt 含空格与引号时不应破坏参数边界
	e, _ := New(Spec{
		Name: "t", Command: "agent",
		Args:          []string{"{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})
	prompt := `他说 "你好" 并 且加了空格`
	argv, _, _ := e.Build(TurnInput{Prompt: prompt}, "")
	if len(argv) != 2 {
		t.Fatalf("argv = %v", argv)
	}
	if argv[1] != prompt {
		t.Fatalf("argv[1] = %q, want %q", argv[1], prompt)
	}
}

func TestBuildUsesResumeArgsWhenSessionIDGiven(t *testing.T) {
	e, _ := New(Spec{
		Name:          "test",
		Command:       "agent",
		Args:          []string{"run", "{{prompt}}"},
		ResumeArgs:    []string{"resume", "{{session_id}}", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})

	argv, _, _ := e.Build(TurnInput{Prompt: "继续"}, "sess-1")
	got := strings.Join(argv, " ")
	want := "agent resume sess-1 继续"
	if got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestBuildFallsBackToArgsWhenNoResumeArgs(t *testing.T) {
	e, _ := New(Spec{
		Name: "test", Command: "agent",
		Args:          []string{"run", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})

	argv, _, _ := e.Build(TurnInput{Prompt: "x"}, "sess-1")
	if argv[len(argv)-1] != "x" {
		t.Fatalf("should use args when resume_args absent: %v", argv)
	}
}

func TestBuildIncludesConfiguredEnv(t *testing.T) {
	e, _ := New(Spec{
		Name: "t", Command: "agent",
		Args:          []string{"{{prompt}}"},
		Env:           map[string]string{"A": "1"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})
	_, env, _ := e.Build(TurnInput{Prompt: "x", Env: map[string]string{"B": "2"}}, "")
	joined := strings.Join(env, ",")
	if !strings.Contains(joined, "A=1") || !strings.Contains(joined, "B=2") {
		t.Fatalf("env = %v", env)
	}
}

func TestNewRejectsInvalidSpec(t *testing.T) {
	if _, err := New(Spec{}); err == nil {
		t.Fatal("expected error for empty spec")
	}
	if _, err := New(Spec{Name: "x", Command: "c"}); err == nil {
		t.Fatal("expected error for missing args")
	}
	if _, err := New(Spec{Name: "x", Command: "c", Args: []string{"{{prompt}}"}}); err == nil {
		t.Fatal("expected error for missing parser factory")
	}
}

func TestRegistryLoadFromConfig(t *testing.T) {
	r := NewRegistry()
	err := r.LoadFromConfig(map[string]config.EngineConfig{
		"pi": {Command: "pi", Args: []string{"--print", "{{prompt}}"}, Parser: "pi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get("pi"); !ok {
		t.Fatal("pi not registered")
	}
	if len(r.Names()) != 1 {
		t.Fatalf("names = %v", r.Names())
	}
}

func TestRegistryRejectsUnknownParser(t *testing.T) {
	r := NewRegistry()
	err := r.LoadFromConfig(map[string]config.EngineConfig{
		"x": {Command: "x", Args: []string{"{{prompt}}"}, Parser: "nope"},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRegistryRejectsDuplicate(t *testing.T) {
	r := NewRegistry()
	e, _ := New(Spec{Name: "a", Command: "c", Args: []string{"{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} }})
	if err := r.Register(e); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(e); err == nil {
		t.Fatal("expected duplicate error")
	}
}
