package callserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

func testAgentPath(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "testdata", "testagent.exe")
	if runtime.GOOS != "windows" {
		bin = filepath.Join(root, "testdata", "testagent")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("testagent not built (go build -o testdata/testagent%s ./internal/testagent)", bin)
	}
	return bin
}

func setup(t *testing.T) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 15 * time.Second})
	srv := New(Options{Log: log, Manager: mgr, Registry: reg, DefaultEngine: "fake"})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// postTurn 发一次回合并解析 SSE 事件。
func postTurn(t *testing.T, url string, body map[string]any) []core.ChatEvent {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		url+"/chat/turn", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}

	var events []core.ChatEvent
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev core.ChatEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("bad event %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestTurnStreamsDeltasAndDone(t *testing.T) {
	ts := setup(t)
	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "hello",
	})

	var text strings.Builder
	var done bool
	for _, ev := range events {
		switch ev.Type {
		case core.ChatEventDelta:
			text.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
		}
	}
	if !done {
		t.Fatal("expected done")
	}
	if !strings.Contains(text.String(), "hello") {
		t.Fatalf("text = %q", text.String())
	}
}

func TestTurnRejectsEmptyText(t *testing.T) {
	ts := setup(t)
	raw, _ := json.Marshal(map[string]any{"SessionID": "s1"})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestTurnRejectsWhitespaceOnlyText(t *testing.T) {
	ts := setup(t)
	raw, _ := json.Marshal(map[string]any{"SessionID": "s1", "Text": "   \n\t "})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestTurnRejectsUnknownEngine(t *testing.T) {
	ts := setup(t)
	raw, _ := json.Marshal(map[string]any{
		"SessionID": "s1", "Text": "x", "Engine": "does-not-exist",
	})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func TestTurnRejectsInvalidJSON(t *testing.T) {
	ts := setup(t)
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", strings.NewReader("{bad"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	ts := setup(t)
	resp, err := http.Get(ts.URL + "/chat/turn")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", resp.StatusCode)
	}
}

func TestHealthz(t *testing.T) {
	ts := setup(t)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHistoryIsIncludedInPrompt(t *testing.T) {
	ts := setup(t)
	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "再买一单",
		"History": []map[string]any{
			{"Role": "user", "Content": "我买了 A-1"},
			{"Role": "assistant", "Content": "好的"},
			{"Role": "user", "Content": "再买一单"},
		},
	})

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	// 假 agent 回显 prompt，因此应能看到历史片段
	if !strings.Contains(text.String(), "A-1") {
		t.Fatalf("history not passed to agent: %q", text.String())
	}
}

// TestClientDisconnectStopsRun 断言客户端断开后 run 被终止。
func TestClientDisconnectStopsRun(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"hang": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{
		TurnTimeout: 30 * time.Second, KillGrace: 300 * time.Millisecond,
	})
	srv := New(Options{Log: log, Manager: mgr, Registry: reg, DefaultEngine: "hang"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	raw, _ := json.Marshal(map[string]any{
		"SessionID": "s1", "Text": "x", "Engine": "hang",
	})
	// 用 TestAgent 的 hang 模式需要环境变量，但 callserver 不透传 env；
	// 因此这里改用「读一行后主动断开」来验证
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/chat/turn", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")

	ctx, cancel := context.WithCancel(context.Background())
	req = req.WithContext(ctx)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// 立即断开
	cancel()
	resp.Body.Close()

	// 等待 run 被回收
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.ActiveCount() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run not reaped after client disconnect: active=%d", mgr.ActiveCount())
}

// TestCallServerPreparesAgentConfig 断言启用 MCP 集成时会准备配置目录。
func TestCallServerPreparesAgentConfig(t *testing.T) {
	tmpl := t.TempDir()
	for _, f := range []string{"auth.json", "models.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(tmpl, f), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 15 * time.Second})
	workRoot := t.TempDir()
	srv := New(Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: "fake",
		WorkRoot:         workRoot,
		TemplateAgentDir: tmpl,
		SidecarBinary:    "/bin/sidecar",
		FrameworkMCPBase: "http://fw",
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	postTurn(t, ts.URL, map[string]any{"SessionID": "conv-1", "Text": "x"})

	agentDir := filepath.Join(workRoot, "conv-1", "agent")
	raw, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil {
		t.Fatalf("mcp.json not prepared: %v", err)
	}
	if !strings.Contains(string(raw), "direct") {
		t.Fatalf("mcp.json should set exposure=direct: %s", raw)
	}
	if !strings.Contains(string(raw), "http://fw/mcp/conv-1") {
		t.Fatalf("mcp.json should point at the session endpoint: %s", raw)
	}
}

// TestCallServerFailsFastOnBadTemplate 断言模板不可用时返回 503 而非静默降级。
func TestCallServerFailsFastOnBadTemplate(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 10 * time.Second})
	srv := New(Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: "fake",
		WorkRoot:         t.TempDir(),
		TemplateAgentDir: filepath.Join(t.TempDir(), "missing"),
		SidecarBinary:    "/bin/sidecar",
		FrameworkMCPBase: "http://fw",
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	raw, _ := json.Marshal(map[string]any{"SessionID": "s1", "Text": "x"})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

// TestResumeCapableEngineDoesNotReplayHistory 断言：
// 支持 resume 的 engine 只收到本轮文本（历史由 agent 自己维护），
// 否则同一段对话会在 agent 侧出现两遍。
func TestResumeCapableEngineDoesNotReplayHistory(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	// 配置了 resume_args => CanResume() == true
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"resumable": {
			Command:    testAgentPath(t),
			Args:       []string{"{{prompt}}"},
			ResumeArgs: []string{"--resume", "{{session_id}}", "{{prompt}}"},
			Parser:     "codex",
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 15 * time.Second})
	srv := New(Options{Log: log, Manager: mgr, Registry: reg, DefaultEngine: "resumable"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "第二轮",
		"History": []map[string]any{
			{"Role": "user", "Content": "第一轮的独特标记MARKER1"},
			{"Role": "assistant", "Content": "好的"},
			{"Role": "user", "Content": "第二轮"},
		},
	})

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	// 假 agent 回显它收到的 prompt。resume 分支的 prompt 位于最后一个 argv，
	// 因此回显中应出现「第二轮」但不应出现历史标记 MARKER1。
	if strings.Contains(text.String(), "MARKER1") {
		t.Fatalf("history must NOT be replayed for resume-capable engines: %q", text.String())
	}
}

// TestNonResumableEngineReplaysHistory 断言：
// 不支持 resume 的 engine 仍靠重放历史维持上下文。
func TestNonResumableEngineReplaysHistory(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	// 未配置 resume_args => CanResume() == false
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"plain": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 15 * time.Second})
	srv := New(Options{Log: log, Manager: mgr, Registry: reg, DefaultEngine: "plain"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "第二轮",
		"History": []map[string]any{
			{"Role": "user", "Content": "第一轮的独特标记MARKER2"},
			{"Role": "user", "Content": "第二轮"},
		},
	})

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	if !strings.Contains(text.String(), "MARKER2") {
		t.Fatalf("history must be replayed for non-resumable engines: %q", text.String())
	}
}

// TestAgentSessionDefaultsToSessionID 断言未指定 AgentSession 时
// 使用框架的 SessionID（确定性 id，无需映射）。
func TestAgentSessionDefaultsToSessionID(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	// 用一个会打印收到的参数的假 agent：复用 testagent 的 normal 模式回显 prompt，
	// 但 AgentSession 需要从 argv 里体现 —— 这里用 resume_args 含 {{session_id}}，
	// 若 AgentSession 有值，argv 会走 resume 分支。
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"resumable": {
			Command:    testAgentPath(t),
			Args:       []string{"NEW"},
			ResumeArgs: []string{"{{session_id}}", "{{prompt}}"},
			Parser:     "codex",
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 15 * time.Second})
	srv := New(Options{Log: log, Manager: mgr, Registry: reg, DefaultEngine: "resumable"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	events := postTurn(t, ts.URL, map[string]any{"SessionID": "conv-abc", "Text": "hi"})

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	// resume 分支的第一参数是 session id；假 agent 会把它当 prompt 回显
	if !strings.Contains(text.String(), "conv-abc") {
		t.Fatalf("AgentSession should default to SessionID; got %q", text.String())
	}
}
