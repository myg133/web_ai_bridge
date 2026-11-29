package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// Hub 管理所有浏览器连接、会话与页面工具注册。
//
// Hub 同时实现 core.PageIndex（页面查询）、core.SessionStore（会话查询）
// 和 core.Transport（向页面下发工具调用）。
type Hub struct {
	log *slog.Logger

	mu       sync.RWMutex
	conns    map[string]*conn // clientID -> conn
	pages    map[string]*core.PageConnection
	sessions map[string]*core.ConversationSession
	active   map[string]string // sessionKey() -> sessionID
	// tenantID 是本实例的租户标识（空串 = 未启用租户）。
	tenantID string
	// pageSeq 是 pageId 的全局计数器。pageId 必须全局唯一（跨会话、跨用户），
	// 否则不同用户的首个页面都会叫 p1，在 h.pages 里互相覆盖。
	// 当前实现只使用 pageSeq[""] 一个 key。
	pageSeq map[string]int

	reg      *core.Registry
	exec     *core.Executor
	catalog  *core.Catalog
	notifier ToolSetNotifier

	// M2: 页面快照缓存
	snapshots *snapshotStore
	// M3: 对话中继与进行中的回合
	relay *ChatRelay
	turns *chatState

	// 可观测性
	metrics *Metrics
	auditor Auditor

	// 信任度策略
	defaultTrust core.TrustLevel
	maxTrust     core.TrustLevel
}

// ToolSetNotifier 在工具表变化时通知 MCP 连接推送 list_changed。
type ToolSetNotifier interface {
	NotifyToolSetChanged(sessionID string)
}

type conn struct {
	clientID string

	// metaMu 保护下面四个字段：它们会被 WS 读循环、conversation.new
	// 的广播路径、chat 回合 goroutine 同时访问。
	// 不锁会产生真实的数据竞争（-race 可复现）。
	metaMu    sync.RWMutex
	sessionID string
	pageID    string
	siteID    string
	userID    string
	// fallbackSite 是当页面未声明 origin 时使用的站点标识（取自请求 Host）。
	fallbackSite string
	ws           *websocket.Conn
	// sendMu 同时保护 send 的发送与关闭。
	//
	// 不能只用 atomic 标志 + close(chan)：检查标志与向 channel 发送之间
	// 存在 TOCTOU 窗口，close 插入其中就会 panic 并带倒进程（实测可达
	// 95/50000 次）。发送与关闭必须串行化在同一把锁下。
	sendMu sync.Mutex
	send   chan []byte
	closed bool
	// dropped 统计因队列满被丢弃的下行消息数（主要是 chat.delta）。
	// 终态消息走 terminal 通道，不会被计入。
	dropped uint64
	// terminal 是终态消息（chat.done / chat.error）的专用通道。
	//
	// chat.delta 是洪水流量，队列满时可丢弃；但 chat.done / chat.error
	// 一旦丢失，前端会永远等下去（只能靠 ping 超时才发现）。
	// 因此终态消息走独立缓冲，容量小但优先写。
	terminal    chan []byte
	onClose     map[int]func()
	nextWatchID int
	// onDrop 在消息因队列满被丢弃时调用（用于指标）。
	onDrop func()
}

// NewHub 创建 Hub。
//
// toolTimeout 是页面工具的默认执行超时；<=0 时使用 core.DefaultTimeout。
func NewHub(log *slog.Logger, reg *core.Registry, notifier ToolSetNotifier) *Hub {
	return NewHubWithTimeout(log, reg, notifier, core.DefaultTimeout)
}

