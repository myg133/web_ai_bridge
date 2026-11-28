package migrate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func openSQLite(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Config{
		Kind: dialect.SQLite,
		DSN:  filepath.Join(t.TempDir(), "m.db"),
		Log:  quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// createTable 是一个典型迁移：用 DDL 助手拼方言无关的建表语句。
func createTable(name string) func(context.Context, *store.Tx) error {
	return func(ctx context.Context, tx *store.Tx) error {
		g := NewDDL(tx)
		ddl := "CREATE TABLE " + name + " (" +
			"id " + g.AutoID() + ", " +
			"session_id TEXT NOT NULL, " +
			"active " + g.Bool() + " NOT NULL DEFAULT 0, " +
			"created_at " + g.Timestamp() + ", " +
			"enabled " + g.Bool() + " NOT NULL" +
			")"
		return Exec(ctx, tx, ddl)
	}
}

// TestUpAppliesAllMigrations 断言全部迁移被应用且版本被记录。
func TestUpAppliesAllMigrations(t *testing.T) {
	db := openSQLite(t)
	entries := []Migrate{
		{Version: 2, Name: "second", Up: createTable("t2")},
		{Version: 1, Name: "first", Up: createTable("t1")},
		{Version: 3, Name: "third", Up: createTable("t3")},
	}
	r, err := New(db, quietLog(), entries)
	if err != nil {
		t.Fatal(err)
	}

	n, err := r.Up(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("applied = %d, want 3", n)
	}

	applied, err := r.Applied(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 必须按版本升序（乱序注册也要有序执行）
	want := []int64{1, 2, 3}
	if len(applied) != len(want) {
		t.Fatalf("applied = %v, want %v", applied, want)
	}
	for i := range want {
		if applied[i] != want[i] {
			t.Fatalf("applied = %v, want %v (must be ordered)", applied, want)
		}
	}
}

// TestUpIsIdempotent 断言重跑不重复执行。
func TestUpIsIdempotent(t *testing.T) {
	db := openSQLite(t)
	r, err := New(db, quietLog(), []Migrate{
		{Version: 1, Name: "first", Up: createTable("t1")},
	})
	if err != nil {
		t.Fatal(err)
	}

	if n, err := r.Up(context.Background()); err != nil || n != 1 {
		t.Fatalf("first run: n=%d err=%v", n, err)
	}
	// 第二次：不应再执行（否则 CREATE TABLE 会撞车）
	if n, err := r.Up(context.Background()); err != nil || n != 0 {
		t.Fatalf("second run: n=%d err=%v, want 0 (already applied)", n, err)
	}
}

// TestFailedMigrationDoesNotRecordVersion 断言失败不留下已应用记录。
//
// 这保证「修好迁移后重跑」只跑失败的那个，不会跳过它。
func TestFailedMigrationDoesNotRecordVersion(t *testing.T) {
	db := openSQLite(t)
	boom := errors.New("migration failed")
	r, err := New(db, quietLog(), []Migrate{
		{Version: 1, Name: "good", Up: createTable("t1")},
		{Version: 2, Name: "bad", Up: func(context.Context, *store.Tx) error { return boom }},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := r.Up(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the migration's own error", err)
	}

	applied, err := r.Applied(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 版本 1 已提交，版本 2 未记录
	if len(applied) != 1 || applied[0] != 1 {
		t.Fatalf("applied = %v, want [1]", applied)
	}

	pending, err := r.Pending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0] != 2 {
		t.Fatalf("pending = %v, want [2]", pending)
	}
}

// TestFailedMigrationRollsBackItsOwnDDL 断言迁移内部的 DDL 被回滚。
//
// 不留半截 schema：一个迁移要么整段生效，要么完全不见。
func TestFailedMigrationRollsBackItsOwnDDL(t *testing.T) {
	db := openSQLite(t)
	ctx := context.Background()

	r, err := New(db, quietLog(), []Migrate{
		{Version: 1, Name: "half", Up: func(ctx context.Context, tx *store.Tx) error {
			if err := createTable("half_done")(ctx, tx); err != nil {
				return err
			}
			return errors.New("fail after DDL")
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Up(ctx); err == nil {
		t.Fatal("expected failure")
	}

	// 表不应存在
	var n int
	err = db.DB().QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='half_done'").Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("failed migration must roll back its DDL")
	}
}

// TestNewRejectsDuplicateVersion 断言重复版本号在构造时就报错。
func TestNewRejectsDuplicateVersion(t *testing.T) {
	db := openSQLite(t)
	_, err := New(db, quietLog(), []Migrate{
		{Version: 5, Name: "a", Up: createTable("a")},
		{Version: 5, Name: "b", Up: createTable("b")},
	})
	if !errors.Is(err, ErrDuplicateVersion) {
		t.Fatalf("err = %v, want ErrDuplicateVersion", err)
	}
}

// TestNewRejectsInvalidEntry 断言非法条目被拒。
func TestNewRejectsInvalidEntry(t *testing.T) {
	db := openSQLite(t)
	cases := map[string]Migrate{
		"zero version": {Version: 0, Name: "x", Up: createTable("x")},
		"nil Up":       {Version: 1, Name: "y"},
	}
	for name, m := range cases {
		if _, err := New(db, quietLog(), []Migrate{m}); err == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
}

// TestBindRewritesPlaceholders 断言 ? 被改写为方言形式。
//
// 这是 PG 能跑通的前提：迁移代码写 ?，PG 必须看到 $1/$2。
func TestBindRewritesPlaceholders(t *testing.T) {
	sl, _ := dialect.ForKind(dialect.SQLite)
	pg, _ := dialect.ForKind(dialect.Postgres)

	q := "INSERT INTO t (a, b, c) VALUES (?, ?, ?) WHERE x = ?"

	if got := Bind(q, sl); got != "INSERT INTO t (a, b, c) VALUES (?, ?, ?) WHERE x = ?" {
		t.Fatalf("sqlite bind = %q", got)
	}
	want := "INSERT INTO t (a, b, c) VALUES ($1, $2, $3) WHERE x = $4"
	if got := Bind(q, pg); got != want {
		t.Fatalf("pg bind = %q, want %q", got, want)
	}
}

// TestBindHandlesTrickyInput 断言改写不会破坏边界情况。
func TestBindHandlesTrickyInput(t *testing.T) {
	pg, _ := dialect.ForKind(dialect.Postgres)

	// 无占位符：原样返回
	if got := Bind("SELECT 1", pg); got != "SELECT 1" {
		t.Errorf("no placeholders: got %q, want unchanged", got)
	}
	// 单个与相邻
	if got := Bind("SELECT ?", pg); got != "SELECT $1" {
		t.Errorf("single: got %q", got)
	}
	if got := Bind("SELECT ??", pg); got != "SELECT $1$2" {
		t.Errorf("adjacent: got %q", got)
	}
	// 多个
	if got := Bind("?,?,?,?,?", pg); got != "$1,$2,$3,$4,$5" {
		t.Errorf("many: got %q", got)
	}
	// 已知限制：无法区分 SQL 字符串字面量里的 ? 与占位符。
	// 迁移代码须避免在字面量里用 ?（用绑定参数代替）。
	// 这里断言该限制仍存在，避免将来有人误以为已支持。
	if got := Bind("SELECT 'a?b'", pg); got == "SELECT 'a?b'" {
		t.Error("known limitation changed: literal '?' is now preserved — " +
			"if this was fixed, update the limitation note")
	}
}

// TestDDLHelperUsesDialectTypes 断言 DDL 助手生成方言类型。
func TestDDLHelperUsesDialectTypes(t *testing.T) {
	db := openSQLite(t)
	ctx := context.Background()

	var (
		gotAuto, gotBool, gotTs, gotNow string
	)
	err := db.InTx(ctx, func(tx *store.Tx) error {
		g := NewDDL(tx)
		gotAuto, gotBool, gotTs, gotNow = g.AutoID(), g.Bool(), g.Timestamp(), g.Now()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if gotBool != "INTEGER" {
		t.Fatalf("sqlite Bool = %q, want INTEGER", gotBool)
	}
	if gotTs != "TEXT" {
		t.Fatalf("sqlite Timestamp = %q, want TEXT", gotTs)
	}
	if gotAuto != "INTEGER PRIMARY KEY" {
		t.Fatalf("sqlite AutoID = %q", gotAuto)
	}
	if gotNow == "" {
		t.Fatal("Now() must not be empty")
	}
}
