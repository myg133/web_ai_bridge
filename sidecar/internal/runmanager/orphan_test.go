package runmanager

import (
	"os"
	"path/filepath"
	"testing"
)

func writeRecord(t *testing.T, workRoot, session, runID string, pid int) string {
	t.Helper()
	dir := filepath.Join(workRoot, session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeOrphanRecord(dir, runID, session, "pi", pid); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestScanOrphansFindsLiveAndStale 断言能区分「还活着」与「已退出」。
func TestScanOrphansFindsLiveAndStale(t *testing.T) {
	root := t.TempDir()
	writeRecord(t, root, "sess-live", "run-1", 1001)
	writeRecord(t, root, "sess-dead", "run-2", 1002)
	// 无记录的目录应被忽略
	if err := os.MkdirAll(filepath.Join(root, "sess-none"), 0o700); err != nil {
		t.Fatal(err)
	}

	alive := func(pid int) bool { return pid == 1001 }
	got := ScanOrphans(root, alive)

	if len(got) != 2 {
		t.Fatalf("orphans = %d, want 2: %+v", len(got), got)
	}
	bySession := map[string]Orphan{}
	for _, o := range got {
		bySession[o.SessionID] = o
	}
	if !bySession["sess-live"].Alive {
		t.Fatal("sess-live should be Alive")
	}
	if bySession["sess-dead"].Alive {
		t.Fatal("sess-dead should not be Alive")
	}
	if bySession["sess-live"].RunID != "run-1" || bySession["sess-live"].PID != 1001 {
		t.Fatalf("bad record: %+v", bySession["sess-live"])
	}
}

// TestClearOrphanRecordRemovesFile 断言正常退出后记录被删除。
func TestClearOrphanRecordRemovesFile(t *testing.T) {
	root := t.TempDir()
	dir := writeRecord(t, root, "s1", "run-1", 1001)

	if got := ScanOrphans(root, nil); len(got) != 1 {
		t.Fatalf("want 1 orphan, got %d", len(got))
	}

	clearOrphanRecord(dir)
	if got := ScanOrphans(root, nil); len(got) != 0 {
		t.Fatalf("record should be cleared, got %d", len(got))
	}
}

// TestReadOrphanRecordToleratesCorruption 断言损坏文件不使启动失败。
func TestReadOrphanRecordToleratesCorruption(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "s1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, orphanFileName), []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ScanOrphans(root, func(int) bool { return true }); len(got) != 0 {
		t.Fatalf("corrupt record should be ignored, got %+v", got)
	}
}

// TestScanOrphansMissingRoot 断言 WorkRoot 不存在时不报错（首次启动）。
func TestScanOrphansMissingRoot(t *testing.T) {
	if got := ScanOrphans("/nonexistent-path-xyz", func(int) bool { return true }); got != nil {
		t.Fatalf("want nil on missing root, got %+v", got)
	}
}

// TestProcessAliveOnSelf 断言对自身 PID 判断为存活。
func TestProcessAliveOnSelf(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Fatal("self should be alive")
	}
}

// TestProcessAliveOnBogusPID 断言非法 PID 判断为不存活。
func TestProcessAliveOnBogusPID(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if processAlive(pid) {
			t.Fatalf("pid %d should not be alive", pid)
		}
	}
}
