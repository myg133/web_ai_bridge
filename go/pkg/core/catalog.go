package core

import "fmt"

// PageIndex 提供页面相关查询，由 server 层的 SessionHub 实现。
type PageIndex interface {
	// PagesOfSession 返回会话内的页面 ID 列表，顺序稳定。
	PagesOfSession(sessionID string) []string
	// ActivePageOfSession 返回会话内最近活跃的页面 ID。
	ActivePageOfSession(sessionID string) string
	// LabelOfPage 返回页面的可读标签（标题或路由）。
	LabelOfPage(pageID string) string
}

// ExposedTool 是"暴露给模型"的一个工具，已完成消歧与描述增强。
type ExposedTool struct {
	Spec        *ToolSpec
	ToolName    string // 模型可见的工具名（消歧后）
	Description string // 模型可见的描述（已追加执行页面信息）
	Scope       Scope
	PageID      string // 服务端工具为空
	PageLabel   string
	Active      bool
	SiteID      string
	UserID      string
	Credentials *Credentials
}

// Catalog 把注册表渲染成暴露给模型的工具表。
type Catalog struct {
	reg   *Registry
	pages PageIndex
}

// NewCatalog 创建工具表渲染器。
func NewCatalog(reg *Registry, pages PageIndex) *Catalog {
	return &Catalog{reg: reg, pages: pages}
}

// Expose 渲染某个会话当前可见的工具表。
//
// 消歧规则（确定性）：
//   - 服务端工具保持原名；
//   - 页面工具按基础名分组；
//   - 组内仅一个且不与服务端工具重名 → 用基础名；
//   - 否则该组全部使用 "基础名@pageId"。
func (c *Catalog) Expose(sess *ConversationSession) []ExposedTool {
	if sess == nil {
		return nil
	}
	out := make([]ExposedTool, 0)

	serverNames := make(map[string]bool)
	for _, s := range c.reg.ServerTools() {
		serverNames[s.Name] = true
		// 信任度不足的服务端工具同样不暴露。
		//
		// 这里曾经漏过：页面工具有过滤，服务端工具没有 ——
		// 结果 guide 档的会话能看到并调用 act 级的后端写操作。
		// 服务端工具比页面工具更危险（可能直接改数据库），
		// 过滤绝不能只做在页面侧。
		if !sess.TrustLevel.Allows(s.EffectiveMinTrust()) {
			continue
		}
		out = append(out, ExposedTool{
			Spec:        s,
			ToolName:    s.Name,
			Description: s.Description,
			Scope:       ScopeServer,
			SiteID:      sess.SiteID,
			UserID:      sess.UserID,
			Credentials: sess.Credentials,
		})
	}

	type group struct {
		base  string
		tools []ExposedTool
	}
	var groups []*group
	index := map[string]*group{}

	activePageID := c.pages.ActivePageOfSession(sess.ID)
	for _, pid := range c.pages.PagesOfSession(sess.ID) {
		label := c.pages.LabelOfPage(pid)
		isActive := pid == activePageID
		for _, s := range c.reg.PageTools(pid) {
			et := ExposedTool{
				Spec:        s,
				ToolName:    s.Name,
				Description: s.Description,
				Scope:       ScopePage,
				PageID:      pid,
				PageLabel:   label,
				Active:      isActive,
				SiteID:      sess.SiteID,
				UserID:      sess.UserID,
				Credentials: sess.Credentials,
			}
			g, ok := index[s.Name]
			if !ok {
				g = &group{base: s.Name}
				index[s.Name] = g
				groups = append(groups, g)
			}
			g.tools = append(g.tools, et)
		}
	}

	for _, g := range groups {
		suffixAll := len(g.tools) > 1 || serverNames[g.base]
		for _, et := range g.tools {
			// 信任度不足的工具不暴露给模型。
			// 理由：让模型看到但调不了，它会反复重试并浪费回合；
			// 干脆不可见，模型就会改用当前允许的手段（如只做指引）。
			if !sess.TrustLevel.Allows(et.Spec.EffectiveMinTrust()) {
				continue
			}
			if suffixAll {
				et.ToolName = fmt.Sprintf("%s@%s", g.base, et.PageID)
			}
			pageRef := et.PageID
			if et.Active {
				pageRef += "，当前页面"
			}
			et.Description = fmt.Sprintf("%s【执行页面：%s (%s)】", et.Description, et.PageLabel, pageRef)
			out = append(out, et)
		}
	}
	return out
}
