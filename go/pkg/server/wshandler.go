package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// WSHandler 处理 /ws 端点。
type WSHandler struct {
	log *slog.Logger
	hub *Hub
	// allowedOrigins 是 WebSocket 握手的 Origin 白名单。
	// 为空表示不校验（开发默许）；生产必须显式配置，
	// 否则任意站点都能连上来并以自报的 Site/UserID 加入会话。
	allowedOrigins []string
}

// NewWSHandler 创建 WS 处理器（不校验 Origin）。
func NewWSHandler(log *slog.Logger, hub *Hub) *WSHandler {
	return &WSHandler{log: log, hub: hub}
}

// NewWSHandlerWithOrigins 创建校验 Origin 白名单的 WS 处理器。
//
// 这既是浏览器的跨站防护，也是多租户隔离的第一道闸：
// 没有它，任意站点都能声明别人的 site 并混入其会话。
func NewWSHandlerWithOrigins(log *slog.Logger, hub *Hub, allowedOrigins []string) *WSHandler {
	return &WSHandler{log: log, hub: hub, allowedOrigins: allowedOrigins}
}

const (
	writeWait  = 10 * time.Second
	pingPeriod = 25 * time.Second
)

// ServeHTTP 升级连接并进入消息循环。
func (h *WSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Origin 校验：
	//   - 未配置白名单 -> 不校验（开发模式，日志告警）
	//   - 已配置 -> 用 coder/websocket 的 OriginPatterns 做匹配
	patterns := []string{"*"}
	if len(h.allowedOrigins) > 0 {
		patterns = h.allowedOrigins
	} else {
		h.log.Warn("websocket accepting any Origin; set Config.AllowedOrigins in production")
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: patterns,
	})
	if err != nil {
		h.log.Debug("websocket accept failed", "err", err)
		return
	}
	c := &conn{
		ws:           ws,
		send:         make(chan []byte, 256),
		terminal:     make(chan []byte, 16),
		fallbackSite: core.NormalizeOrigin(r.Host),
		onDrop:       func() { h.hub.metrics.MessagesDropped.Add(1) },
	}
	ctx := r.Context()

	// 写循环：串行化所有写入，并定期发送心跳。
	go h.writeLoop(ctx, ws, c)

	defer func() {
		h.hub.detachPage(c)
		c.close()
	}()

	for {
		typ, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		in, err := DecodeInbound(raw)
		if err != nil {
			h.log.Warn("[WS] decode failed", "err", err, "raw", truncateStr(string(raw), 200))
			continue
		}
		// 记录收到的每一条消息类型（trust 问题排查关键：能确认消息是否到达）
		if in.Type != MsgPing {
			h.log.Info("[WS] recv", "type", in.Type, "client", shortID(c.clientID))
		}
		if !h.handle(ctx, c, in) {
			return
		}
	}
}

func (h *WSHandler) writeLoop(ctx context.Context, ws *websocket.Conn, c *conn) {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	write := func(raw []byte) bool {
		wctx, cancel := context.WithTimeout(ctx, writeWait)
		err := ws.Write(wctx, websocket.MessageText, raw)
		cancel()
		return err == nil
	}

	for {
		// 单次 select 同时监听三类来源。
		//
		// 不能写成「先非阻塞查 terminal、再阻塞等 send」的两段式：
		// 段二阻塞时 terminal 到达无人唤醒，终态消息会永远卡在队列里
		// （实测回合已结束但客户端收不到 chat.done）。
		//
		// 因此这里用一次 select，并在命中 terminal 时先排干已排队的 delta，
		// 保证「所有 delta → done」的顺序。
		select {
		case <-ctx.Done():
			return
		case payload := <-c.terminal:
			// 排干已排队的 delta，保持顺序
		drain:
			for {
				select {
				case d, ok := <-c.send:
					if !ok {
						return
					}
					if !write(d) {
						return
					}
				default:
					break drain
				}
			}
			if !write(payload) {
				return
			}
		case payload, ok := <-c.send:
			if !ok {
				return
			}
			if !write(payload) {
				return
			}
		case <-ticker.C:
			raw, _ := EncodeOutbound(Outbound{Type: MsgPing, Ts: time.Now().UnixMilli()})
			if !write(raw) {
				return
			}
		}
	}
}

