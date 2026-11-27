package server

// 本文件把 embed 形态（M4）的前端资源暴露为 HTTP 端点：
//
//	GET /embed.js         -> 宿主页面 <script src> 引用，注入浮层 + DOM 能力
//	GET /host-bridge.js   -> iframe 形态下宿主页面的桥接脚本
//	GET /widget           -> iframe 形态下的聊天页面（内含 embed.js 的 headless 装配）
//
// 资源内容通过 Config.Assets 注入（构建产物在 js/packages/embed/dist）。
// 若未注入，对应端点返回 404 并带明确提示，而不是空 200 —— 接入方能立刻
// 意识到「忘了构建 / 忘了配置」。

import (
	"net/http"
	"strings"
)

// Assets 是 embed 形态需要的前端构建产物。
//
// 由宿主在启动时从 js/packages/embed/dist 读取后注入。
// 这里不直接读磁盘，避免框架对构建目录布局产生硬依赖。
type Assets struct {
	// EmbedJS 是 embed.js 的内容（自包含 IIFE）。
	EmbedJS []byte
	// HostBridgeJS 是 host-bridge.js 的内容。
	HostBridgeJS []byte
}

// serveAssets 注册 embed 相关端点。未注入资源时不注册，由 404 兜底。
func (s *Server) serveAssets(mux *http.ServeMux) {
	if len(s.cfg.Assets.EmbedJS) == 0 && len(s.cfg.Assets.HostBridgeJS) == 0 {
		// 未注入：注册一个明确报错的处理器，避免接入方误以为端点存在。
		mux.HandleFunc("/embed.js", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "embed.js not configured on this server", http.StatusNotFound)
		})
		return
	}

	if len(s.cfg.Assets.EmbedJS) > 0 {
		mux.HandleFunc("/embed.js", func(w http.ResponseWriter, r *http.Request) {
			writeJavascript(w, s.cfg.Assets.EmbedJS)
		})
	}
	if len(s.cfg.Assets.HostBridgeJS) > 0 {
		mux.HandleFunc("/host-bridge.js", func(w http.ResponseWriter, r *http.Request) {
			writeJavascript(w, s.cfg.Assets.HostBridgeJS)
		})
	}
	mux.HandleFunc("/widget", func(w http.ResponseWriter, r *http.Request) {
		writeWidgetPage(w, r)
	})
}

func writeJavascript(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	// 允许跨域引用：embed.js 的本意就是被任意宿主站点加载。
	w.Header().Set("Access-Control-Allow-Origin", "*")
	// embed.js 会随框架发布更新。缓存会让用户拿到旧版本、
	// 表现为「新功能不生效」且极难排查（本地开发尤其明显）。
	// 因此要求每次回源校验；生产可在外层 CDN 加版本化 URL。
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	_, _ = w.Write(body)
}

// writeWidgetPage 输出 iframe 形态的聊天页面。
//
// 该页面运行在框架自己的 origin 下：内部用 embed.js（带 UI，因为整个页面
// 就是聊天窗）连 WS；宿主页面的 DOM 能力由宿主的 host-bridge.js 通过
// postMessage 提供 —— iframe 跨域拿不到宿主 DOM，这是浏览器的硬限制。
//
// 查询参数：
//
//	site   租户站点标识
//	origin 宿主页面的 origin（用于向 host-bridge 发起请求）
func writeWidgetPage(w http.ResponseWriter, r *http.Request) {
	site := r.URL.Query().Get("site")
	hostOrigin := r.URL.Query().Get("origin")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// 允许被宿主页面嵌入（iframe 形态的用途本身）。
	// 不使用 * 以免被任意站点嵌入并诱导用户输入。
	if hostOrigin != "" {
		w.Header().Set("Content-Security-Policy", "frame-ancestors "+hostOrigin)
	}
	_, _ = w.Write([]byte(renderWidgetHTML(site, hostOrigin)))
}

// renderWidgetHTML 生成 iframe 页面，把 site / origin 透传给前端脚本。
func renderWidgetHTML(site, hostOrigin string) string {
	attrs := `data-auto-mount="true"`
	if site != "" {
		attrs += ` data-site="` + htmlAttr(site) + `"`
	}
	// 不使用 fmt.Sprintf 以防注入：只允许安全字符（见 htmlAttr）。
	script := `<script src="/embed.js" ` + attrs
	if hostOrigin != "" {
		script += ` data-host-origin="` + htmlAttr(hostOrigin) + `"`
	}
	script += `></script>`
	return strings.Replace(widgetHTML, "<!--EMBED_SCRIPT-->", script, 1)
}

// htmlAttr 只保留属性值里的安全字符，防止反射型注入。
func htmlAttr(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.', r == '-', r == '_', r == ':', r == '/':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// widgetHTML 是 iframe 页面的最小骨架。
//
// 注意 top 级别的 frame 限制：只允许被嵌入（这是本页面的用途），
// 但仍需宿主在 CSP 中放行本 origin。
const widgetHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>AI 助手</title>
<style>
  html, body { margin: 0; height: 100%; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; }
  #root { height: 100%; }
</style>
</head>
<body>
<div id="root"></div>
<!--EMBED_SCRIPT-->
</body>
</html>
`