// NewHubWithTimeout 创建 Hub 并指定页面工具的默认执行超时。
func NewHubWithTimeout(log *slog.Logger, reg *core.Registry, notifier ToolSetNotifier, toolTimeout time.Duration) *Hub {
	h := &Hub{
		log:       log,
		conns:     map[string]*conn{},
		pages:     map[string]*core.PageConnection{},
		sessions:  map[string]*core.ConversationSession{},
		active:    map[string]string{},
		pageSeq:   map[string]int{},
		reg:       reg,
		notifier:  notifier,
		snapshots: newSnapshotStore(),
		turns:     newChatState(),
		metrics:   &Metrics{},
		auditor:   noopAuditor{},
	}
	h.catalog = core.NewCatalog(reg, h)
	h.exec = core.NewExecutor(h.catalog, h, h, toolTimeout)
	return h
}

// SetTrustPolicy 设置信任度策略（启动期调用）。
//
// defaultLevel 用于新会话；maxLevel 是客户端可请求的最高值
// （0 表示不限制 = TrustAct）。
//
// 运行期修改请用 ApplyTrustPolicy —— 它会同时收敛已有会话。
func (h *Hub) SetTrustPolicy(defaultLevel, maxLevel core.TrustLevel) {
	_, _ = h.ApplyTrustPolicy(defaultLevel, maxLevel)
}

// TrustPolicyChange 描述一次策略变更的影响。
type TrustPolicyChange struct {
	// DefaultLevel 是新的新会话默认信任度。
	DefaultLevel core.TrustLevel
	// MaxLevel 是新的门禁上限。
	MaxLevel core.TrustLevel
	// Lowered 表示门禁被收紧（已有会话可能被降级）。
	Lowered bool
	// Clamped 是被降级（或即将降级）的会话数。
	Clamped int
	// Affected 是被影响的会话 id（用于通知前端）。
	Affected []string
}

// ApplyTrustPolicy 在运行期应用新的信任度策略，并收敛已有会话。
//
// # 为什么需要收敛已有会话
//
// 门禁收紧（例如 act → assist）时，已存在的会话可能持有比门禁更高的
// 信任度。若不收敛，用户在上一次授权下已经提升的权限会一直有效 ——
// 平台管理员把门禁调到 assist 却不生效，这是安全问题。
//
// # 为什么返回受影响列表
//
// 前端需要知道"你的权限被降了"。只改服务端状态的话，用户看到的按钮
// 仍然是 act 档，点下去会失败，且不明白原因。
//
// # 为什么不主动广播
//
// 广播需要 WS 连接列表，而 Hub 里的连接可能正在并发写。本方法只返回
// 受影响集合，由调用方（WSHandler）负责推送 —— 保持 Hub 不依赖 IO。
func (h *Hub) ApplyTrustPolicy(defaultLevel, maxLevel core.TrustLevel) (TrustPolicyChange, error) {
	if defaultLevel == 0 {
		defaultLevel = core.TrustAssist
	}
	if maxLevel == 0 {
		maxLevel = core.TrustAct
	}
	newDefault := defaultLevel.Clamp()
	newMax := maxLevel.Clamp()

	// 先算影响面，再改状态 —— 避免"改了一半"的中间状态被读到
	h.mu.Lock()
	change := TrustPolicyChange{DefaultLevel: newDefault, MaxLevel: newMax}
	change.Lowered = newMax < h.maxTrust

	for id, sess := range h.sessions {
		if sess.TrustLevel > newMax {
			change.Clamped++
			change.Affected = append(change.Affected, id)
		}
	}

	h.defaultTrust = newDefault
	h.maxTrust = newMax
	// 收敛会话信任度
	for _, id := range change.Affected {
		if sess, ok := h.sessions[id]; ok {
			sess.TrustLevel = newMax
			sess.UpdatedAt = time.Now()
		}
	}
	h.mu.Unlock()

	return change, nil
}

// clampTrust 把请求的信任度收敛到 [1, maxTrust]。
//
// 加读锁：maxTrust / defaultTrust 可被 ApplyTrustPolicy 在运行期修改
// （平台配置热更新），无锁读会构成数据竞争。
func (h *Hub) clampTrust(requested core.TrustLevel) core.TrustLevel {
	h.mu.RLock()
	max, def := h.maxTrust, h.defaultTrust
	h.mu.RUnlock()

	if max == 0 {
		max = core.TrustAct
	}
	if requested == 0 {
		if def == 0 {
			def = core.TrustAssist
		}
		return def.Clamp()
	}
	level := requested.Clamp()
	if level > max {
		return max
	}
	return level
}