// handle 处理一条上行消息。返回 false 表示连接应结束。
func (h *WSHandler) handle(ctx context.Context, c *conn, in *Inbound) bool {
	switch in.Type {
	case MsgPageHello:
		return h.handleHello(c, in)

	case MsgToolRegister:
		if _, pageID, _, _ := c.meta(); pageID != "" {
			names := make([]string, 0, len(in.Tools))
			for _, t := range in.Tools {
				names = append(names, t.Name)
			}
			h.log.Info("[TRUST] tool.register", "page", pageID, "tools", names)
			h.hub.registerPageTools(pageID, in.Tools)
		}
		return true

	case MsgToolUnregister:
		if _, pageID, _, _ := c.meta(); pageID != "" {
			h.hub.unregisterPageTools(pageID, in.Names)
		}
		return true

	case MsgToolResult:
		h.hub.deliverResult(in.InvokeID, in.Result)
		if _, pageID, _, _ := c.meta(); pageID != "" {
			h.hub.touchPage(pageID)
		}
		return true

	case MsgSnapshotUpdate:
		return h.handleSnapshotUpdate(c, in)

	case MsgPing:
		out, _ := EncodeOutbound(Outbound{Type: MsgPing, Ts: in.Ts})
		_ = c.enqueue(out)
		return true

	case MsgClientLog:
		h.log.Info("[CLIENT] "+in.LogMsg,
			"data", in.LogData, "client", shortID(c.clientID), "session", shortID(mustSession(c)))
		return true

	case MsgTrustSet:
		return h.handleTrustSet(c, in)

	case MsgConversationNew:
		_, pageID, siteID, userID := c.meta()
		if pageID == "" {
			return true
		}
		h.hub.newConversation(siteID, userID)
		return true

	case MsgChatMessage, MsgChatCancel:
		return h.handleChat(c, in)

	default:
		h.log.Warn("[TRUST] unhandled inbound type", "type", in.Type)
		return true
	}
}

// handleTrustSet 处理用户主动调整信任度（在门禁范围内）。
//
// 安全要点：客户端**只能降低或在其门禁内提高**，不能越过 MaxTrustLevel。
// clampTrust 已做收敛，这里只是把结果回传让前端同步 UI。
func (h *WSHandler) handleTrustSet(c *conn, in *Inbound) bool {
	sessionID, _, _, _ := c.meta()
	if sessionID == "" {
		return true
	}
	requested, err := core.ParseTrustJSON(in.TrustLevel)
	if err != nil {
		h.log.Warn("invalid trust level in trust.set", "value", string(in.TrustLevel), "err", err)
		return true
	}
	if requested == 0 {
		return true // 未指定：忽略
	}

	effective := h.hub.clampTrust(requested)
	h.log.Info("[TRUST] trust.set received",
		"session", shortID(sessionID),
		"requested", string(in.TrustLevel),
		"effective", effective.String(),
		"ceiling", h.hub.trustCeiling().String())

	h.hub.mu.Lock()
	sess, ok := h.hub.sessions[sessionID]
	if ok {
		sess.TrustLevel = effective
		sess.UpdatedAt = time.Now()
	}
	h.hub.mu.Unlock()
	if !ok {
		return true
	}

	// 信任度变了，工具表可见性也会变 —— 通知 MCP 侧刷新
	h.hub.notify(sessionID)

	h.log.Info("[TRUST] visible tools after change", "session", shortID(sessionID),
		"tools", h.hub.visibleToolNames(sessionID))

	out, err := EncodeOutbound(Outbound{
		Type:          MsgTrustChanged,
		SessionID:     sessionID,
		TrustLevel:    effective.String(),
		MaxTrustLevel: h.hub.trustCeiling().String(),
	})
	if err != nil {
		return true
	}
	_ = c.enqueueTerminal(out) // 状态通知走终态通道，避开 delta 洪峰
	return true
}

