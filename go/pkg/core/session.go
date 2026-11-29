package core

import (
	"strings"
	"sync"
	"time"
)

// PageInfo 描述一个浏览器页面。
type PageInfo struct {
	Route  string `json:"route,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// Message 是会话历史中的一条消息。
type Message struct {
	Role    string    `json:"role"` // user | assistant | system
	Content string    `json:"content"`
	At      time.Time `json:"at"`
}

// Binding 是一个页面注册的工具。
type Binding struct {
	Spec   *ToolSpec
	PageID string
}

// ConversationSession 是一次对话会话。跨页面、跨标签、跨浏览器共享。
// 会话历史由框架持有，是唯一权威。
type ConversationSession struct {
	ID     string
	SiteID string
	// TenantID 是会话所属租户。
	//
	// 为什么是会话维度而不是全局常量：一个 AI-Bridge 实例将来可能服务
	// 多个租户（平台下发租户，浏览器上下文携带）。现在只有一个值
	//（AIBRIDGE_TENANT_ID），但把它放在会话上，将来多租户时只需改
	// 「从哪取值」，不动任何数据路径。
	//
	// 空串表示「未启用租户」（不接平台的独立部署），行为与引入本字段前一致。
	TenantID    string
	UserID      string
	Credentials *Credentials
	History     []Message
	PageIDs     []string
	ActivePage  string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// AgentBinding 是该会话绑定的外部 agent 上下文（M6）。
	// 由框架持有，sidecar 无状态。
	AgentBinding *AgentBinding
	// TrustLevel 是该会话当前允许的信任度（来自站点配置，可由用户提升）。
	TrustLevel TrustLevel
}

// AppendHistory 追加一条历史消息并更新时间戳。
func (s *ConversationSession) AppendHistory(role, content string) {
	now := time.Now()
	s.History = append(s.History, Message{Role: role, Content: content, At: now})
	s.UpdatedAt = now
}

// HistorySnapshot 返回历史记录的浅拷贝，避免调用方修改内部切片。
func (s *ConversationSession) HistorySnapshot() []Message {
	out := make([]Message, len(s.History))
	copy(out, s.History)
	return out
}

// PageConnection 是一个物理浏览器页面的连接态。
type PageConnection struct {
	ID          string
	ClientID    string
	SessionID   string
	SiteID      string
	UserID      string
	Page        PageInfo
	ConnectedAt time.Time
	// Connected 表示该页面当前是否有活跃连接。
	// 页面记录在断线后保留（pageId 稳定），仅标记为 false。
	Connected    bool
	Capabilities []string
	Bindings     map[string]*Binding
}

// Registry 保存服务端工具与页面工具。
type Registry struct {
	mu     sync.RWMutex
	server map[string]*ToolSpec
	pages  map[string]map[string]*ToolSpec // pageID -> name -> spec
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{
		server: map[string]*ToolSpec{},
		pages:  map[string]map[string]*ToolSpec{},
	}
}

// RegisterServerTool 注册一个服务端工具。重复注册同名工具会报错。
func (r *Registry) RegisterServerTool(spec *ToolSpec) error {
	if spec == nil || spec.Name == "" {
		return ErrInvalidToolSpec
	}
	if spec.Scope != ScopeServer {
		spec.Scope = ScopeServer
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.server[spec.Name]; exists {
		return ErrDuplicateTool
	}
	r.server[spec.Name] = spec.Clone()
	return nil
}

// RegisterPageTool 在页面上注册（或覆盖）一个工具。
func (r *Registry) RegisterPageTool(pageID string, spec *ToolSpec) error {
	if spec == nil || spec.Name == "" || pageID == "" {
		return ErrInvalidToolSpec
	}
	spec.Scope = ScopePage
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pages[pageID]; !ok {
		r.pages[pageID] = map[string]*ToolSpec{}
	}
	r.pages[pageID][spec.Name] = spec.Clone()
	return nil
}

// UnregisterPageTool 从页面上移除若干工具，返回实际移除的名字。
func (r *Registry) UnregisterPageTool(pageID string, names []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	pageTools, ok := r.pages[pageID]
	if !ok {
		return nil
	}
	var removed []string
	for _, n := range names {
		if _, exists := pageTools[n]; exists {
			delete(pageTools, n)
			removed = append(removed, n)
		}
	}
	return removed
}

// RemovePage 移除页面的全部工具。
func (r *Registry) RemovePage(pageID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pages, pageID)
}

// ServerTools 返回全部服务端工具，按名字排序。
func (r *Registry) ServerTools() []*ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*ToolSpec, 0, len(r.server))
	for _, s := range r.server {
		out = append(out, s)
	}
	sortByName(out)
	return out
}

// PageTools 返回某页面注册的工具，按名字排序。
func (r *Registry) PageTools(pageID string) []*ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pageTools, ok := r.pages[pageID]
	if !ok {
		return nil
	}
	out := make([]*ToolSpec, 0, len(pageTools))
	for _, s := range pageTools {
		out = append(out, s)
	}
	sortByName(out)
	return out
}

// HasServerTool 判断是否存在同名服务端工具。
func (r *Registry) HasServerTool(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.server[name]
	return ok
}

func sortByName(specs []*ToolSpec) {
	for i := 1; i < len(specs); i++ {
		for j := i; j > 0 && specs[j].Name < specs[j-1].Name; j-- {
			specs[j], specs[j-1] = specs[j-1], specs[j]
		}
	}
}

// RemoveServerToolsWithPrefix 移除某个前缀下的全部服务端工具，返回被移除的名字。
//
// 用于上游 MCP 重同步：上游删掉的工具不能继续留在模型手里。
// 用前缀而非逐个名字，是因为「先删再拉」的过程中我们无从知道旧工具全名。
func (r *Registry) RemoveServerToolsWithPrefix(prefix string) []string {
	if prefix == "" {
		return nil
	}
	p := prefix + "."
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed []string
	for name := range r.server {
		if strings.HasPrefix(name, p) {
			delete(r.server, name)
			removed = append(removed, name)
		}
	}
	return removed
}
