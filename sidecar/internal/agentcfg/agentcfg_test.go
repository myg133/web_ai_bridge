package agentcfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTemplate 构造一个合法的凭证模板目录。
func makeTemplate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"auth.json":         `{"providers":{"x":{"apiKey":"k"}}}`,
		"models.json":       `{"providers":{}}`,
		"settings.json":     `{"defaultProvider":"x"}`,
		"models-store.json": `{}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPrepareCopiesTemplateFiles(t *testing.T) {
	tmpl := makeTemplate(t)
	dir, err := Prepare(Options{
		WorkRoot:         t.TempDir(),
		SessionID:        "sess-1",
		TemplateAgentDir: tmpl,
		SidecarBinary:    "/usr/local/bin/sidecar",
		UpstreamURL:      "http://framework/mcp/sess-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if filepath.Base(dir) != "agent" {
		t.Fatalf("agent dir = %q", dir)
	}
	for _, f := range []string{"auth.json", "models.json", "settings.json", "mcp.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s missing: %v", f, err)
		}
	}
}

func TestPrepareWritesMCPConfigWithDirectExposure(t *testing.T) {
	tmpl := makeTemplate(t)
	dir, err := Prepare(Options{
		WorkRoot:         t.TempDir(),
		SessionID:        "sess-2",
		TemplateAgentDir: tmpl,
		SidecarBinary:    "/bin/sidecar",
		UpstreamURL:      "http://fw/mcp/sess-2",
	})
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command     string   `json:"command"`
			Args        []string `json:"args"`
			Exposure    string   `json:"exposure"`
			Description string   `json:"description"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}

	srv, ok := cfg.MCPServers["aibridge"]
	if !ok {
		t.Fatalf("aibridge server missing: %s", raw)
	}
	// exposure 必须是 direct —— 默认 codemode 下模型看不到工具（实测结论）
	if srv.Exposure != "direct" {
		t.Fatalf("exposure = %q, want direct", srv.Exposure)
	}
	if srv.Command != "/bin/sidecar" {
		t.Fatalf("command = %q", srv.Command)
	}
	joined := strings.Join(srv.Args, " ")
	for _, want := range []string{
		"mcp-proxy", "--session", "sess-2", "--upstream", "http://fw/mcp/sess-2",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args missing %q: %v", want, srv.Args)
		}
	}
}

func TestPrepareIsIdempotent(t *testing.T) {
	tmpl := makeTemplate(t)
	opts := Options{
		WorkRoot: t.TempDir(), SessionID: "s", TemplateAgentDir: tmpl,
		SidecarBinary: "/bin/s", UpstreamURL: "http://fw/mcp/s",
	}
	d1, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("dir changed between calls: %q vs %q", d1, d2)
	}
}

func TestPrepareFailsWhenTemplateDirMissing(t *testing.T) {
	_, err := Prepare(Options{
		WorkRoot:         t.TempDir(),
		SessionID:        "s",
		TemplateAgentDir: filepath.Join(t.TempDir(), "nonexistent"),
		SidecarBinary:    "/bin/s",
		UpstreamURL:      "http://fw/mcp/s",
	})
	if err == nil {
		t.Fatal("expected error when template dir is missing")
	}
}

func TestPrepareRequiresAuthFile(t *testing.T) {
	// 模板缺 auth.json 时应明确报错（否则运行期才发现模型不可用）
	dir := t.TempDir()
	for _, f := range []string{"models.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Prepare(Options{
		WorkRoot: t.TempDir(), SessionID: "s",
		TemplateAgentDir: dir, SidecarBinary: "/bin/s", UpstreamURL: "http://x/mcp/s",
	})
	if err == nil {
		t.Fatal("expected error when auth.json is missing in template")
	}
	if !strings.Contains(err.Error(), "auth.json") {
		t.Fatalf("error should name the missing file: %v", err)
	}
}

func TestPrepareRequiresModelsAndSettings(t *testing.T) {
	for _, missing := range []string{"models.json", "settings.json"} {
		dir := t.TempDir()
		for _, f := range requiredTemplateFiles {
			if f == missing {
				continue
			}
			_ = os.WriteFile(filepath.Join(dir, f), []byte(`{}`), 0o600)
		}
		_, err := Prepare(Options{
			WorkRoot: t.TempDir(), SessionID: "s",
			TemplateAgentDir: dir, SidecarBinary: "/bin/s", UpstreamURL: "http://x/mcp/s",
		})
		if err == nil {
			t.Fatalf("expected error when %s is missing", missing)
		}
	}
}