// trustCeiling 返回站点门禁允许的最高信任度。
func (h *Hub) trustCeiling() core.TrustLevel {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.maxTrust == 0 {
		return core.TrustAct
	}
	return h.maxTrust
}

// SetNotifier 注入工具表变化通知器（在 MCP 层创建后调用）。
func (h *Hub) SetNotifier(n ToolSetNotifier) {
	h.mu.Lock()
	h.notifier = n
	h.mu.Unlock()
}

// Executor 暴露执行器，供 MCP 层调用。
func (h *Hub) Executor() *core.Executor { return h.exec }

// Registry 暴露注册表。
func (h *Hub) Registry() *core.Registry { return h.reg }

// Catalog 暴露工具表渲染器。
func (h *Hub) Catalog() *core.Catalog { return h.catalog }

// Sessions 返回所有会话的快照（供测试与管理用）。
func (h *Hub) Sessions() map[string]*core.ConversationSession {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]*core.ConversationSession, len(h.sessions))
	for k, v := range h.sessions {
		out[k] = v
	}
	return out
}

// Session 实现 core.SessionStore。
func (h *Hub) Session(sessionID string) (*core.ConversationSession, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	return s, ok
}

// PagesOfSession 实现 core.PageIndex。
func (h *Hub) PagesOfSession(sessionID string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	if !ok {
		return nil
	}
	out := make([]string, len(s.PageIDs))
	copy(out, s.PageIDs)
	return out
}

// ActivePageOfSession 实现 core.PageIndex。
func (h *Hub) ActivePageOfSession(sessionID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	if !ok {
		return ""
	}
	return s.ActivePage
}

// LabelOfPage 实现 core.PageIndex。
func (h *Hub) LabelOfPage(pageID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	p, ok := h.pages[pageID]
	if !ok {
		return pageID
	}
	if p.Page.Title != "" {
		return p.Page.Title
	}
	if p.Page.Route != "" {
		return p.Page.Route
	}
	return pageID
}

// Send 实现 core.Transport。
// Send 把工具调用下发到目标页面。
//
// 路由必须**按 pageId 精确投递**，不能按 sessionId 广播：
// 同一会话可能开着多个页面（多个标签页），广播会让所有页面
// 同时执行同一个操作（例如两处都点了「提交订单」），造成不可预期的副作用。
func (h *Hub) Send(pageID string, req core.InvokeRequest) error {
	h.mu.RLock()
	clientID := ""
	if p, ok := h.pages[pageID]; ok {
		clientID = p.ClientID
	}
	c, ok := h.conns[clientID]
	h.mu.RUnlock()
	if !ok {
		return fmt.Errorf("page %s has no live connection", pageID)
	}

	out := Outbound{
		Type:        MsgToolInvoke,
		InvokeID:    req.InvokeID,
		PageID:      req.PageID,
		Name:        req.Name,
		Args:        req.Args,
		Credentials: credentialsToWire(req.Credentials),
		TimeoutMs:   req.TimeoutMs,
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		return err
	}
	return c.enqueue(raw)
}

// --- 会话管理 ---

// sessionKey 构造活动会话的索引键。
//
// 为什么带 tenantID：同一 siteId + userId 在不同租户下必须是不同会话。
// 不带租户前缀的话，A 租户的登录态会被 B 租户的请求复用 —— 串租户。
//
// tenantID 为空时退化为 "siteID|userID"，与引入租户概念前的行为完全一致
// （不接平台的独立部署不受影响）。
func (h *Hub) sessionKey(siteID, userID string) string {
	if h.tenantID == "" {
		return siteID + "|" + userID
	}
	return h.tenantID + "|" + siteID + "|" + userID
}