// mustSession 返回连接的会话 id（诊断日志用）。
func mustSession(c *conn) string {
	s, _, _, _ := c.meta()
	return s
}

// truncateStr 截断长字符串用于日志。
func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (h *WSHandler) handleHello(c *conn, in *Inbound) bool {
	if c.clientID == "" {
		c.clientID = in.ClientID
	}
	if c.clientID == "" {
		c.clientID = core.NewID()
	}
	origin := ""
	page := core.PageInfo{}
	if in.Page != nil {
		origin = in.Page.Origin
		page = core.PageInfo{
			Route:  in.Page.Route,
			Title:  in.Page.Title,
			URL:    in.Page.URL,
			Origin: in.Page.Origin,
		}
	}
	// Site 判定优先级：页面声明的 origin > 客户端 site 声明 > 请求 Host。
	// 注意：客户端声明不可信，仅在没有更强依据时使用。
	siteID := core.NormalizeOrigin(origin)
	if siteID == "" {
		siteID = core.NormalizeOrigin(in.Site)
	}
	if siteID == "" {
		siteID = c.fallbackSite
	}
	// 先写入 siteID 与请求的 sessionID（可能为空=新建），
	// attachPage 再补全 sessionID/pageID。
	c.bind(in.SessionID, "", siteID, "")

	// 身份与凭证严格分离：
	//   - userID 仅用于会话隔离，由宿主通过 data-user-id / AiBridge.connect({userId}) 声明；
	//   - token 是凭证，只进 session.Credentials，不外显到 page.ready / Turn.UserID。
	// 绝不能用 token 当 userID —— 那会把原始凭证回显给前端与 Agent 应用。
	userID := in.UserID
	if userID == "" {
		userID = "anonymous"
	}

	// 信任度：客户端可请求，但会被收敛到站点策略上限。
	// 未请求时用默认值。解析失败按未指定处理（不因脏数据拒绝连接）。
	requested, terr := core.ParseTrustJSON(in.TrustLevel)
	if terr != nil {
		h.log.Warn("invalid trust level in page.hello; using default",
			"value", string(in.TrustLevel), "err", terr)
		requested = 0
	}

	h.log.Info("[TRUST] page.hello",
		"client", in.ClientID,
		"requested", string(in.TrustLevel),
		"ceiling", h.hub.trustCeiling().String())

	pc := h.hub.attachPage(c, page, userID, in.Capabilities)

	// 把（收敛后的）信任度写入会话。
	// 客户端请求可能被门禁压低，因此这里读回实际值再下发。
	effectiveTrust := h.hub.clampTrust(requested)
	h.log.Info("[TRUST] page ready",
		"session", shortID(pc.SessionID),
		"page", pc.ID,
		"effective", effectiveTrust.String())
	h.hub.mu.Lock()
	if sess, ok := h.hub.sessions[pc.SessionID]; ok {
		sess.TrustLevel = effectiveTrust
	}
	h.hub.mu.Unlock()

	// 登记凭证到会话（仅内存态，不落库、不写日志）
	if in.UserToken != "" || len(in.CredentialHeaders) > 0 {
		h.hub.mu.Lock()
		if s, ok := h.hub.sessions[pc.SessionID]; ok {
			s.Credentials = &core.Credentials{
				Type:    in.CredentialType,
				Value:   in.UserToken,
				Headers: in.CredentialHeaders,
			}
		}
		h.hub.mu.Unlock()
	}

	h.hub.mu.Lock()
	h.hub.conns[c.clientID] = c
	h.hub.mu.Unlock()

	out, err := EncodeOutbound(Outbound{
		Type:          MsgPageReady,
		ClientID:      c.clientID,
		PageID:        pc.ID,
		SessionID:     pc.SessionID,
		UserID:        userID,
		TrustLevel:    effectiveTrust.String(),
		MaxTrustLevel: h.hub.trustCeiling().String(),
	})
	if err != nil {
		return false
	}
	return c.enqueue(out) == nil
}
