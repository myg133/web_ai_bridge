package runmanager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mkSession 建一个会话目录并设置 mtime。
func mkSession(t *testing.T, root, name string, mtime time.Time) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent", "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return dir
}

func activeNone() map[string]bool { return map[string]bool{} }

// TestPruneSessionsRemovesExpired 断言超期目录被删除。
func TestPruneSessionsRemovesExpired(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := mkSession(t, root, "old", now.Add(-10*24*time.Hour))
	mkSession(t, root, "recent", now.Add(-1*time.Hour))

	res := PruneSessions(root, 7*24*time.Hour, now, activeNone)
	if res.Removed != 1 {
		t.Fatalf("removed = %d, want 1 (%+v)", res.Removed, res)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("expired dir should be removed")
	}
	if _, err := os.Stat(filepath.Join(root, "recent")); err != nil {
		t.Fatal("recent dir should be kept")
	}
}

// TestPruneSessionsKeepsActiveRuns 断言活动会话不被删。
//
// 这是最重要的一条：正在跑的回合不能把工作目录抽走。
func TestPruneSessionsKeepsActiveRuns(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	dir := mkSession(t, root, "busy", now.Add(-30*24*time.Hour))

	res := PruneSessions(root, 7*24*time.Hour, now, func() map[string]bool {
		return map[string]bool{"busy": true}
	})
	if res.Removed != 0 || res.SkippedActive != 1 {
		t.Fatalf("res = %+v, want 0 removed / 1 skipped", res)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("active dir must be kept")
	}
}

// TestPruneSessionsKeepsOrphanRecords 断言有孤儿记录的目录不被删。
//
// 孤儿记录说明上次异常退出，进程可能还在跑 —— 交给启动自检处理。
func TestPruneSessionsKeepsOrphanRecords(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	dir := mkSession(t, root, "orphaned", now.Add(-30*24*time.Hour))
	if err := writeOrphanRecord(dir, "run-9", "orphaned", "pi", 4321); err != nil {
		t.Fatal(err)
	}

	res := PruneSessions(root, 7*24*time.Hour, now, activeNone)
	if res.Removed != 0 || res.SkippedOrphan != 1 {
		t.Fatalf("res = %+v, want 0 removed / 1 skipped orphan", res)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dir with orphan record must be kept")
	}
}

// TestPruneSessionsDisabledWhenRetentionZero 断言 retention<=0 时不删任何东西。
func TestPruneSessionsDisabled(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	mkSession(t, root, "old", now.Add(-365*24*time.Hour))

	for _, r := range []time.Duration{0, -1} {
		res := PruneSessions(root, r, now, activeNone)
		if res.Removed != 0 {
			t.Fatalf("retention=%v should disable pruning, removed %d", r, res.Removed)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "old")); err != nil {
		t.Fatal("nothing should be removed when disabled")
	}
}

// TestPruneSessionsIgnoresFiles 断言顶层文件不被碰（只处理目录）。
func TestPruneSessionsIgnoresFiles(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	file := filepath.Join(root, "not-a-dir.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}

	PruneSessions(root, 7*24*time.Hour, now, activeNone)
	if _, err := os.Stat(file); err != nil {
		t.Fatal("regular files must not be removed")
	}
}

// TestPruneSessionsMissingRoot 断言 WorkRoot 不存在时不报错。
func TestPruneSessionsMissingRoot(t *testing.T) {
	res := PruneSessions("/nonexistent-xyz", time.Hour, time.Now(), activeNone)
	if res.Removed != 0 || res.Failed != 0 {
		t.Fatalf("res = %+v, want zero", res)
	}
}

// TestActiveSessionsReportsRunning 断言 ActiveSessions 正确报告。
func TestActiveSessionsReportsRunning(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 30 * time.Second, KillGrace: 100 * time.Millisecond})
	if _, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "live", EngineName: "fake", Prompt: "sleep", Registry: newRegistry(t, "fake"),
	}); err != nil {
		t.Fatal(err)
	}
	got := m.ActiveSessions()
	if !got["live"] {
		t.Fatalf("ActiveSessions = %v, want live", got)
	}
	m.KillAll(3 * time.Second)
}
