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
		send:         make(chan []byte, 64),
		fallbackSite: core.NormalizeOrigin(r.Host),
	}
	ctx := r.Context()

	// 写循环：串行化所有写入，并定期发送心跳。
	go h.writeLoop(ctx, ws, c)

	defer func() {
		h.hub.detachPage(c.clientID)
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
	for {
		var raw []byte
		select {
		case <-ctx.Done():
			return
		case payload, ok := <-c.send:
			if !ok {
				return
			}
			raw = payload
		case <-ticker.C:
			raw, _ = EncodeOutbound(Outbound{Type: MsgPing, Ts: time.Now().UnixMilli()})
		}
		wctx, cancel := context.WithTimeout(ctx, writeWait)
		err := ws.Write(wctx, websocket.MessageText, raw)
		cancel()
		if err != nil {
			return
		}
	}
}

// handle 处理一条上行消息。返回 false 表示连接应结束。
func (h *WSHandler) handle(ctx context.Context, c *conn, in *Inbound) bool {
	switch in.Type {
	case MsgPageHello:
		return h.handleHello(c, in)

	case MsgToolRegister:
		if c.pageID == "" {
			return true
		}
		h.hub.registerPageTools(c.pageID, in.Tools)
		return true

	case MsgToolUnregister:
		if c.pageID == "" {
			return true
		}
		h.hub.unregisterPageTools(c.pageID, in.Names)
		return true

	case MsgToolResult:
		h.hub.deliverResult(in.InvokeID, in.Result)
		h.hub.touchPage(c.pageID)
		return true

	case MsgSnapshotUpdate:
		return h.handleSnapshotUpdate(c, in)

	case MsgPing:
		out, _ := EncodeOutbound(Outbound{Type: MsgPing, Ts: in.Ts})
		_ = c.enqueue(out)
		return true

	case MsgConversationNew:
		if c.pageID == "" {
			return true
		}
		h.hub.newConversation(c.siteID, c.userID)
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
	c.sessionID = in.SessionID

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
	c.siteID = siteID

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
