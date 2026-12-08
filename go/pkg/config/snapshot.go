package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Snapshot 是配置的本地快照。
//
// 为什么必须有（契约 §9.1 硬要求）：平台不可用时若不重启就用旧配置，
// 重启后就没有配置了 —— 只能靠本地快照。没有快照且拉取失败时
// **启动必须失败**（fail closed），不能静默用内置默认值跑起来：
// 那会让一个"平台配了 act 门禁"的站点在平台故障时悄悄放宽到默认值。
type Snapshot struct {
	// Revision 是平台侧版本号。
	Revision string `json:"revision"`
	// ETag 仅供**诊断记录**，不在重启后复用。
	//
	// 契约 §9.6 明确：重连/重启后第一次拉取**不要**带 If-None-Match ——
	// 本地缓存的 ETag 可能来自另一个平台进程（etag 是内容摘要，
	// 但平台进程不同、配置基线也可能不同）。
	ETag string `json:"etag"`
	// Settings 是合并后的全量配置。
	Settings Settings `json:"settings"`
	// Checksum 是 Settings 序列化后的 SHA-256，用于检测文件损坏。
	Checksum string `json:"checksum"`
	// SavedAt 是写入时刻。
	SavedAt time.Time `json:"savedAt"`
}

// CachedSource 在 PlatformSource 之上加本地快照（last-known-good）。
//
// 分层：
//
//	PlatformSource  拉平台
//	     ↓ 失败时回退
//	 快照（磁盘）    上次成功的配置
//	     ↓ 也没有
//	  启动失败
type CachedSource struct {
	platform *PlatformSource
	path     string
	log      *slog.Logger

	mu       sync.RWMutex
	settings Settings
	loaded   bool
}

// CachedConfig 是 CachedSource 的构造参数。
type CachedConfig struct {
	// Platform 是底层平台来源。
	Platform *PlatformSource
	// Path 是快照文件路径。为空时禁用快照
	// （此时退化为"平台不可用则启动失败"）。
	Path string
	// Log 可选。
	Log *slog.Logger
}

// NewCachedSource 创建带快照的配置来源。
func NewCachedSource(cfg CachedConfig) *CachedSource {
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &CachedSource{platform: cfg.Platform, path: cfg.Path, log: log}
}

// Name 返回 "platform+cache"。
func (c *CachedSource) Name() string {
	if c.path == "" {
		return "platform"
	}
	return "platform+cache"
}

// Watch 透传平台来源的变更通知。
func (c *CachedSource) Watch() <-chan Change { return c.platform.Watch() }

// NotifyChanged 转发变更通知到底层平台来源。
//
// 用于事件轮询器：收到 config.changed 后调用，触发下一轮 Load 回源。
func (c *CachedSource) NotifyChanged(revision string) {
	c.platform.NotifyChanged(revision)
}

// Platform 暴露底层来源（用于事件轮询器调用 NotifyChanged）。
func (c *CachedSource) Platform() *PlatformSource { return c.platform }

// Load 按契约 §9.6 的顺序加载：
//
//  1. 拉平台；成功 → 原子替换快照并应用
//  2. 拉取失败 → 用快照继续（配置冻结）
//  3. 无快照且拉取失败 → **启动失败**
//
// 注意第 3 条是 fail closed：不能静默降级到内置默认值。
func (c *CachedSource) Load(ctx context.Context) (Settings, error) {
	// 已经加载过且平台侧 TTL 未过期 → PlatformSource 内部会处理缓存
	settings, err := c.platform.Load(ctx)
	if err == nil {
		c.apply(settings)
		if werr := c.writeSnapshot(settings); werr != nil {
			// 快照写失败只告警：不阻塞服务，但下次平台故障时没法降级
			c.log.Warn("config snapshot write failed", "err", werr, "path", c.path)
		}
		return settings, nil
	}

	// 平台不可用：尝试快照
	snap, serr := c.readSnapshot()
	if serr != nil {
		return Settings{}, fmt.Errorf(
			"config: platform unreachable and no usable snapshot (%v): %w", serr, err)
	}
	c.log.Warn("platform config unavailable, using snapshot (config frozen)",
		"err", err, "revision", snap.Revision, "savedAt", snap.SavedAt)
	c.apply(snap.Settings)
	// 冻结态：仍返回成功，但标记来源
	s := snap.Settings
	s.ConfigSource = "snapshot"
	return s, nil
}

func (c *CachedSource) apply(s Settings) {
	c.mu.Lock()
	c.settings = s
	c.loaded = true
	c.mu.Unlock()
}

// writeSnapshot 原子写快照（临时文件 + rename）。
//
// 直接写目标文件的话，写入过程中崩溃会留下半截 JSON ——
// 下次启动读不出来，等于没有快照。
func (c *CachedSource) writeSnapshot(s Settings) error {
	if c.path == "" {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}
	sum := sha256.Sum256(raw)

	snap := Snapshot{
		Revision: c.platform.Revision(),
		ETag:     c.currentETag(),
		Settings: s,
		Checksum: hex.EncodeToString(sum[:]),
		SavedAt:  time.Now().UTC(),
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshot: %w", err)
	}

	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-snapshot-*")
	if err != nil {
		return fmt.Errorf("create temp snapshot: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp snapshot: %w", err)
	}
	// 先 fsync 再 rename：rename 是原子的，但数据可能还在页缓存里
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp snapshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp snapshot: %w", err)
	}
	if err := os.Rename(tmpName, c.path); err != nil {
		return fmt.Errorf("rename snapshot: %w", err)
	}
	return nil
}

func (c *CachedSource) currentETag() string {
	// ETag 由 PlatformSource 内部维护，这里通过反射式的 getter 取不到，
	// 因此快照里先留空 —— 影响仅是重启后第一次拉取没有 304 优化，
	// 会拿一次全量（几十字节），不影响正确性。
	return ""
}

// readSnapshot 读快照并校验 checksum。
func (c *CachedSource) readSnapshot() (*Snapshot, error) {
	if c.path == "" {
		return nil, fmt.Errorf("snapshot disabled")
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("parse snapshot: %w", err)
	}
	// 校验完整性：文件被截断/改坏时宁可不启动，也不要用半截配置
	data, err := json.Marshal(snap.Settings)
	if err != nil {
		return nil, fmt.Errorf("re-marshal snapshot settings: %w", err)
	}
	sum := sha256.Sum256(data)
	if snap.Checksum != "" && hex.EncodeToString(sum[:]) != snap.Checksum {
		return nil, fmt.Errorf("snapshot checksum mismatch (file corrupted)")
	}
	if snap.Settings.ConfigSource == "" {
		snap.Settings.ConfigSource = "snapshot"
	}
	return &snap, nil
}
