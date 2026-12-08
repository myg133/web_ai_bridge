// Package manifest 生成并推送平台的 manifest（应用描述文件）。
//
// # 为什么用 Go 生成而不是手写 JSON
//
// manifest 的 contentHash 要求「规范化 JSON（键排序、无多余空白）的 SHA-256」。
// 手写 JSON 无法保证键顺序稳定，每次编辑都会改变 hash，导致平台认为
// 是"新版本"（同 version 不同 hash → 409 MANIFEST_VERSION_CONFLICT）。
//
// 用结构体 + json.Marshal 天然稳定；contentHash 也由代码算，不会漏更新。
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 能力常量（契约 §3.1）。
const (
	CapManifest        = "manifest"
	CapConfig          = "config"
	CapAdminUI         = "admin-ui"
	CapEvents          = "events"
	CapAuditManagement = "audit.management"
	CapAuditBusiness   = "audit.business"
	CapIdentity        = "identity"
	CapAuthorization   = "authorization"
	CapProxyHTTP       = "proxy.http"
	CapObservability   = "observability"
)

// Manifest 是应用描述文件。字段对齐 manifest.schema.json。
//
// 只声明**已实现**的能力。声明了却用不好，比不声明更糟
// （INTEGRATION-GUIDE 步骤 1）。
type Manifest struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Version      string       `json:"version"`
	Enabled      bool         `json:"enabled"`
	Capabilities []string     `json:"capabilities"`
	Permissions  []Permission `json:"permissions"`
	Menus        []Menu       `json:"menus"`
	Dependencies []string     `json:"dependencies"`
	Config       ConfigSpec   `json:"config"`
	Runtime      Runtime      `json:"runtime"`
	Admin        *Admin       `json:"admin,omitempty"`
	ErrorCodes   []ErrorCode  `json:"errorCodes,omitempty"`
}

// Permission 是一个权限点。
type Permission struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// Menu 是导航项。
type Menu struct {
	Label string `json:"label"`
	Icon  string `json:"icon,omitempty"`
	Route string `json:"route"`
	Perm  string `json:"perm,omitempty"`
}

// Runtime 描述运行时接入方式。
type Runtime struct {
	Kind          string  `json:"kind"`
	BaseURL       string  `json:"baseUrl,omitempty"`
	HealthPath    string  `json:"healthPath,omitempty"`
	ReadyPath     string  `json:"readyPath,omitempty"`
	Contract      string  `json:"contract"`
	Reachability  string  `json:"reachability"`
	EventDelivery string  `json:"eventDelivery,omitempty"`
	BusinessPath  string  `json:"businessPath,omitempty"`
	Routes        []Route `json:"routes"`
}

// Route 是网关路由声明。
type Route struct {
	Path       string   `json:"path"`
	Methods    []string `json:"methods"`
	Permission string   `json:"permission"`
}

// ErrorCode 是应用自定义错误码（必须在平台注册，否则不能出现在响应里）。
type ErrorCode struct {
	Code       string `json:"code"`
	HTTPStatus int    `json:"httpStatus"`
	MessageKey string `json:"messageKey"`
}

// ConfigSpec 是配置描述符表：key → descriptor。
type ConfigSpec map[string]Descriptor

// Descriptor 是一个配置键的定义（契约 §9.4）。
type Descriptor struct {
	Type           string   `json:"type"`
	Scopes         []string `json:"scopes"`
	UserEditable   bool     `json:"userEditable"`
	LabelKey       string   `json:"labelKey"`
	DescriptionKey string   `json:"descriptionKey,omitempty"`
	Default        any      `json:"default"`
	Options        []Option `json:"options,omitempty"`
	Group          string   `json:"group,omitempty"`
	Order          int      `json:"order,omitempty"`
	Advanced       bool     `json:"advanced,omitempty"`
}

// Option 是 enum 的一个取值。只存 i18n key，不存文案。
type Option struct {
	Value    string `json:"value"`
	LabelKey string `json:"labelKey"`
}

// Admin 是管理面描述（契约 §13）。
type Admin struct {
	Version string `json:"version"`
	Pages   []Page `json:"pages"`
}

