package runmanager

import (
	"os"
	"path/filepath"
	"time"
)

// PruneResult 汇总一次目录清理的结果。
type PruneResult struct {
	// Removed 是已删除的会话目录数。
	Removed int
	// SkippedActive 因仍有活动 run 而跳过的数量。
	SkippedActive int
	// SkippedOrphan 因残留 run 记录（进程可能还活着）而跳过的数量。
	SkippedOrphan int
	// Failed 删除失败的数量（权限、占用等）。
	Failed int
}

// PruneSessions 删除超过保留期的会话工作目录。
//
// 安全原则（宁可漏删，不可错删）：
//  1. 只删**顶层会话目录**（WorkRoot/{sessionId}），绝不递归 WorkRoot 本身。
//  2. 有活动 run 的会话一律跳过 —— 正在跑的回合不能把目录抽走。
//  3. 目录里有 run.json（孤儿记录）也跳过 —— 说明上次异常退出，
//     进程可能仍在运行，交给启动自检去处理。
//  4. 以目录 mtime 判断年龄（而非文件内容时间）：
//     run 期间 agent 会在目录里写会话文件，mtime 自然更新。
//
// activeSessions 返回当前有活动 run 的会话 id 集合。
func PruneSessions(
	workRoot string,
	retention time.Duration,
	now time.Time,
	activeSessions func() map[string]bool,
) PruneResult {
	var res PruneResult
	if workRoot == "" || retention <= 0 {
		return res
	}

	entries, err := os.ReadDir(workRoot)
	if err != nil {
		return res
	}

	active := map[string]bool{}
	if activeSessions != nil {
		active = activeSessions()
	}

	cutoff := now.Add(-retention)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		session := e.Name()
		dir := filepath.Join(workRoot, session)

		if active[session] {
			res.SkippedActive++
			continue
		}

		// 孤儿记录：可能还有进程在跑，跳过
		if readOrphanRecord(dir) != nil {
			res.SkippedOrphan++
			continue
		}

		info, err := e.Info()
		if err != nil {
			res.Failed++
			continue
		}
		if info.ModTime().After(cutoff) {
			continue // 还在保留期内
		}

		if err := os.RemoveAll(dir); err != nil {
			res.Failed++
			continue
		}
		res.Removed++
	}
	return res
}