func TestPrepareRejectsEmptyRequiredOptions(t *testing.T) {
	cases := []Options{
		{SessionID: "s", TemplateAgentDir: "/x", SidecarBinary: "/b", UpstreamURL: "/u"},
		{WorkRoot: "/w", TemplateAgentDir: "/x", SidecarBinary: "/b", UpstreamURL: "/u"},
		{WorkRoot: "/w", SessionID: "s", TemplateAgentDir: "/x", UpstreamURL: "/u"},
		{WorkRoot: "/w", SessionID: "s", TemplateAgentDir: "/x", SidecarBinary: "/b"},
	}
	for i, opts := range cases {
		if _, err := Prepare(opts); err == nil {
			t.Fatalf("case %d: expected error for empty required option", i)
		}
	}
}

func TestEnvMapsByEngine(t *testing.T) {
	dir := "/some/agent/dir"
	if got := Env(dir, "pi")["PI_CODING_AGENT_DIR"]; got != dir {
		t.Fatalf("pi env = %q", got)
	}
	if got := Env(dir, "codex")["CODEX_HOME"]; got != dir {
		t.Fatalf("codex env = %q", got)
	}
	if got := Env(dir, "unknown-engine")["PI_CODING_AGENT_DIR"]; got != dir {
		t.Fatalf("default env should map to PI_CODING_AGENT_DIR, got %v", Env(dir, "x"))
	}
}

// TestPrepareDisablesBuiltinTools 断言生成的 settings.json 里 defaultTools 为空。
//
// 为什么必须：pi 默认挂载 read/bash/edit/write，在网页助手场景下
// 模型会去翻本地文件系统找「页面」（实测发生），甚至可能执行命令。
func TestPrepareDisablesBuiltinTools(t *testing.T) {
	tmpl := makeTemplate(t)
	// 模板里故意带一些其他设置，验证不会被丢掉
	if err := os.WriteFile(filepath.Join(tmpl, "settings.json"),
		[]byte(`{"defaultProvider":"x","defaultModel":"m","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	dir, err := Prepare(Options{
		WorkRoot: t.TempDir(), SessionID: "s",
		TemplateAgentDir: tmpl, SidecarBinary: "/bin/s", UpstreamURL: "http://x/mcp/s",
	})
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	tools, ok := got["defaultTools"].([]any)
	if !ok {
		t.Fatalf("defaultTools must be an empty array, got %v", got["defaultTools"])
	}
	if len(tools) != 0 {
		t.Fatalf("defaultTools must be empty, got %v", tools)
	}
	// 其他设置必须保留
	if got["defaultProvider"] != "x" || got["defaultModel"] != "m" {
		t.Fatalf("other settings lost: %v", got)
	}
}

// TestDisableBuiltinToolsRejectsBadJSON 断言模板 settings.json 损坏时明确报错。
func TestDisableBuiltinToolsRejectsBadJSON(t *testing.T) {
	tmpl := makeTemplate(t)
	if err := os.WriteFile(filepath.Join(tmpl, "settings.json"), []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Prepare(Options{
		WorkRoot: t.TempDir(), SessionID: "s",
		TemplateAgentDir: tmpl, SidecarBinary: "/bin/s", UpstreamURL: "http://x/mcp/s",
	})
	if err == nil {
		t.Fatal("expected error for invalid settings.json")
	}
}

// TestProxyArgsIncludeUpstreamRoutes 断言后端上游被写进 mcp-proxy 参数。
//
// 场景：agent 只配置一个 stdio MCP Server，由 sidecar 把
// 「框架 + 后端业务系统」平铺成一份工具表。
func TestProxyArgsIncludeUpstreamRoutes(t *testing.T) {
	args := proxyArgs(Options{
		SessionID:   "s1",
		UpstreamURL: "http://fw/mcp/s1",
		UpstreamRoutes: []RouteConfig{
			{Name: "erp", URL: "http://erp/mcp", Prefix: "erp"},
			{Name: "crm", URL: "http://crm/mcp"}, // 无 prefix → 用 name
			{Name: "broken"},                     // 无 url → 跳过
		},
	})

	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--upstream http://fw/mcp/s1",
		"--route name=erp,url=http://erp/mcp,prefix=erp",
		"--route name=crm,url=http://crm/mcp,prefix=crm",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args = %v, missing %q", args, want)
		}
	}
	if strings.Contains(joined, "broken") {
		t.Fatalf("route without url must be skipped: %v", args)
	}
}

// TestProxyArgsSingleUpstreamUnchanged 断言没有后端上游时参数保持原样。
//
// 向后兼容：既有部署升级后行为不应改变。
func TestProxyArgsSingleUpstreamUnchanged(t *testing.T) {
	args := proxyArgs(Options{SessionID: "s1", UpstreamURL: "http://fw/mcp/s1"})
	want := []string{"mcp-proxy", "--session", "s1", "--upstream", "http://fw/mcp/s1"}
	if len(args) != len(want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args = %v, want %v", args, want)
		}
	}
}