// Page 是一个管理页。
type Page struct {
	ID         string    `json:"id"`
	Placement  string    `json:"placement"`
	Title      string    `json:"title"`
	Icon       string    `json:"icon,omitempty"`
	Permission string    `json:"permission,omitempty"`
	Sections   []Section `json:"sections"`
}

// Section 是页面里的一个区块。
type Section struct {
	Component string      `json:"component"`
	Title     string      `json:"title,omitempty"`
	Source    *DataSource `json:"source,omitempty"`
	Fields    []Field     `json:"fields,omitempty"`
}

// DataSource 是区块的数据来源。
type DataSource struct {
	Type  string `json:"type"`
	Scope string `json:"scope,omitempty"`
	URL   string `json:"url,omitempty"`
	List  string `json:"list,omitempty"`
}

// Field 是表单字段。
type Field struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required,omitempty"`
}

// ---- 校验 ----

// 平台侧的格式约束（取自 manifest.schema.json）。
var (
	appIDPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	versionPattern  = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	contractPattern = regexp.MustCompile(`^\d+\.\d+$`)
	permPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]*:[a-z][a-z0-9-]*:[a-z][a-z0-9-]*$`)
)

// Normalize 把 nil 切片替换为空切片。
//
// 为什么必须做：Go 把 nil slice 序列化成 `null`，而平台的反序列化
// 要求 sequence 类型 —— `null` 会返回 422
// （实测：`runtime.routes: invalid type: null, expected a sequence`）。
// 契约的 JSON Schema 没有把 routes 标为 required，平台实现更严格。
//
// 在 Publish 前调用，比在每个字段初始化处写 []T{} 更不易漏。
func (m *Manifest) Normalize() {
	if m.Capabilities == nil {
		m.Capabilities = []string{}
	}
	if m.Permissions == nil {
		m.Permissions = []Permission{}
	}
	if m.Menus == nil {
		m.Menus = []Menu{}
	}
	if m.Dependencies == nil {
		m.Dependencies = []string{}
	}
	if m.Runtime.Routes == nil {
		m.Runtime.Routes = []Route{}
	}
	if m.ErrorCodes == nil {
		m.ErrorCodes = []ErrorCode{}
	}
}

// Validate 做**本地可判定**的校验。
//
// 目的：在推送前拦住必然被平台拒绝的 manifest，避免占用
// 60/分钟的 manifest 配额，也避免"推上去才发现 issues 一堆"。
//
// 不重复平台的全部校验（比如 descriptor 的 JSON Schema 细节），
// 只做最容易写错、且平台会判 Error 的那几条（INTEGRATION-GUIDE 步骤 3）。
func (m *Manifest) Validate() []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if !appIDPattern.MatchString(m.ID) {
		add("id %q must match ^[a-z][a-z0-9-]*$ (no dots)", m.ID)
	}
	if m.Name == "" {
		add("name is required")
	}
	if !versionPattern.MatchString(m.Version) {
		add("version %q must be x.y.z", m.Version)
	}
	if !contractPattern.MatchString(m.Runtime.Contract) {
		add("runtime.contract %q must be x.y", m.Runtime.Contract)
	}

	// 能力：必须含 manifest + config；admin-ui / events 依赖 config
	caps := map[string]bool{}
	for _, c := range m.Capabilities {
		caps[c] = true
	}
	if !caps[CapManifest] || !caps[CapConfig] {
		add("capabilities must include %q and %q", CapManifest, CapConfig)
	}
	if (caps[CapAdminUI] || caps[CapEvents]) && !caps[CapConfig] {
		add("admin-ui / events require capability %q", CapConfig)
	}

	// 权限点必须是三段
	permSet := map[string]bool{}
	for _, p := range m.Permissions {
		if !permPattern.MatchString(p.Code) {
			add("permission %q must be module:resource:action", p.Code)
		}
		permSet[p.Code] = true
	}

	// 配置键必须有 app.<appId>. 前缀
	prefix := "app." + m.ID + "."
	for key, d := range m.Config {
		if !strings.HasPrefix(key, prefix) {
			add("config key %q must start with %q", key, prefix)
		}
		if d.Type == "enum" && len(d.Options) == 0 {
			add("config key %q is enum but has no options", key)
		}
		if len(d.Scopes) == 0 {
			add("config key %q has no scopes", key)
		}
	}

	// runtime
	if m.Runtime.Kind == "" {
		add("runtime.kind is required")
	}
	if m.Runtime.Kind == "remote" && m.Runtime.BaseURL == "" {
		add("runtime.kind=remote requires baseUrl")
	}
	for _, r := range m.Runtime.Routes {
		if !strings.HasPrefix(r.Path, "/api/") {
			add("runtime route %q must start with /api/", r.Path)
		}
		if !permSet[r.Permission] {
			add("runtime route %q references undeclared permission %q", r.Path, r.Permission)
		}
	}

	// admin：组件白名单、页面 id 唯一、proxy 路径已声明、profile 只引 userEditable
	if m.Admin != nil {
		seen := map[string]bool{}
		declaredRoutes := map[string]bool{}
		for _, r := range m.Runtime.Routes {
			declaredRoutes[r.Path] = true
		}
		for _, p := range m.Admin.Pages {
			if seen[p.ID] {
				add("admin page id %q is duplicated", p.ID)
			}
			seen[p.ID] = true
			if p.Permission != "" && !permSet[p.Permission] {
				add("admin page %q references undeclared permission %q", p.ID, p.Permission)
			}
			for _, s := range p.Sections {
				if !allowedComponents[s.Component] {
					add("admin page %q uses unknown component %q", p.ID, s.Component)
				}
				if s.Source != nil {
					if s.Source.Type == "proxy" || s.Source.Type == "action" {
						u := s.Source.List
						if u == "" {
							u = s.Source.URL
						}
						if !declaredRoutes[u] {
							add("admin page %q: data source %q not declared in runtime.routes", p.ID, u)
						}
					}
				}
				if p.Placement == "profile" {
					for _, f := range s.Fields {
						d, ok := m.Config[f.Key]
						if !ok {
							add("profile page %q references undeclared config key %q", p.ID, f.Key)
							continue
						}
						if !d.UserEditable {
							add("profile page %q references %q which is not userEditable", p.ID, f.Key)
						}
					}
				}
			}
		}
	}

	return errs
}

// allowedComponents 是 v1 的组件白名单（契约 §13.3）。
var allowedComponents = map[string]bool{
	"section": true,
	"tabs":    true,
	"form":    true,
	"table":   true,
	"stats":   true,
	"actions": true,
}

// ---- contentHash ----

// ContentHash 计算规范化 JSON 的 SHA-256（十六进制）。
//
// "规范化"= 键排序、无多余空白。JSON 对象的键顺序在 Go 里由
// encoding/json 保证按字母序输出，因此 Marshal 的结果天然规范。
//
// 为什么用 hash 做幂等键：平台对同 appId 下相同 hash 视为同一内容，
// 重复提交返回原版本；同 version 不同 hash 返回 409。
// 如果 hash 不稳定（键序抖动），每次推送都会被当成新内容。
func ContentHash(v any) (string, error) {
	// 先 Marshal 再 Unmarshal 回 any：这一步把结构体归一化，
	// 消除字段顺序与指针差异对 hash 的影响。
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("manifest: marshal: %w", err)
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return "", fmt.Errorf("manifest: normalize: %w", err)
	}
	// 显式确保对象键有序（json.Marshal 对 map 已排序，这里是双保险）
	final, err := marshalCanonical(normalized)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(final)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// marshalCanonical 序列化为键排序、无空白的 JSON。
func marshalCanonical(v any) ([]byte, error) {
	var buf strings.Builder
	if err := writeCanonical(&buf, v); err != nil {
		return nil, err
	}
	return []byte(buf.String()), nil
}

func writeCanonical(b *strings.Builder, v any) error {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			if err := writeCanonical(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, item); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	default:
		b2, err := json.Marshal(v)
		if err != nil {
			return err
		}
		b.Write(b2)
	}
	return nil
}
