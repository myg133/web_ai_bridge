package core

// Credentials 是宿主透传给框架的用户凭证。
// 框架不解析、不持久化、不记录日志，仅在会话内存态中持有并透传给工具执行侧。
type Credentials struct {
	Type    string            `json:"type"` // bearer | cookie | header
	Value   string            `json:"value,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}
