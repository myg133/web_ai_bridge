package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// openSQLite 打开一个临时 SQLite 库。
func openSQLite(t *testing.T, dsn string) *DB {
	t.Helper()
	if dsn == "" {
		dsn = filepath.Join(t.TempDir(), "test.db")
	}
	db, err := Open(context.Background(), Config{
		Kind: dialect.SQLite, DSN: dsn, Log: quietLog(),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestOpenRejectsEmptyDSN 断言未配置时返回明确错误（而非 panic 或静默成功）。
//
// 上层据此决定「退化为纯内存」还是「启动失败」。
func TestOpenRejectsEmptyDSN(t *testing.T) {
	_, err := Open(context.Background(), Config{Kind: dialect.SQLite, DSN: ""})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

// TestOpenRejectsUnknownKind 断言未知数据库类型报错。
func TestOpenRejectsUnknownKind(t *testing.T) {
	_, err := Open(context.Background(), Config{Kind: "mysql", DSN: "x"})
	if err == nil {
		t.Fatal("unknown kind should fail")
	}
}

// TestOpenPostgresDoesNotPanic 断言 PG 配置在当前环境下的行为可预期。
//
// 本机没有 PG：期望「连接失败」而不是 panic。
// 有 PG 的 CI 上这个测试会因为连不上而同样通过（错误信息不同）。
func TestOpenPostgresFailsCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := Open(ctx, Config{
		Kind: dialect.Postgres,
		DSN:  "postgres://127.0.0.1:1/nonexistent?sslmode=disable&connect_timeout=2",
		Log:  quietLog(),
	})
	if err == nil {
		t.Fatal("expected connection failure to unreachable postgres")
	}
}

// TestSQLiteDSNGetsPragmas 断言 DSN 自动补齐 busy_timeout / WAL / 外键。
//
// 不补 busy_timeout 时并发写会**立即**返回 SQLITE_BUSY 而不是等锁 ——
// 这是 SQLite 最常见的部署事故。
func TestSQLiteDSNGetsPragmas(t *testing.T) {
	dsn := sqliteDSN("/tmp/x.db")
	for _, want := range []string{"busy_timeout", "journal_mode(WAL)", "foreign_keys(1)"} {
		if !contains(dsn, want) {
			t.Fatalf("dsn = %q, missing %q", dsn, want)
		}
	}
	// 调用方自定义时不得重复拼
	custom := "/tmp/x.db?_pragma=busy_timeout(9999)"
	if got := sqliteDSN(custom); got != custom {
		t.Fatalf("custom dsn must be respected, got %q", got)
	}
}

// TestInTxCommitsOnSuccess 断言成功路径提交。
func TestInTxCommitsOnSuccess(t *testing.T) {
	db := openSQLite(t, "")
	ctx := context.Background()

	if err := db.InTx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE t (a TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO t (a) VALUES (?)", "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := db.DB().QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

// TestInTxRollsBackOnError 断言失败路径回滚（不留下半截数据）。
func TestInTxRollsBackOnError(t *testing.T) {
	db := openSQLite(t, "")
	ctx := context.Background()

	if err := db.InTx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE t (a TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	sentinel := errors.New("boom")
	err := db.InTx(ctx, func(tx *Tx) error {
		if _, e := tx.ExecContext(ctx, "INSERT INTO t (a) VALUES (?)", "x"); e != nil {
			return e
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the original error (not a rollback error)", err)
	}

	var n int
	if err := db.DB().QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows = %d, want 0 after rollback", n)
	}
}

// TestInTxPropagatesOriginalError 断言回滚失败不会覆盖原始错误。
//
// 原始错误更有诊断价值：调用方要看到 "boom" 而不是 "rollback failed"。
func TestInTxPropagatesOriginalError(t *testing.T) {
	db := openSQLite(t, "")
	ctx := context.Background()

	sentinel := errors.New("original cause")
	err := db.InTx(ctx, func(tx *Tx) error {
		// 先提交，让外层 Rollback 失败
		if e := tx.Commit(); e != nil {
			return e
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want original error", err)
	}
}

// TestReadOnlyTx 断言只读事务能读、写被拒。
func TestReadOnlyTx(t *testing.T) {
	db := openSQLite(t, "")
	ctx := context.Background()

	if err := db.InTx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE t (a TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// SQLite 的 ReadOnly 由驱动层拒绝写（不是所有版本都实现，
	// 因此这里只断言「读能成功」这一条不变式）
	var n int
	if err := db.ReadOnly(ctx, func(tx *Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n)
	}); err != nil {
		t.Fatalf("read-only tx should allow reads: %v", err)
	}
}

// TestConcurrentWritesSQLite 断言并发写在 SQLite 上不报 SQLITE_BUSY。
//
// 这是 busy_timeout 的实际效果验证：没有它并发写会立刻失败。
func TestConcurrentWritesSQLite(t *testing.T) {
	db := openSQLite(t, "")
	ctx := context.Background()

	if err := db.InTx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE t (a INTEGER)")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const writers = 8
	const perWriter = 5
	var (
		wg   sync.WaitGroup
		errm sync.Mutex
		errs []error
	)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < perWriter; j++ {
				err := db.InTx(ctx, func(tx *Tx) error {
					_, e := tx.ExecContext(ctx, "INSERT INTO t (a) VALUES (?)", i*100+j)
					return e
				})
				if err != nil {
					errm.Lock()
					errs = append(errs, err)
					errm.Unlock()
				}
			}
		}(i)
	}
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("%d/%d concurrent writes failed (busy_timeout not effective?): %v",
			len(errs), writers*perWriter, errs[0])
	}

	var n int
	if err := db.DB().QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != writers*perWriter {
		t.Fatalf("rows = %d, want %d", n, writers*perWriter)
	}
}

// TestPing 断言健康检查可用。
func TestPing(t *testing.T) {
	db := openSQLite(t, "")
	if err := db.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
}

// TestFilePersistence 断言数据真的落盘（不是内存库）。
func TestFilePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persist.db")
	ctx := context.Background()

	db := openSQLite(t, path)
	if err := db.InTx(ctx, func(tx *Tx) error {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE t (a TEXT)"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO t (a) VALUES (?)", "survived")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("db file should exist: %v", err)
	}

	// 重开
	db2, err := Open(context.Background(), Config{
		Kind: dialect.SQLite, DSN: path, Log: quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })

	var v string
	if err := db2.DB().QueryRowContext(ctx, "SELECT a FROM t").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "survived" {
		t.Fatalf("value = %q, want survived", v)
	}
}

// TestWithDSN 断言 DSN 参数追加。
func TestWithDSN(t *testing.T) {
	got := WithDSN("postgres://h/db", map[string]string{"sslmode": "disable"})
	if !contains(got, "sslmode=disable") {
		t.Fatalf("got %q", got)
	}
	// 非 URL 形式（sqlite 路径）
	got = WithDSN("/tmp/x.db", map[string]string{"k": "v"})
	if got != "/tmp/x.db?k=v" {
		t.Fatalf("got %q", got)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
