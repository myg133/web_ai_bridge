package core

import (
	"net/url"
	"strings"
)

// Site 是一个租户站点，以宿主页面的 host 为唯一标识。
// 它是工具命名空间与数据隔离边界。
type Site struct {
	ID       string // 归一化后的 host，如 "acme.com"
	Origin   string // 原始 origin
	TenantID string
}

// NormalizeOrigin 把任意来源的 origin/host 归一化为 Site ID。
// 接受 "https://acme.com/path"、"acme.com"、"https://ACME.com:8443" 等形式，
// 统一返回小写的 host（含非默认端口）。
func NormalizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Host)
	if host == "" {
		return ""
	}
	return host
}
