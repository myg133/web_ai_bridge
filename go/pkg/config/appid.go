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

// legacyPermissionPrefix 是权限点的 module 段默认值。
//
// 契约 §6 说"应用 id 作为 module 段"，但平台实际实现允许 module 段
// 与应用 id 不同（实测：app id 是 aibridge-anchnet，平台已有的
// 权限点是 aibridge:config:read）。既然平台侧已按短名建好权限点，
// 跟随现状是唯一不破坏对账的选择。
const legacyPermissionPrefix = "aibridge"

// ResolvePermissionPrefix 归一化权限点前缀（空值回退 legacy）。
func ResolvePermissionPrefix(raw string) string {
	if v := strings.TrimSpace(raw); v != "" {
		return v
	}
	return legacyPermissionPrefix
}

// Permission 拼出权限点：<prefix>:<resource>:<action>。
//
// prefix 通常等于应用 id，但可由 PLATFORM_PERMISSION_PREFIX 覆盖 ——
// 平台侧权限点的 module 段不强制等于 appId（实测确认）。
func Permission(prefix, resource, action string) string {
	return ResolvePermissionPrefix(prefix) + ":" + resource + ":" + action
}