// SetTenantID 设置本实例的租户标识。
//
// 空串表示不启用租户（独立部署）。非空时会话键会带上租户前缀。
// 必须在任何页面接入之前调用（启动阶段）。
func (h *Hub) SetTenantID(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tenantID = id
}

// TenantID 返回本实例的租户标识。
func (h *Hub) TenantID() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.tenantID
}

// resolveSessionLocked 决定页面加入哪个会话：显式 sessionId 优先，否则该用户的活动会话，否则新建。
// 调用方必须已持有 h.mu。
func (h *Hub) resolveSessionLocked(siteID, userID, requested string) *core.ConversationSession {
	if requested != "" {
		if s, ok := h.sessions[requested]; ok {
			return s
		}
	}
	key := h.sessionKey(siteID, userID)
	if id, ok := h.active[key]; ok {
		if s, ok := h.sessions[id]; ok {
			return s
		}
	}
	now := time.Now()
	// 调用方必须已持有 h.mu（resolveSessionLocked）——
	// defaultTrust 可被 ApplyTrustPolicy 在运行期修改。
	d := h.defaultTrust
	if d == 0 {
		d = core.TrustAssist
	}
	s := &core.ConversationSession{
		ID:         core.NewID(),
		SiteID:     siteID,
		TenantID:   h.tenantID,
		UserID:     userID,
		CreatedAt:  now,
		UpdatedAt:  now,
		TrustLevel: d.Clamp(),
	}
	h.sessions[s.ID] = s
	h.active[key] = s.ID
	return s
}

// attachPage 把页面加入会话并分配 pageId。
//
// pageId 必须在全局唯一：h.pages 是全局表，若按会话从 p1 重新编号，
// 不同会话的首个页面会互相覆盖。因此这里使用全局序号
// （pageSeq 以空字符串作为全局计数器 key；结构体定义保持不变）。
func (h *Hub) attachPage(c *conn, page core.PageInfo, userID string, caps []string) *core.PageConnection {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, _, siteID, _ := c.meta()
	sess := h.resolveSessionLocked(siteID, userID, cSessionID(c))

	// pageId 按 clientId 复用：同一个标签页（clientId 由 sessionStorage 稳定）
	// 重连时应拿回原来的 pageId。
	//
	// 为什么必须稳定：agent 可能持有旧 pageId 的工具绑定；换新 id 会让
	// 旧绑定失效，且页面积累（p1/p2/p3…）导致 list_pages 越来越乱。
	pageID := ""
	for pid, existing := range h.pages {
		if existing.ClientID == c.clientID {
			pageID = pid
			// 若会话变了（用户在别的标签页新建了对话），把页面迁过去
			if existing.SessionID != sess.ID {
				if old, ok := h.sessions[existing.SessionID]; ok {
					old.PageIDs = removeString(old.PageIDs, pid)
				}
			}
			break
		}
	}
	if pageID == "" {
		seq := h.pageSeq[""] + 1
		h.pageSeq[""] = seq
		pageID = fmt.Sprintf("p%d", seq)
	}

	prev, existed := h.pages[pageID]
	pc := &core.PageConnection{
		ID:           pageID,
		ClientID:     c.clientID,
		SessionID:    sess.ID,
		SiteID:       siteID,
		UserID:       userID,
		Page:         page,
		ConnectedAt:  time.Now(),
		Connected:    true,
		Capabilities: caps,
		Bindings:     map[string]*core.Binding{},
	}
	h.pages[pageID] = pc

	if existed {
		// 复用：不重复加入 PageIDs
		h.log.Info("[PAGE] reused pageId", "page", pageID, "client", shortID(c.clientID),
			"session", shortID(sess.ID))
		_ = prev
	} else {
		sess.PageIDs = append(sess.PageIDs, pageID)
		h.log.Info("[PAGE] new page", "page", pageID, "client", shortID(c.clientID),
			"session", shortID(sess.ID), "total", len(sess.PageIDs))
	}
	sess.ActivePage = pageID
	c.bind(sess.ID, pageID, siteID, userID)
	h.metrics.PagesConnected.Add(1)
	return pc
}

