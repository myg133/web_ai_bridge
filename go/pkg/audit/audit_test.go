package audit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
	"github.com/aibridge/ai-bridge/go/pkg/store/migrate"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// setup 建一个跑过迁移的 SQLite 库。
func setup(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Config{
		Kind: dialect.SQLite,
		DSN:  filepath.Join(t.TempDir(), "audit.db"),
		Log:  quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	r, err := migrate.New(db, quietLog(), []migrate.Migrate{Migration()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

func sampleEvent() *Event {
	return &Event{
		EventID:    "evt-1",
		OccurredAt: time.Now().UTC(),
		Module:     "aibridge",
		TenantID:   "qingchuan",
		Actor:      Actor{Type: "user", UserID: "u1"},
		TraceID:    "AIBTESTTRACE0001",
		Action:     "run.kill",
		Resource:   Resource{Type: "run", ID: "run-1"},
		Result:     ResultSuccess,
	}
}

// ---- 事件校验 ----

// TestValidateRejectsMissingFields 断言必填项缺失被本地拦下。
//
// 提前校验的价值：避免一条坏事件反复重试到死信。
func TestValidateRejectsMissingFields(t *testing.T) {
	cases := map[string]func(*Event){
		"no eventId":  func(e *Event) { e.EventID = "" },
		"no module":   func(e *Event) { e.Module = "" },
		"no tenant":   func(e *Event) { e.TenantID = "" },
		"no action":   func(e *Event) { e.Action = "" },
		"no resource": func(e *Event) { e.Resource.ID = "" },
		"bad result":  func(e *Event) { e.Result = "ok" },
		"failure without code": func(e *Event) {
			e.Result = ResultFailure
		},
		"no occurredAt": func(e *Event) { e.OccurredAt = time.Time{} },
	}
	for name, mutate := range cases {
		e := sampleEvent()
		mutate(e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: should be rejected", name)
		}
	}
}

// TestValidateAcceptsFailureWithCode 断言失败事件带 errorCode 是合法的。
func TestValidateAcceptsFailureWithCode(t *testing.T) {
	e := sampleEvent()
	e.Result = ResultFailure
	e.ErrorCode = "RUN_NOT_FOUND"
	if err := e.Validate(); err != nil {
		t.Fatalf("should pass: %v", err)
	}
}

// TestValidateRejectsTooManyChangedKeys 断言 changedKeys 上限 200。
func TestValidateRejectsTooManyChangedKeys(t *testing.T) {
	e := sampleEvent()
	e.ChangedKeys = make([]string, 201)
	if err := e.Validate(); err == nil {
		t.Fatal("201 changedKeys should be rejected")
	}
	e.ChangedKeys = make([]string, 200)
	if err := e.Validate(); err != nil {
		t.Fatalf("200 should pass: %v", err)
	}
}

// ---- 敏感键 ----

// TestIsSensitiveKey 断言子串匹配（大小写不敏感）。
func TestIsSensitiveKey(t *testing.T) {
	sensitive := []string{
		"token", "userToken", "apiToken", "ACCESS_TOKEN",
		"password", "userPassword",
		"secret", "apiSecret", "clientSecret",
		"authorization", "Authorization",
		"cookie", "Cookie",
		"accessKey", "awsAccessKeyId",
		"privateKey", "PrivateKeyPem",
		"credential", "credentials",
	}
	for _, k := range sensitive {
		if !IsSensitiveKey(k) {
			t.Errorf("%q should be sensitive", k)
		}
	}
	safe := []string{"sku", "qty", "maxTrustLevel", "allowedOrigins", "status", "name"}
	for _, k := range safe {
		if IsSensitiveKey(k) {
			t.Errorf("%q should NOT be sensitive", k)
		}
	}
}

// TestSanitizeMapRemovesSensitive 断言敏感键被移除并报告。
func TestSanitizeMapRemovesSensitive(t *testing.T) {
	in := map[string]any{
		"maxTrustLevel": "assist",
		"userToken":     "should-be-removed",
		"apiSecret":     "also-removed",
	}
	clean, removed := SanitizeMap(in)
	if _, ok := clean["userToken"]; ok {
		t.Fatal("userToken must be removed")
	}
	if clean["maxTrustLevel"] != "assist" {
		t.Fatal("safe key must survive")
	}
	if len(removed) != 2 {
		t.Fatalf("removed = %v, want 2", removed)
	}
}

// TestEnqueueStripsSensitiveBeforePersist 断言入队时就脱敏。
//
// 平台会整条拒绝含敏感键的事件 —— 与其在投递阶段反复失败，
// 不如在写 outbox 之前就地清理。
func TestEnqueueStripsSensitiveBeforePersist(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	ob := NewOutbox(db)

	e := sampleEvent()
	e.Before = map[string]any{"maxTrustLevel": "guide", "userToken": "leak-me"}
	e.After = map[string]any{"maxTrustLevel": "act", "apiSecret": "leak-me-too"}

	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}

	pending, err := ob.Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v err=%v", pending, err)
	}
	var stored Event
	if err := json.Unmarshal(pending[0].Payload, &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored.Before["userToken"]; ok {
		t.Fatal("sensitive key must be stripped before persisting")
	}
	if stored.Before["maxTrustLevel"] != "guide" {
		t.Fatal("safe key must survive")
	}
}

// ---- outbox 基础 ----

// TestEnqueueIsIdempotent 断言同一 eventId 重复入队不产生两条。
func TestEnqueueIsIdempotent(t *testing.T) {
	db := setup(t)
	ctx := context.Background()

	e := sampleEvent()
	for i := 0; i < 3; i++ {
		if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
			t.Fatal(err)
		}
	}
	pending, _ := NewOutbox(db).Pending(ctx, 10)
	if len(pending) != 1 {
		t.Fatalf("pending = %d, want 1 (idempotent by event_id)", len(pending))
	}
}

// TestPendingRespectsSchedule 断言未到重试时间的事件不被取出。
func TestPendingRespectsSchedule(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	ob := NewOutbox(db)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}

	// 第一次取出
	if p, _ := ob.Pending(ctx, 10); len(p) != 1 {
		t.Fatalf("should have 1 pending")
	}
	// 标记失败 → 退避 1s
	if err := ob.MarkFailed(ctx, []string{e.EventID}, 10, io.ErrUnexpectedEOF); err != nil {
		t.Fatal(err)
	}
	// 立刻再取：不应该出现（还没到 next_attempt_at）
	if p, _ := ob.Pending(ctx, 10); len(p) != 0 {
		t.Fatalf("backed-off event should not be pending, got %d", len(p))
	}
}

// TestMarkDeliveredRemovesFromPending 断言投递成功后不再取出。
func TestMarkDeliveredRemovesFromPending(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	ob := NewOutbox(db)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
	if err := ob.MarkDelivered(ctx, []string{e.EventID}); err != nil {
		t.Fatal(err)
	}
	if p, _ := ob.Pending(ctx, 10); len(p) != 0 {
		t.Fatalf("delivered event must not be pending, got %d", len(p))
	}
}

// TestBackoffSchedule 断言退避曲线：1s,2s,4s,...,上限 5 分钟。
func TestBackoffSchedule(t *testing.T) {
	cases := map[int]time.Duration{
		1: time.Second,
		2: 2 * time.Second,
		3: 4 * time.Second,
		4: 8 * time.Second,
		5: 16 * time.Second,
	}
	for attempts, want := range cases {
		if got := backoff(attempts); got != want {
			t.Errorf("backoff(%d) = %v, want %v", attempts, got, want)
		}
	}
	// 上限封顶
	if got := backoff(20); got != 5*time.Minute {
		t.Errorf("backoff should cap at 5m, got %v", got)
	}
	if got := backoff(100); got != 5*time.Minute {
		t.Errorf("huge attempts should not overflow, got %v", got)
	}
}

// TestDeadLetterAfterMaxAttempts 断言超过重试上限的事件不再被取出。
func TestDeadLetterAfterMaxAttempts(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	ob := NewOutbox(db)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}

	// 连续标记失败到超过上限（maxAttempts=2）
	for i := 0; i < 3; i++ {
		if err := ob.MarkFailed(ctx, []string{e.EventID}, 2, io.ErrUnexpectedEOF); err != nil {
			t.Fatal(err)
		}
	}
	if p, _ := ob.Pending(ctx, 10); len(p) != 0 {
		t.Fatalf("dead-lettered event must not be pending, got %d", len(p))
	}
	// 但数据仍在（可人工重放）
	n, err := ob.DeadLetterCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("dead letter count = %d, want 1 (data must be kept for replay)", n)
	}
}

