package dialect

import (
	"strings"
	"testing"
)

// TestForKind 断言两种方言都能取到，未知类型报错。
func TestForKind(t *testing.T) {
	for _, k := range []Kind{SQLite, Postgres} {
		d, err := ForKind(k)
		if err != nil {
			t.Fatalf("ForKind(%q): %v", k, err)
		}
		if d.Kind() != k {
			t.Fatalf("Kind = %q, want %q", d.Kind(), k)
		}
	}
	if _, err := ForKind("mysql"); err == nil {
		t.Fatal("ForKind should reject unknown kind")
	}
	// 错误信息里要给出可选项，否则排障时只能翻源码
	_, err := ForKind("mysql")
	if err != nil && !strings.Contains(err.Error(), "sqlite") {
		t.Fatalf("error should list valid kinds: %v", err)
	}
}

// TestParseKind 断言配置里的别名能被识别。
func TestParseKind(t *testing.T) {
	cases := map[string]Kind{
		"sqlite": SQLite, "SQLite3": SQLite, " sqlite ": SQLite,
		"postgres": Postgres, "postgresql": Postgres, "PG": Postgres, "pgsql": Postgres,
	}
	for raw, want := range cases {
		got, err := ParseKind(raw)
		if err != nil {
			t.Fatalf("ParseKind(%q): %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseKind(%q) = %q, want %q", raw, got, want)
		}
	}
	if _, err := ParseKind("oracle"); err == nil {
		t.Fatal("ParseKind should reject unknown")
	}
}

// TestDialectDifferences 断言两处方言在所有已知差异点上都不同。
//
// 这个测试的价值：如果有新差异点没被抽象，这里会暴露
// （只能靠新增断言发现，但至少已抽象的不会被悄悄改成一样）。
func TestDialectDifferences(t *testing.T) {
	sl, _ := ForKind(SQLite)
	pg, _ := ForKind(Postgres)

	if sl.DriverName() == pg.DriverName() {
		t.Fatal("driver names must differ")
	}
	if sl.Placeholder(1) == pg.Placeholder(1) {
		t.Fatal("placeholder style must differ (sqlite '?', pg '$1')")
	}
	if sl.BoolType() == pg.BoolType() {
		t.Fatal("bool representation must differ (sqlite has no BOOLEAN)")
	}
	if sl.TimestampType() == pg.TimestampType() {
		t.Fatal("timestamp type must differ")
	}
	if sl.AutoIncrement() == pg.AutoIncrement() {
		t.Fatal("auto increment clause must differ")
	}
	if sl.Now() == pg.Now() {
		t.Fatal("now() expression must differ")
	}
	if sl.SupportsConcurrentWrite() == pg.SupportsConcurrentWrite() {
		t.Fatal("SQLite is single-writer, PG is not")
	}
	if sl.MaxOpenConns() >= pg.MaxOpenConns() {
		t.Fatalf("sqlite conns (%d) should be fewer than pg (%d)",
			sl.MaxOpenConns(), pg.MaxOpenConns())
	}
}

// TestPlaceholderNumbering 断言 PG 占位符带序号（顺序错会静默绑定错参数）。
func TestPlaceholderNumbering(t *testing.T) {
	pg, _ := ForKind(Postgres)
	for i := 1; i <= 3; i++ {
		want := "$" + string(rune('0'+i))
		if got := pg.Placeholder(i); got != want {
			t.Fatalf("pg Placeholder(%d) = %q, want %q", i, got, want)
		}
	}
	sl, _ := ForKind(SQLite)
	// SQLite 的 ? 与序号无关
	if sl.Placeholder(1) != sl.Placeholder(9) {
		t.Fatal("sqlite placeholders must be position-independent")
	}
}

// TestUpsertClause 断言冲突子句生成了全部列。
func TestUpsertClause(t *testing.T) {
	for _, k := range []Kind{SQLite, Postgres} {
		d, _ := ForKind(k)
		got := d.UpsertClause([]string{"session_id", "scope"})
		want := " ON CONFLICT (session_id, scope)"
		if got != want {
			t.Fatalf("%s UpsertClause = %q, want %q", k, got, want)
		}
		if d.UpsertClause(nil) != "" {
			t.Fatalf("%s: empty cols must yield empty clause", k)
		}
	}
}

