// Command embed-demo 演示形态 C：一个静态服务器托管宿主页面，
// 内嵌 <script src="/embed.js">，即获得 AI 按钮与浮层。
//
// 运行：
//
//	go run ./examples/embed-demo
//	# 浏览器打开 http://localhost:8099
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
)

const hostPage = `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><title>宿主系统</title></head>
<body>
  <h1>订单管理</h1>
  <label for="sku">SKU</label>
  <input id="sku" value="A-102">
  <button id="submit">提交订单</button>
  <div id="result"></div>
  <script>
    document.getElementById('submit').addEventListener('click', () => {
      const sku = document.getElementById('sku').value;
      document.getElementById('result').textContent = '已提交 ' + sku;
    });
  </script>
  <script src="/embed.js" data-site="demo" data-token="demo-user"></script>
</body>
</html>`

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	// 资源路径可由环境变量指定；默认按仓库布局推导。
	distDir := os.Getenv("AI_BRIDGE_DIST")
	if distDir == "" {
		wd, _ := os.Getwd()
		distDir = wd + "/../js/packages/embed/dist"
	}
	embedJS, err := os.ReadFile(distDir + "/embed.js")
	if err != nil {
		fmt.Fprintf(os.Stderr, "先构建前端 (cd js/packages/embed && pnpm build): %v\n", err)
		os.Exit(1)
	}
	bridgeJS, _ := os.ReadFile(distDir + "/host-bridge.js")

	srv := server.NewServer(log, server.Config{
		ChatHandler: &echoHandler{},
		Assets:      server.Assets{EmbedJS: embedJS, HostBridgeJS: bridgeJS},
	})

	mux := http.NewServeMux()
	mux.Handle("/", srv.Handler())
	mux.HandleFunc("/host", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(hostPage))
	})

	ln, err := net.Listen("tcp", "127.0.0.1:8099")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	log.Info("embed demo", "url", "http://127.0.0.1:8099/host")
	_ = http.Serve(ln, mux)
}

// echoHandler 是最小 ChatHandler：回显消息并报告可操作页面数。
type echoHandler struct{}

func (e *echoHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	ch := make(chan core.ChatEvent, 4)
	go func() {
		defer close(ch)
		reply := fmt.Sprintf("收到「%s」。当前有 %d 个页面可操作。", turn.Text, len(turn.Pages))
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: reply}:
		case <-ctx.Done():
			return
		}
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}

var _ = io.Discard
var _ = time.Second