// detachPage 移除一个连接的页面与其工具。
//
// 必须传 conn 指针而非 clientID：重连时新旧连接共用同一个 clientID，
// 若只按 clientID 查，旧连接的 defer 会把**新**连接一起摘掉
// （实测重连后 agent 再也调不到页面工具，而浏览器仍显示已连接）。
func (h *Hub) detachPage(c *conn) {
	h.mu.Lock()
	// 只有当注册表里仍是我这个连接时才摘除。
	if cur, ok := h.conns[c.clientID]; !ok || cur != c {
		h.mu.Unlock()
		return
	}
	sessionID, pageID, _, _ := c.meta()
	delete(h.conns, c.clientID)

	// 页面记录**保留**，只标记为离线。
	//
	// 为什么不像以前那样删除：页面是会话的一部分，断线只是暂时离线。
	// 保留 pageId 让同一标签页重连后拿回同一个 id（agent 持有的工具绑定
	// 继续有效），也让 list_pages 不会因为刷新而不断累积新页面。
	if pageID != "" {
		if pc, ok := h.pages[pageID]; ok {
			pc.Connected = false
			h.log.Info("[PAGE] offline", "page", pageID, "client", shortID(c.clientID))
		}
		// 只摘除该页面的工具绑定（离线期间工具不可执行）
		h.reg.RemovePage(pageID)
		h.snapshots.remove(pageID)
	}
	// 该用户已无任何页面时，清掉 active 映射，避免陈旧指针长期驻留。
	// 会话本身保留（历史可被恢复），但不再被「活动会话」引用。
	if _, _, siteID, userID := c.meta(); siteID != "" || userID != "" {
		key := h.sessionKey(siteID, userID)
		if sid, ok := h.active[key]; ok && !h.sessionHasPagesLocked(sid) {
			delete(h.active, key)
		}
	}
	h.mu.Unlock()

	if pageID != "" {
		h.reg.RemovePage(pageID)
		h.snapshots.remove(pageID)
		h.metrics.PagesDisconnected.Add(1)
		h.notify(sessionID)
	}
}

// ReapSessions 回收无页面、无历史的空会话，返回回收数量。
//
// 长跑服务里 conversation.new 会不断产生新会话；用户从不发消息就离开时，
// 这些会话既无页面也无历史，属于纯垃圾，应定期清理。
// 有历史的会话一律保留（宿主可能提供「恢复历史对话」入口）。
func (h *Hub) ReapSessions() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	reaped := 0
	for id, s := range h.sessions {
		if len(s.PageIDs) > 0 || len(s.History) > 0 {
			continue
		}
		delete(h.sessions, id)
		reaped++
	}
	// 顺手清掉指向已不存在会话的 active 映射
	for key, sid := range h.active {
		if _, ok := h.sessions[sid]; !ok {
			delete(h.active, key)
		}
	}
	return reaped
}

// SessionCount 返回当前会话数（用于监控与测试）。
func (h *Hub) SessionCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.sessions)
}

// ActiveCount 返回当前活动会话映射数（用于监控与测试）。
func (h *Hub) ActiveCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.active)
}

// sessionHasPagesLocked 判断会话是否还有在线页面。调用方必须持有 h.mu。
func (h *Hub) sessionHasPagesLocked(sessionID string) bool {
	s, ok := h.sessions[sessionID]
	if !ok {
		return false
	}
	return len(s.PageIDs) > 0
}

