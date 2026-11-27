// Command toolagent 是一个假 agent，它会：
//
//  1. 从 PI_CODING_AGENT_DIR/mcp.json 读出 MCP server 配置
//  2. 启动它（stdio，即 sidecar mcp-proxy）
//  3. initialize → tools/list → 调用第一个工具
//  4. 把结果作为 agent_message 输出（JSONL，形状对齐 codex parser）
//
// 用于端到端验证「agent 经 sidecar 的 mcp-proxy 调到框架的页面工具」。
// 它模拟真实 agent 的 MCP 交互，但不涉及 LLM。
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
)

func emit(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	fmt.Fprintln(os.Stdout, string(b))
	os.Stdout.Sync()
}

type rpcReq struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResp struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func fail(msg string) {
	emit(map[string]any{"type": "error", "message": msg})
	os.Exit(0) // 用错误事件表达失败，而不是非零退出（sidecar 会转成 chat.error）
}

func main() {
	emit(map[string]any{"type": "thread.started", "thread_id": "tool-agent-001"})

	agentDir := os.Getenv("PI_CODING_AGENT_DIR")
	if agentDir == "" {
		fail("PI_CODING_AGENT_DIR not set")
		return
	}

	raw, err := os.ReadFile(agentDir + "/mcp.json")
	if err != nil {
		fail("read mcp.json: " + err.Error())
		return
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fail("parse mcp.json: " + err.Error())
		return
	}
	srv, ok := cfg.MCPServers["aibridge"]
	if !ok {
		fail("no aibridge server in mcp.json")
		return
	}

	// 启动 MCP server（即 sidecar mcp-proxy）
	cmd := exec.Command(srv.Command, srv.Args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		fail("stdin pipe: " + err.Error())
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail("stdout pipe: " + err.Error())
		return
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fail("start mcp server: " + err.Error())
		return
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)

	call := func(req rpcReq) (*rpcResp, error) {
		b, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			return nil, err
		}
		if !sc.Scan() {
			return nil, fmt.Errorf("no response to %s", req.Method)
		}
		var resp rpcResp
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			return nil, err
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return &resp, nil
	}

	// initialize
	if _, err := call(rpcReq{
		JSONRPC: "2.0", ID: 1, Method: "initialize",
		Params: map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}},
	}); err != nil {
		fail("initialize: " + err.Error())
		return
	}

	// tools/list
	resp, err := call(rpcReq{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	if err != nil {
		fail("tools/list: " + err.Error())
		return
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &listed); err != nil {
		fail("parse tools/list: " + err.Error())
		return
	}
	if len(listed.Tools) == 0 {
		fail("no tools exposed by framework")
		return
	}

	// 调用第一个工具（通常是 list_pages）
	toolName := listed.Tools[0].Name
	resp, err = call(rpcReq{
		JSONRPC: "2.0", ID: 3, Method: "tools/call",
		Params: map[string]any{"name": toolName, "arguments": map[string]any{}},
	})
	if err != nil {
		fail("tools/call: " + err.Error())
		return
	}

	var called struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &called); err != nil {
		fail("parse tools/call: " + err.Error())
		return
	}
	text := ""
	if len(called.Content) > 0 {
		text = called.Content[0].Text
	}

	emit(map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id": "i1", "type": "agent_message",
			"text": fmt.Sprintf("CALLED %s -> %s", toolName, truncate(text, 300)),
		},
	})
	emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
