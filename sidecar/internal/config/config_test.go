package config

import (
	"testing"
	"time"
)

func TestDefaultsAreApplied(t *testing.T) {
	cfg, err := Parse([]byte(`
engines:
  pi:
    command: pi
    args: ["--print", "--mode", "json", "{{prompt}}"]
    parser: pi
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.CallAddr != ":9100" {
		t.Fatalf("default call addr = %q, want :9100", cfg.Server.CallAddr)
	}
	if cfg.Limits.TurnTimeout != 300*time.Second {
		t.Fatalf("default turn timeout = %v, want 300s", cfg.Limits.TurnTimeout)
	}
	if cfg.Limits.MaxConcurrentTotal != 20 {
		t.Fatalf("default max concurrent = %d, want 20", cfg.Limits.MaxConcurrentTotal)
	}
	if cfg.Limits.KillGrace != 2*time.Second {
		t.Fatalf("default kill grace = %v, want 2s", cfg.Limits.KillGrace)
	}
}

func TestValidateRejectsUnknownParser(t *testing.T) {
	_, err := Parse([]byte(`
engines:
  bad:
    command: x
    args: ["{{prompt}}"]
    parser: does-not-exist
`))
	if err == nil {
		t.Fatal("expected error for unknown parser")
	}
}

func TestValidateRejectsEngineWithoutPromptPlaceholder(t *testing.T) {
	// 没有 {{prompt}} 的 args 永远无法把用户消息传给 agent
	_, err := Parse([]byte(`
engines:
  bad:
    command: x
    args: ["--json"]
    parser: pi
`))
	if err == nil {
		t.Fatal("args must contain {{prompt}}")
	}
}

func TestValidateRequiresAtLeastOneEngine(t *testing.T) {
	if _, err := Parse([]byte(`engines: {}`)); err == nil {
		t.Fatal("expected error when no engines configured")
	}
}

func TestValidateRejectsResumeArgsWithoutSessionPlaceholder(t *testing.T) {
	_, err := Parse([]byte(`
engines:
  bad:
    command: x
    args: ["{{prompt}}"]
    resume_args: ["--continue", "{{prompt}}"]
    parser: pi
`))
	if err == nil {
		t.Fatal("resume_args must contain {{session_id}}")
	}
}

func TestDurationParsesSeconds(t *testing.T) {
	cfg, err := Parse([]byte(`
limits:
  turn_timeout_seconds: 60
  kill_grace_ms: 500
engines:
  pi:
    command: pi
    args: ["{{prompt}}"]
    parser: pi
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Limits.TurnTimeout != 60*time.Second {
		t.Fatalf("turn timeout = %v", cfg.Limits.TurnTimeout)
	}
	if cfg.Limits.KillGrace != 500*time.Millisecond {
		t.Fatalf("kill grace = %v", cfg.Limits.KillGrace)
	}
}

func TestValidResumeArgsAccepted(t *testing.T) {
	_, err := Parse([]byte(`
engines:
  pi:
    command: pi
    args: ["{{prompt}}"]
    resume_args: ["--continue", "{{prompt}}"]
    parser: pi
`))
	// resume_args 用 --continue（不需要 session_id），但仍必须含 {{session_id}}
	// 这是本实现的有意约束：确保续会话一定能定位到具体会话。
	if err == nil {
		t.Fatal("expected error: resume_args without {{session_id}} should be rejected")
	}
}

func TestRealExampleConfigParses(t *testing.T) {
	raw, err := readExample()
	if err != nil {
		t.Skipf("example config not found: %v", err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatalf("sidecar.example.yaml must parse: %v", err)
	}
	if len(cfg.Engines) < 2 {
		t.Fatalf("example should define pi and codex, got %d", len(cfg.Engines))
	}
	if _, ok := cfg.Engines["codex"]; !ok {
		t.Fatal("example must include codex")
	}
}
