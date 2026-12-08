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
// 契约 §6（2026-12-08 修订）**强制** `<module>` 必须等于 appId：
//
//	> `<module>` 必须等于该应用的 `appId`。平台在应用注册时自动登记
//	> 这两条 `:config:*` 权限点，manifest 的 `permissions` 不需要重复声明；
//	> 若重复声明，前缀必须与 `appId` 一致，否则那条声明不会被任何判定使用
//	>（配置端点始终按 `<appId>:config:*` 判权）。
//
// 因此这里**不再提供前缀可配置项** —— 允许配置就允许配错，
// 而配错的后果是"权限点静默不生效"（早期版本确实踩过：
// 应用 aibridge-anchnet 却声明 aibridge:config:read，平台从未据此授权）。
func Permission(appID, resource, action string) string {
	return ResolveAppID(appID) + ":" + resource + ":" + action
}

// ConfigPermissionPrefix 返回该应用的配置权限点前缀（= appId）。
//
// 契约保证平台在应用注册时自动登记 `<appId>:config:read|write`，
// 因此这两个权限点一定存在，`admin.pages[].permission` 可安全引用。
func ConfigPermissionPrefix(appID string) string { return ResolveAppID(appID) }
