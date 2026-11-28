package runmanager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// orphanRecord 是 run 启动时写进工作目录的文件，供 sidecar 崩溃后自检。
//
// 为什么需要：sidecar 若被 SIGKILL（或 OOM / 断电），shutdown 逻辑不会执行，
// 由它拉起的 agent 进程成为孤儿继续运行（白烧 token），工作目录也不会释放。
// 下次启动时读到这个文件就能判断「上次是异常退出」并清理。
//
// 文件名固定为 run.json，放在 run 的工作目录里。
const orphanFileName = "run.json"

// orphanRecord 的磁盘格式。
type orphanFile struct {
	RunID     string `json:"run_id"`
	SessionID string `json:"session_id"`
	Engine    string `json:"engine"`
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

// writeOrphanRecord 在进程启动后记录 PID。
//
// 失败不致命：仅影响崩溃自检，不影响正常回合。
func writeOrphanRecord(workDir, runID, sessionID, engine string, pid int) error {
	if workDir == "" {
		return nil
	}
	rec := orphanFile{
		RunID:     runID,
		SessionID: sessionID,
		Engine:    engine,
		PID:       pid,
		StartedAt: time.Now().Format(time.RFC3339),
	}
	out, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workDir, orphanFileName), out, 0o600)
}

// clearOrphanRecord 在进程正常退出后删除记录。
func clearOrphanRecord(workDir string) {
	if workDir == "" {
		return
	}
	_ = os.Remove(filepath.Join(workDir, orphanFileName))
}

// readOrphanRecord 读取记录；不存在或损坏时返回 nil。
func readOrphanRecord(workDir string) *orphanFile {
	raw, err := os.ReadFile(filepath.Join(workDir, orphanFileName))
	if err != nil {
		return nil
	}
	var rec orphanFile
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil
	}
	if rec.PID <= 0 {
		return nil
	}
	return &rec
}

// Orphan 描述一个上次未正常退出的 run。
type Orphan struct {
	WorkDir   string
	RunID     string
	SessionID string
	Engine    string
	PID       int
	StartedAt time.Time
	// Alive 表示该 PID 当前仍存活（说明确实还在烧 token）。
	Alive bool
}

// ScanOrphans 扫描 WorkRoot 下所有遗留的 run 记录。
//
// alive 是 PID 存活探测函数（便于测试注入；生产用 os 的默认实现）。
func ScanOrphans(workRoot string, alive func(pid int) bool) []Orphan {
	entries, err := os.ReadDir(workRoot)
	if err != nil {
		return nil
	}

	var out []Orphan
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		workDir := filepath.Join(workRoot, e.Name())
		rec := readOrphanRecord(workDir)
		if rec == nil {
			continue
		}
		started, _ := time.Parse(time.RFC3339, rec.StartedAt)
		out = append(out, Orphan{
			WorkDir:   workDir,
			RunID:     rec.RunID,
			SessionID: rec.SessionID,
			Engine:    rec.Engine,
			PID:       rec.PID,
			StartedAt: started,
			Alive:     alive != nil && alive(rec.PID),
		})
	}
	return out
}

// OrphanPID 从文件名无关的记录里取 PID，供调用方杀进程用。
func (o Orphan) OrphanPID() int { return o.PID }

// parsePID 是辅助（测试用）。
func parsePID(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
