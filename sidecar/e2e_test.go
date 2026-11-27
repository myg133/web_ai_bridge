package sidecar_test

// 端到端：浏览器 WS → 框架 → sidecar(HTTP+SSE) → 假 agent 进程 → 原路返回。
//
// 这个测试是整个 M6.1 的验收点：它证明框架侧零改动就能接上 sidecar。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"github.com/aibridge/ai-bridge/go/pkg/core"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/aibridge/ai-bridge/sidecar/internal/callserver"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
	"github.com/coder/websocket"
)

func testAgentPath(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "testdata", "testagent.exe")
	if runtime.GOOS != "windows" {
		bin = filepath.Join(root, "testdata", "testagent")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("testagent not built; run: go build -o testdata/testagent%s ./internal/testagent", bin[len(bin)-4:])
	}
	return bin
}

// TestFrameworkToSidecarToAgent 验证完整链路。
func TestFrameworkToSidecarToAgent(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// --- 1. 起 sidecar ---
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(discard, runmanager.Limits{TurnTimeout: 20 * time.Second})
	callSrv := callserver.New(callserver.Options{
		Log: discard, Manager: mgr, Registry: reg, DefaultEngine: "fake",
	})
	sidecarTS := httptest.NewServer(callSrv.Handler())
	defer sidecarTS.Close()

	// --- 2. 起框架，RemoteChatURL 指向 sidecar ---
	fw := server.NewServer(discard, server.Config{
		RemoteChatURL: sidecarTS.URL + "/chat/turn",
	})
	fwTS := httptest.NewServer(fw.Handler())
	defer fwTS.Close()

	// --- 3. 浏览器连接并发消息 ---
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn := dial(t, ctx, fwTS.URL)
	defer conn.Close(websocket.StatusNormalClosure, "")

	writeJSON(t, ctx, conn, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readJSON(t, ctx, conn) // page.ready

	writeJSON(t, ctx, conn, map[string]any{"type": "chat.message", "text": "你好"})

	var text strings.Builder
	var done bool
	for !done {
		msg := readJSON(t, ctx, conn)
		switch msg["type"] {
		case "chat.delta":
			if s, ok := msg["text"].(string); ok {
				text.WriteString(s)
			}
		case "chat.done":
			done = true
		case "chat.error":
			t.Fatalf("chat error: %v", msg["message"])
		}
	}

	if !strings.Contains(text.String(), "你好") {
		t.Fatalf("reply = %q, want to contain 你好", text.String())
	}

	// 框架应已写入会话历史
	var found bool
	for _, s := range fw.Hub().Sessions() {
		if len(s.History) == 2 {
			found = true
			if s.History[0].Role != "user" || s.History[0].Content != "你好" {
				t.Fatalf("unexpected history[0]: %+v", s.History[0])
			}
			if s.History[1].Role != "assistant" || !strings.Contains(s.History[1].Content, "你好") {
				t.Fatalf("unexpected history[1]: %+v", s.History[1])
			}
		}
	}
	if !found {
		t.Fatalf("history not recorded in framework; sessions=%d", len(fw.Hub().Sessions()))
	}
}

// TestSidecarUnavailableProducesChatError 断言 sidecar 不可用时，
// 用户收到明确的 chat.error 而不是一直转圈。
func TestSidecarUnavailableProducesChatError(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	fw := server.NewServer(discard, server.Config{
		// 指向一个不存在的端口
		RemoteChatURL: "http://127.0.0.1:1/chat/turn",
	})
	fwTS := httptest.NewServer(fw.Handler())
	defer fwTS.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	conn := dial(t, ctx, fwTS.URL)
	defer conn.Close(websocket.StatusNormalClosure, "")

	writeJSON(t, ctx, conn, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readJSON(t, ctx, conn)

	writeJSON(t, ctx, conn, map[string]any{"type": "chat.message", "text": "x"})

	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("expected chat.error when sidecar is unreachable")
		default:
		}
		msg := readJSON(t, ctx, conn)
		if msg["type"] == "chat.error" {
			return
		}
	}
}