// registerPageTools 注册页面工具并通知 MCP 侧刷新。
func (h *Hub) registerPageTools(pageID string, specs []ToolSpecPayload) {
	registered := 0
	for _, sp := range specs {
		spec := &core.ToolSpec{
			Name:        sp.Name,
			Title:       sp.Title,
			Description: sp.Description,
			Scope:       core.ScopePage,
			InputSchema: sp.InputSchema,
		}
		if sp.Annotations != nil {
			spec.Annotations = &core.Annotations{
				ReadOnlyHint:    sp.Annotations.ReadOnlyHint,
				DestructiveHint: sp.Annotations.DestructiveHint,
				IdempotentHint:  sp.Annotations.IdempotentHint,
			}
		}
		// 信任度取 max(前端声明, 推断值)：前端可提高要求，不可降低。
		// 若完全信任前端声明，被篡改的前端能把提交按钮声明成 guide 而绕过限制。
		declared := core.TrustLevel(sp.MinTrust).Clamp()
		inferred := spec.EffectiveMinTrust() // 此时 MinTrust=0，纯推断
		if declared > inferred {
			spec.MinTrust = declared
		} else {
			spec.MinTrust = inferred
		}
		if err := h.reg.RegisterPageTool(pageID, spec); err != nil {
			h.log.Warn("register page tool failed", "tool", sp.Name, "err", err)
			continue
		}
		registered++
	}
	if registered > 0 {
		h.notify(h.sessionOfPage(pageID))
	}
}

// unregisterPageTools 移除页面工具。
func (h *Hub) unregisterPageTools(pageID string, names []string) {
	removed := h.reg.UnregisterPageTool(pageID, names)
	if len(removed) == 0 {
		return
	}
	h.notify(h.sessionOfPage(pageID))
}

func (h *Hub) sessionOfPage(pageID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if p, ok := h.pages[pageID]; ok {
		return p.SessionID
	}
	return ""
}

func (h *Hub) notify(sessionID string) {
	if sessionID == "" {
		return
	}
	h.mu.RLock()
	n := h.notifier
	h.mu.RUnlock()
	if n != nil {
		n.NotifyToolSetChanged(sessionID)
	}
}

// deliverResult 把浏览器回传的结果投递给执行器。
func (h *Hub) deliverResult(invokeID string, res *ToolResultWire) {
	if res == nil {
		h.exec.Deliver(invokeID, core.Fail(core.ErrToolError, "empty result", false))
		return
	}
	out := core.ToolResult{OK: res.OK}
	if res.Error != nil {
		out.Error = &core.ToolError{
			Code:      res.Error.Code,
			Message:   res.Error.Message,
			Retriable: res.Error.Retriable,
		}
	}
	if len(res.Data) > 0 {
		out.Data = json.RawMessage(res.Data)
	}
	if res.UI != nil {
		out.UI = &core.UIPayload{Kind: res.UI.Kind}
		if len(res.UI.Payload) > 0 {
			out.UI.Payload = json.RawMessage(res.UI.Payload)
		}
	}
	h.exec.Deliver(invokeID, out)
}

// touchPage 把页面标记为会话内活跃页。
func (h *Hub) touchPage(pageID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.pages[pageID]
	if !ok {
		return
	}
	if s, ok := h.sessions[p.SessionID]; ok {
		s.ActivePage = pageID
		s.UpdatedAt = time.Now()
	}
}

// --- 连接 ---

// cSessionID / cSiteID 是给持锁路径用的只读访问器。
func cSessionID(c *conn) string {
	sid, _, _, _ := c.meta()
	return sid
}

// meta 返回该连接绑定的会话/页面/站点/用户标识的快照。
func (c *conn) meta() (sessionID, pageID, siteID, userID string) {
	c.metaMu.RLock()
	defer c.metaMu.RUnlock()
	return c.sessionID, c.pageID, c.siteID, c.userID
}

// setSession 更新会话绑定（conversation.new 使用）。
func (c *conn) setSession(sessionID string) {
	c.metaMu.Lock()
	c.sessionID = sessionID
	c.metaMu.Unlock()
}

// bind 在 page.hello 时一次性写入页面绑定。
func (c *conn) bind(sessionID, pageID, siteID, userID string) {
	c.metaMu.Lock()
	c.sessionID = sessionID
	c.pageID = pageID
	c.siteID = siteID
	c.userID = userID
	c.metaMu.Unlock()
}