// ---- 投递器 ----

// fakePlatform 是 /api/audit/ingest 的假实现。
type fakePlatform struct {
	mu       sync.Mutex
	received []string
	status   int
	response IngestResponse
	hits     int
}

func (f *fakePlatform) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++

		// 断言鉴权用服务令牌
		if got := r.Header.Get("Authorization"); got != "Bearer sat.test" {
			t.Errorf("Authorization = %q, want service token", got)
		}

		var body struct {
			Events []Event `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		status := f.status
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		resp := f.response
		if resp.Accepted == nil && resp.Duplicates == nil && resp.Rejected == nil {
			for _, e := range body.Events {
				f.received = append(f.received, e.EventID)
				resp.Accepted = append(resp.Accepted, e.EventID)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDispatcher(t *testing.T, db *store.DB, p *fakePlatform) *Dispatcher {
	t.Helper()
	srv := p.server(t)
	return NewDispatcher(DispatcherConfig{
		Outbox:  NewOutbox(db),
		BaseURL: srv.URL,
		Token:   "sat.test",
		Log:     quietLog(),
	})
}

// TestFlushDeliversAndMarks 断言投递成功后被标记。
func TestFlushDeliversAndMarks(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	p := &fakePlatform{}
	d := newDispatcher(t, db, p)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}

	n, err := d.FlushOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("delivered = %d, want 1", n)
	}
	if len(p.received) != 1 || p.received[0] != e.EventID {
		t.Fatalf("platform received = %v", p.received)
	}
	if pending, _ := d.outbox.Pending(ctx, 10); len(pending) != 0 {
		t.Fatal("delivered event must be removed from pending")
	}
}

// TestFlushTreatsDuplicatesAsSuccess 断言 duplicates 也算成功。
//
// 平台幂等：重复投递同一 eventId 返回 duplicates，不应重试。
func TestFlushTreatsDuplicatesAsSuccess(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	p := &fakePlatform{}
	d := newDispatcher(t, db, p)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
	// 平台说"已入过链"
	p.response = IngestResponse{Duplicates: []string{e.EventID}}

	n, err := d.FlushOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("duplicates should count as delivered, got %d", n)
	}
}

// TestFlushRetriesOn500 断言 500 会重试（不丢事件）。
//
// 契约明写：500 AUDIT_SINK_UNAVAILABLE 时事件**没有入链**，必须重试。
func TestFlushRetriesOn500(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	p := &fakePlatform{status: http.StatusInternalServerError}
	d := newDispatcher(t, db, p)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}

	if _, err := d.FlushOnce(ctx); err == nil {
		t.Fatal("500 should return an error so caller can log/alert")
	}
	// 事件仍在（未投递），但被退避了
	var attempts int
	q := migrate.Bind(`SELECT attempts FROM aibridge_audit_outbox WHERE event_id = ?`, db.Dialect())
	if err := db.DB().QueryRowContext(ctx, q, e.EventID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (must be retried later)", attempts)
	}
}

// TestFlushDoesNotRetryOn4xx 断言 4xx（除 429）不重试。
//
// 4xx 是内容/配置错误，重试只会反复失败。让它快速进死信便于人工排查。
func TestFlushDoesNotRetryOn4xx(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	p := &fakePlatform{status: http.StatusBadRequest}
	d := newDispatcher(t, db, p)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FlushOnce(ctx); err == nil {
		t.Fatal("400 should return an error")
	}
	// 直接用 maxAttempts=1 标记 → 下次不再取出
	if p, _ := d.outbox.Pending(ctx, 10); len(p) != 0 {
		t.Fatal("4xx event should be dead-lettered immediately, not retried")
	}
}

// TestFlushRetriesOn429 断言限流也重试。
func TestFlushRetriesOn429(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	p := &fakePlatform{status: http.StatusTooManyRequests}
	d := newDispatcher(t, db, p)

	e := sampleEvent()
	if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FlushOnce(ctx); err == nil {
		t.Fatal("429 should return an error (retry later)")
	}
	var attempts int
	q := migrate.Bind(`SELECT attempts FROM aibridge_audit_outbox WHERE event_id = ?`, db.Dialect())
	if err := db.DB().QueryRowContext(ctx, q, e.EventID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

// TestFlushRespectsBatchLimit 断言批量上限。
func TestFlushRespectsBatchLimit(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	ob := NewOutbox(db)

	for i := 0; i < MaxBatchSize+50; i++ {
		e := sampleEvent()
		e.EventID = "evt-" + string(rune('a'+i%26)) + "-" + itoa(i)
		if err := db.InTx(ctx, func(tx *store.Tx) error { return Enqueue(ctx, tx, e) }); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := ob.Pending(ctx, 1000) // 请求超过上限
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) > MaxBatchSize {
		t.Fatalf("pending = %d, must be capped at %d", len(pending), MaxBatchSize)
	}
}

// TestFlushEmptyOutbox 断言没有事件时不发请求。
func TestFlushEmptyOutbox(t *testing.T) {
	db := setup(t)
	p := &fakePlatform{}
	d := newDispatcher(t, db, p)

	n, err := d.FlushOnce(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if p.hits != 0 {
		t.Fatalf("platform should not be called with empty outbox, hits=%d", p.hits)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// TestValidateRequiresActorAndTrace 断言 actor.userId 与 traceId 必填。
//
// 实测平台对这两个字段的缺失返回 422：
//
//	events[0].actor: missing
//	events[0]: missing field `traceId`
//
// 契约 §8.1 的示例里有它们，但没标必填 —— 平台实现更严格。
// 如果不在这里拦住，事件会在投递阶段被拒并进死信（生产环境才发现）。
func TestValidateRequiresActorAndTrace(t *testing.T) {
	e := sampleEvent()
	e.Actor.UserID = ""
	if err := e.Validate(); err == nil {
		t.Error("missing actor.userId should be rejected")
	}

	e = sampleEvent()
	e.Actor.Type = ""
	if err := e.Validate(); err == nil {
		t.Error("missing actor.type should be rejected")
	}

	e = sampleEvent()
	e.TraceID = ""
	if err := e.Validate(); err == nil {
		t.Error("missing traceId should be rejected")
	}
}

// TestRecorderFillsSystemActor 断言系统调用自动补 actor.userId。
func TestRecorderFillsSystemActor(t *testing.T) {
	db := setup(t)
	ctx := context.Background()

	rec := NewRecorder(RecorderConfig{
		DB: db, Module: "aibridge-anchnet", TenantID: "aibridge", Log: quietLog(),
	})
	rec.Record(ctx, EventSpec{
		Action: "upstream.resync", ResourceType: "upstream", ResourceID: "all",
		Result: ResultSuccess, ActorType: "system",
		// 故意不填 ActorID —— 应由 Recorder 补成 system:<module>
	})

	pending, err := NewOutbox(db).Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v err=%v", pending, err)
	}
	var stored Event
	if err := json.Unmarshal(pending[0].Payload, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Actor.UserID != "system:aibridge-anchnet" {
		t.Fatalf("actor.userId = %q, want system:<module>", stored.Actor.UserID)
	}
	if stored.TraceID == "" {
		t.Fatal("traceId must be auto-generated")
	}
}

// TestRecorderDisabledWithoutDB 断言没配 DB 时是空操作（不 panic）。
func TestRecorderDisabledWithoutDB(t *testing.T) {
	rec := NewRecorder(RecorderConfig{Module: "m", TenantID: "t"})
	if rec.Enabled() {
		t.Fatal("should be disabled without DB")
	}
	// 空操作，不 panic
	rec.Record(context.Background(), EventSpec{Action: "x"})
}