// TestMultiTurnKeepsHistory 断言多回合时历史被逐步累积。
func TestMultiTurnKeepsHistory(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: testAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(discard, runmanager.Limits{TurnTimeout: 20 * time.Second})
	callSrv := callserver.New(callserver.Options{
		Log: discard, Manager: mgr, Registry: reg, DefaultEngine: "fake",
	})
	sidecarTS := httptest.NewServer(callSrv.Handler())
	defer sidecarTS.Close()

	fw := server.NewServer(discard, server.Config{RemoteChatURL: sidecarTS.URL + "/chat/turn"})
	fwTS := httptest.NewServer(fw.Handler())
	defer fwTS.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	conn := dial(t, ctx, fwTS.URL)
	defer conn.Close(websocket.StatusNormalClosure, "")

	writeJSON(t, ctx, conn, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readJSON(t, ctx, conn)

	for i, text := range []string{"第一句", "第二句"} {
		writeJSON(t, ctx, conn, map[string]any{"type": "chat.message", "text": text})

		var done bool
		for !done {
			msg := readJSON(t, ctx, conn)
			switch msg["type"] {
			case "chat.done":
				done = true
			case "chat.error":
				t.Fatalf("turn %d error: %v", i, msg["message"])
			}
		}
	}

	for _, s := range fw.Hub().Sessions() {
		if len(s.History) == 4 {
			return // 两轮 × (user + assistant)
		}
	}
	t.Fatalf("expected 4 history entries after two turns")
}

// --- 辅助 ---

func dial(t *testing.T, ctx context.Context, httpURL string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http") + "/ws"
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeJSON(t *testing.T, ctx context.Context, c *websocket.Conn, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, ctx context.Context, c *websocket.Conn) map[string]any {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, raw, err := c.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestAgentCallsFrameworkToolViaMCPProxy 是全链路验收：
// 假 agent 经 sidecar 的 mcp-proxy 调用框架的页面工具。
func TestAgentCallsFrameworkToolViaMCPProxy(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 凭证模板
	tmpl := t.TempDir()
	for _, f := range []string{"auth.json", "models.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(tmpl, f), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sidecarBin := buildSidecarBinary(t)

	// 起框架。同一个实例既提供 /mcp/{sessionId}，也承载 WS 会话 ——
	// 必须是同一个，否则 MCP 请求找不到 WS 上建立的会话。
	fw := server.NewServer(discard, server.Config{})
	fwTS := httptest.NewServer(fw.Handler())
	defer fwTS.Close()

	// 起 sidecar，engine 用 toolagent
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"toolagent": {Command: toolAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(discard, runmanager.Limits{TurnTimeout: 40 * time.Second})
	callSrv := callserver.New(callserver.Options{
		Log: discard, Manager: mgr, Registry: reg, DefaultEngine: "toolagent",
		WorkRoot:         t.TempDir(),
		TemplateAgentDir: tmpl,
		SidecarBinary:    sidecarBin,
		FrameworkMCPBase: fwTS.URL,
	})
	sidecarTS := httptest.NewServer(callSrv.Handler())
	defer sidecarTS.Close()

	// 把 sidecar 接进同一个框架实例（ChatRelay 公开，可直接 SetHandler）
	fw.ChatRelay().SetHandler(server.NewRemoteChatHandler(sidecarTS.URL + "/chat/turn"))

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	conn := dial(t, ctx, fwTS.URL)
	defer conn.Close(websocket.StatusNormalClosure, "")

	writeJSON(t, ctx, conn, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readJSON(t, ctx, conn)

	writeJSON(t, ctx, conn, map[string]any{"type": "chat.message", "text": "操作页面"})

	var text strings.Builder
	var done bool
	for !done {
		msg := readJSON(t, ctx, conn)
		switch msg["type"] {
		case "chat.delta":
			if s, ok := msg["text"].(string); ok {
				text.WriteString(s)
			}
		case "chat.done":
			done = true
		case "chat.error":
			t.Fatalf("chat error: %v", msg["message"])
		}
	}

	got := text.String()
	if !strings.Contains(got, "CALLED") {
		t.Fatalf("agent did not call a framework tool: %q", got)
	}
	if !strings.Contains(got, "list_pages") && !strings.Contains(got, "read_page") {
		t.Fatalf("expected list_pages/read_page to be called, got %q", got)
	}
}

// buildSidecarBinary 编译 sidecar 二进制（mcp.json 的 command 需要真实可执行文件）。
func buildSidecarBinary(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "sidecar")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./cmd/sidecar")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build sidecar: %v\n%s", err, b)
	}
	return out
}

func toolAgentPath(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "testdata", "toolagent.exe")
	if runtime.GOOS != "windows" {
		bin = filepath.Join(root, "testdata", "toolagent")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("toolagent not built: go build -o testdata/toolagent%s ./internal/testagent/toolagent",
			map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"])
	}
	return bin
}

// TestResumeKeepsAgentHistory 验证 M6.2 的核心价值：
// 同一会话的第二轮，agent 能记住第一轮的内容。
//
// 用真 pi（若可用）+ 你提供的模型配置。不可用时 skip。
func TestResumeKeepsAgentHistory(t *testing.T) {
	if os.Getenv("E2E_REAL_PI") != "1" {
		t.Skip("set E2E_REAL_PI=1 to run against a real pi binary")
	}

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	workRoot := t.TempDir()

	// 复用本机的 pi 配置作为模板
	tmpl := t.TempDir()
	for _, f := range []string{"auth.json", "models.json", "models.yaml", "models-store.json", "settings.json"} {
		src := filepath.Join(homeAgentDir(t), f)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(tmpl, f), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 必须有 auth.json 与 settings.json
	for _, f := range []string{"auth.json", "settings.json"} {
		if _, err := os.Stat(filepath.Join(tmpl, f)); err != nil {
			t.Skipf("pi config %s not available", f)
		}
	}

	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"pi": {
			Command: "pi",
			Args: []string{"--print", "--mode", "json",
				"--session-id", "{{session_id}}", "{{prompt}}"},
			ResumeArgs: []string{"--print", "--mode", "json",
				"--session-id", "{{session_id}}", "{{prompt}}"},
			Parser: "pi",
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(discard, runmanager.Limits{TurnTimeout: 120 * time.Second})
	callSrv := callserver.New(callserver.Options{
		Log: discard, Manager: mgr, Registry: reg, DefaultEngine: "pi",
		WorkRoot:         workRoot,
		TemplateAgentDir: tmpl,
		SidecarBinary:    "pi-not-used", // pi 不需要 mcp-proxy 的 sidecar binary
		FrameworkMCPBase: "",            // 不启用 MCP，只测续会话
	})
	ts := httptest.NewServer(callSrv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	// 第一轮：让它记住一个数字
	res1 := postTurnRaw(t, ctx, ts.URL, map[string]any{
		"SessionID": "resume-test-001",
		"Text":      "记住这个数字：7391。只回复 OK。",
	})
	_ = res1

	// 第二轮：问它记不记得（无 History，完全靠 agent 自己的会话）
	res2 := postTurnRaw(t, ctx, ts.URL, map[string]any{
		"SessionID": "resume-test-001",
		"Text":      "我刚才让你记的数字是多少？只回答数字。",
	})

	if !strings.Contains(res2, "7391") {
		t.Fatalf("agent did not remember across turns: %q", res2)
	}
}

func homeAgentDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	return filepath.Join(home, ".pi", "agent")
}

// postTurnRaw 发一个回合，返回拼接后的文本。
func postTurnRaw(t *testing.T, ctx context.Context, baseURL string, body map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/turn", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var text strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev core.ChatEvent
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev); err != nil {
			continue
		}
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
		if ev.Type == core.ChatEventError {
			t.Fatalf("turn error: %s", ev.Message)
		}
	}
	return text.String()
}