// enqueue 投递一帧下行消息。
//
// 对已关闭或队列已满的连接返回 error，而**不会 panic**。
// 回合与广播都可能比页面活得久，向已关闭的 channel 发送会直接带倒进程，
// 因此发送与关闭必须串行化在同一把锁下（见 sendMu 的注释）。
func (c *conn) enqueue(raw []byte) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.closed {
		return fmt.Errorf("connection %s already closed", c.clientID)
	}
	select {
	case c.send <- raw:
		return nil
	default:
		c.dropped++
		if c.onDrop != nil {
			c.onDrop()
		}
		return fmt.Errorf("send queue full for client %s", c.clientID)
	}
}

// Dropped 返回该连接累计丢弃的下行消息数（用于监控与告警）。
func (c *conn) Dropped() uint64 {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.dropped
}

// watchClose 在连接关闭时调用 fn，返回注销该回调的函数。
//
// 用于让对话回合随页面断开而取消，避免用户关掉页签后 Agent 继续运行。
// 返回的 stop 必须被调用（通常 defer），否则已结束回合的回调会堆积在连接上。
func (c *conn) watchClose(fn func()) (stop func()) {
	c.sendMu.Lock()
	if c.closed {
		c.sendMu.Unlock()
		fn()
		return func() {}
	}
	if c.onClose == nil {
		c.onClose = map[int]func(){}
	}
	id := c.nextWatchID
	c.nextWatchID++
	c.onClose[id] = fn
	c.sendMu.Unlock()

	return func() {
		c.sendMu.Lock()
		delete(c.onClose, id)
		c.sendMu.Unlock()
	}
}

// enqueueTerminal 投递一条终态消息（chat.done / chat.error）。
//
// 与 enqueue 不同，终态消息不参与 delta 的队列竞争：写循环会优先取出它。
// 若缓冲也满（极端情况），仍返回 error，但不会阻塞调用方。
func (c *conn) enqueueTerminal(raw []byte) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.closed {
		return fmt.Errorf("connection %s already closed", c.clientID)
	}
	select {
	case c.terminal <- raw:
		return nil
	default:
		return fmt.Errorf("terminal queue full for client %s", c.clientID)
	}
}

// close 关闭连接。幂等，可被多 goroutine 并发调用。
func (c *conn) close() {
	c.sendMu.Lock()
	if c.closed {
		c.sendMu.Unlock()
		return
	}
	c.closed = true
	close(c.send)
	// terminal 不关闭：写循环靠 closed 标志与 send 关闭退出，
	// 关闭 terminal 会让写循环的 select 命中已关闭通道而误判。
	callbacks := c.onClose
	c.onClose = nil
	ws := c.ws
	c.sendMu.Unlock()

	for _, fn := range callbacks {
		fn()
	}

	if ws != nil {
		_ = ws.Close(websocket.StatusNormalClosure, "bye")
	}
}

func removeString(list []string, v string) []string {
	out := list[:0]
	for _, s := range list {
		if s != v {
			out = append(out, s)
		}
	}
	return out
}

func credentialsToWire(c *core.Credentials) *CredentialsWire {
	if c == nil {
		return nil
	}
	return &CredentialsWire{Type: c.Type, Value: c.Value, Headers: c.Headers}
}

// --- M2: 快照 ---

// Metrics 返回运行期指标。
func (h *Hub) Metrics() *Metrics { return h.metrics }

// SetAuditor 注入审计器。
func (h *Hub) SetAuditor(a Auditor) {
	if a == nil {
		a = noopAuditor{}
	}
	h.mu.Lock()
	h.auditor = a
	h.mu.Unlock()
}

func (h *Hub) audit() Auditor {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.auditor
}

// Snapshot 返回某页面的最新快照。
func (h *Hub) Snapshot(pageID string) (*SnapshotWire, bool) {
	return h.snapshots.get(pageID)
}

