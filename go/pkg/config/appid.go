package config

import "strings"

// legacyAppID 是未配置 AppID 时使用的默认值。
//
// 保留它是因为早期部署的 manifest 与配置键前缀都用这个值 ——
// 改了会让平台侧已有的应用失联（配置键前缀必须与 manifest 声明一致）。
const legacyAppID = "aibridge"

// ResolveAppID 把配置里的 AppID 归一化（空值回退到 legacyAppID）。
//
// 平台分配的 appId 可能是 UUID 形态（如 app-0e9cfb36-1211-409d-b945-...），
// 因此不能假设它是短名。
func ResolveAppID(raw string) string {
	if v := strings.TrimSpace(raw); v != "" {
		return v
	}
	return legacyAppID
}

// 配置键后缀。完整键名由 ConfigKey 拼出 —— 前缀含 appId。
const (
	SuffixMaxTrustLevel     = "maxTrustLevel"
	SuffixDefaultTrustLevel = "defaultTrustLevel"
	SuffixAllowedOrigins    = "allowedOrigins"
)

// ConfigKey 拼出完整的配置键：app.<appId>.<suffix>。
//
// 契约 §9.4 硬性要求配置键以 `app.<appId>.` 开头，否则 manifest
// 校验失败（CONFIG_KEY_NOT_REGISTERED）。平台分配的 appId 可能是
// UUID 形态，因此键名会较长 —— 这是契约要求，不能为了好看固定前缀。
func ConfigKey(appID, suffix string) string {
	return "app." + ResolveAppID(appID) + "." + suffix
}

// Permission 拼出权限点：<appId>:<resource>:<action>。
//
// 契约 §6 要求三段式，且 `module` 段必须是应用 id。平台内置了
// `<appId>:view` / `<appId>:config:read` / `<appId>:config:write`，
// 我方在 manifest 里显式声明，便于平台启动时对账。
func Permission(appID, resource, action string) string {
	return ResolveAppID(appID) + ":" + resource + ":" + action
}