// TestSQLiteNowHasSubsecondPrecision 断言 SQLite 的 now 表达式是毫秒级。
//
// CURRENT_TIMESTAMP 只有秒级精度，同一秒内的事件排序会错乱 ——
// 审计与 run 记录都需要毫秒级。
func TestSQLiteNowHasSubsecondPrecision(t *testing.T) {
	sl, _ := ForKind(SQLite)
	if !strings.Contains(sl.Now(), "%f") {
		t.Fatalf("sqlite Now() = %q, want subsecond format specifier %%f", sl.Now())
	}
	if strings.Contains(sl.Now(), "CURRENT_TIMESTAMP") {
		t.Fatal("sqlite must not use CURRENT_TIMESTAMP (second precision)")
	}
}

// TestSameDDLShapeBothDialects 断言同一段建表代码在两种方言下都生成合法 SQL。
//
// 这是「异构适配」的核心验证：迁移代码只写一份，靠方言切换类型名。
// 本机没有 PG，因此只验证**生成的 SQL 文本**是否符合预期 ——
// 真正的执行验证在 CI（有 PG 的环境）或部署时进行。
func TestSameDDLShapeBothDialects(t *testing.T) {
	build := func(d Dialect) string {
		return "CREATE TABLE IF NOT EXISTS sessions (" +
			"id " + d.AutoIncrement() + " PRIMARY KEY, " +
			"session_id VARCHAR(64) NOT NULL, " +
			"revoked " + d.BoolType() + " NOT NULL DEFAULT " + boolDefault(d) + ", " +
			"last_seen " + d.TimestampType() + " NOT NULL DEFAULT " + d.Now() +
			")"
	}

	sl, _ := ForKind(SQLite)
	pg, _ := ForKind(Postgres)

	sqliteDDL := build(sl)
	pgDDL := build(pg)

	// SQLite：自增主键必须是 INTEGER（否则 autoincrement 不生效），
	// 布尔用 INTEGER，时间用 TEXT
	for _, want := range []string{"id INTEGER PRIMARY KEY", "revoked INTEGER", "last_seen TEXT", "%f"} {
		if !strings.Contains(sqliteDDL, want) {
			t.Errorf("sqlite DDL missing %q:\n%s", want, sqliteDDL)
		}
	}
	// PG：IDENTITY 主键、真正的 BOOLEAN / TIMESTAMPTZ、now()
	for _, want := range []string{"BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY", "revoked BOOLEAN", "last_seen TIMESTAMPTZ", "now()"} {
		if !strings.Contains(pgDDL, want) {
			t.Errorf("pg DDL missing %q:\n%s", want, pgDDL)
		}
	}
	// 关键：两段 SQL 不能相同（说明方言真的起作用了）
	if sqliteDDL == pgDDL {
		t.Fatal("both dialects produced identical DDL — dialect is not effective")
	}
}

// boolDefault 返回该方言下布尔「假」的字面量。
func boolDefault(d Dialect) string {
	if d.Kind() == Postgres {
		return "false"
	}
	return "0"
}

// TestJSONTypeDiffers 断言 JSON 列类型在两种方言下不同。
//
// 审计 payload 存 JSON：SQLite 只能 TEXT（无原生类型），PG 用 JSONB
// 以获得索引与运算符能力。若有人把这里改成一致，PG 会丢掉 JSONB 的优势。
func TestJSONTypeDiffers(t *testing.T) {
	sl, _ := ForKind(SQLite)
	pg, _ := ForKind(Postgres)

	if sl.JSONType() != "TEXT" {
		t.Fatalf("sqlite JSONType = %q, want TEXT", sl.JSONType())
	}
	if pg.JSONType() != "JSONB" {
		t.Fatalf("pg JSONType = %q, want JSONB", pg.JSONType())
	}
	if sl.JSONType() == pg.JSONType() {
		t.Fatal("JSON type must differ across dialects")
	}
}