// RequestSnapshot 要求某个页面重新上报快照。
//
// 页面侧收到 snapshot.request 后应重新扫描并发送 snapshot.update。
// 用于「模型需要最新页面状态但服务端缓存已过期」的场景。
func (h *Hub) RequestSnapshot(pageID, reason string) error {
	h.mu.RLock()
	clientID := ""
	if p, ok := h.pages[pageID]; ok {
		clientID = p.ClientID
	}
	c, ok := h.conns[clientID]
	h.mu.RUnlock()
	if !ok {
		return fmt.Errorf("page %s has no live connection", pageID)
	}
	raw, err := EncodeOutbound(Outbound{Type: MsgSnapshotRequest, Reason: reason})
	if err != nil {
		return err
	}
	return c.enqueue(raw)
}

// --- M3: 对话 ---

// SetChatRelay 注入对话中继。
func (h *Hub) SetChatRelay(r *ChatRelay) {
	h.mu.Lock()
	h.relay = r
	h.mu.Unlock()
}

// ChatRelay 返回已注入的对话中继（可能为 nil）。
func (h *Hub) ChatRelay() *ChatRelay {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.relay
}

// Turns 返回回合状态表。
func (h *Hub) Turns() *chatState { return h.turns }

// VisibleTools 返回某会话当前可见的工具表。
func (h *Hub) VisibleTools(sessionID string) []core.ToolSpec {
	sess, ok := h.Session(sessionID)
	if !ok {
		return nil
	}
	exposed := h.catalog.Expose(sess)
	out := make([]core.ToolSpec, 0, len(exposed))
	for _, et := range exposed {
		out = append(out, *et.Spec)
	}
	return out
}

// PageBriefs 返回会话内页面的摘要列表。
func (h *Hub) PageBriefs(sessionID string) []core.PageBrief {
	active := h.ActivePageOfSession(sessionID)
	var out []core.PageBrief
	for _, pid := range h.PagesOfSession(sessionID) {
		out = append(out, core.PageBrief{
			PageID: pid,
			Label:  h.LabelOfPage(pid),
			Route:  pageRoute(h, pid),
			Active: pid == active,
		})
	}
	return out
}

// appendTurn 把一轮问答写入会话历史。
//
// 未完成的回合（被取消）不写入历史：半截回复留在历史里会污染后续上下文。
func (h *Hub) appendTurn(sessionID, userText, assistantText string, completed bool, _ core.StopReason) {
	if !completed {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sess, ok := h.sessions[sessionID]
	if !ok {
		return
	}
	sess.AppendHistory("user", userText)
	if assistantText != "" {
		sess.AppendHistory("assistant", assistantText)
	}
}

// visibleToolNames 返回当前会话在信任度过滤后可见的工具名（用于诊断日志）。
func (h *Hub) visibleToolNames(sessionID string) []string {
	sess, ok := h.Session(sessionID)
	if !ok {
		return nil
	}
	exposed := h.catalog.Expose(sess)
	out := make([]string, 0, len(exposed))
	for _, et := range exposed {
		out = append(out, et.ToolName)
	}
	return out
}

// shortID 截断会话 id 便于日志阅读。
func shortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// BroadcastToSession 把一条下行消息发给会话内的所有连接。
//
// 用于 chat.delta / chat.done / trust.changed / tool.revoke 等**会话级**事件：
// 用户在任一标签页操作，其他标签页也应看到同步结果。
//
// 返回成功投递的连接数。
func (h *Hub) BroadcastToSession(sessionID string, out Outbound) int {
	if sessionID == "" {
		return 0
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		return 0
	}

	h.mu.RLock()
	var targets []*conn
	for _, c := range h.conns {
		if sid, _, _, _ := c.meta(); sid == sessionID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()

	delivered := 0
	for _, c := range targets {
		if err := c.enqueue(raw); err == nil {
			delivered++
		}
	}
	return delivered
}
