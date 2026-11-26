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
}

// NewWSHandler 创建 WS 处理器。
func NewWSHandler(log *slog.Logger, hub *Hub) *WSHandler {
	return &WSHandler{log: log, hub: hub}
}

const (
	writeWait  = 10 * time.Second
	pingPeriod = 25 * time.Second
)

// ServeHTTP 升级连接并进入消息循环。
func (h *WSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"},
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
			h.log.Debug("bad inbound message", "err", err)
			continue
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
		h.log.Debug("unhandled inbound type", "type", in.Type)
		return true
	}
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
	siteID := core.NormalizeOrigin(origin)
	if siteID == "" {
		siteID = c.fallbackSite
	}
	// 先写入 siteID 与请求的 sessionID（可能为空=新建），
	// attachPage 再补全 sessionID/pageID。
	c.bind(in.SessionID, "", siteID, "")

	userID := in.UserToken
	if userID == "" {
		userID = "anonymous"
	}

	pc := h.hub.attachPage(c, page, userID, in.Capabilities)

	// 登记凭证到会话（仅内存态）
	if in.UserToken != "" {
		h.hub.mu.Lock()
		if s, ok := h.hub.sessions[pc.SessionID]; ok {
			s.Credentials = &core.Credentials{Type: in.CredentialType, Value: in.UserToken}
		}
		h.hub.mu.Unlock()
	}

	h.hub.mu.Lock()
	h.hub.conns[c.clientID] = c
	h.hub.mu.Unlock()

	out, err := EncodeOutbound(Outbound{
		Type:      MsgPageReady,
		ClientID:  c.clientID,
		PageID:    pc.ID,
		SessionID: pc.SessionID,
		UserID:    userID,
	})
	if err != nil {
		return false
	}
	return c.enqueue(out) == nil
}
