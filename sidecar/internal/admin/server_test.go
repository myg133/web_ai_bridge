package admin

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/aibridge/ai-bridge/sidecar/gen/agentmanagerv1"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

const testToken = "test-token-123"

// setup 起一个 bufconn 上的 gRPC 服务，返回客户端。
func setup(t *testing.T, token string) (pb.AgentManagerClient, *runmanager.Manager, *engine.Registry) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"pi": {Command: "pi", Args: []string{"{{prompt}}"}, Parser: "pi"},
		"codex": {Command: "codex", Args: []string{"{{prompt}}"}, Parser: "codex",
			ResumeArgs: []string{"{{session_id}}", "{{prompt}}"}},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(log, runmanager.Limits{
		MaxConcurrentTotal: 7, MaxConcurrentPerEngine: 3, TurnTimeout: 42 * time.Second,
	})

	srv := New(Options{Log: log, Manager: mgr, Registry: reg, Version: "test-1"})

	lis := bufconn.Listen(1024 * 1024)
	gs := grpc.NewServer(grpc.UnaryInterceptor(AuthInterceptor(token)))
	pb.RegisterAgentManagerServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return pb.NewAgentManagerClient(conn), mgr, reg
}

func authCtx(token string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+token)
}

// --- 鉴权 ---

func TestAuthRejectsMissingToken(t *testing.T) {
	client, _, _ := setup(t, testToken)
	_, err := client.Health(context.Background(), &pb.HealthRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("got %v, want Unauthenticated", err)
	}
}

func TestAuthRejectsWrongToken(t *testing.T) {
	client, _, _ := setup(t, testToken)
	_, err := client.Health(authCtx("wrong"), &pb.HealthRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("got %v, want Unauthenticated", err)
	}
}

func TestAuthRejectsNonBearerScheme(t *testing.T) {
	client, _, _ := setup(t, testToken)
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Basic xyz")
	_, err := client.Health(ctx, &pb.HealthRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("got %v, want Unauthenticated", err)
	}
}

func TestAuthDisabledWhenTokenEmpty(t *testing.T) {
	// token 为空时必须拒绝所有请求，而不是放行
	client, _, _ := setup(t, "")
	_, err := client.Health(authCtx(""), &pb.HealthRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("empty token must disable the API; got %v", err)
	}
}

func TestAuthAcceptsCorrectToken(t *testing.T) {
	client, _, _ := setup(t, testToken)
	if _, err := client.Health(authCtx(testToken), &pb.HealthRequest{}); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
}

// --- ListEngines ---

func TestListEnginesReportsLimitsAndResume(t *testing.T) {
	client, _, _ := setup(t, testToken)
	resp, err := client.ListEngines(authCtx(testToken), &pb.ListEnginesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Engines) != 2 {
		t.Fatalf("engines = %d, want 2", len(resp.Engines))
	}
	byName := map[string]*pb.EngineInfo{}
	for _, e := range resp.Engines {
		byName[e.Name] = e
	}
	if byName["pi"] == nil || byName["codex"] == nil {
		t.Fatalf("missing engines: %v", resp.Engines)
	}
	for _, e := range resp.Engines {
		if e.MaxConcurrent != 3 {
			t.Fatalf("%s maxConcurrent = %d, want 3", e.Name, e.MaxConcurrent)
		}
	}
	// codex 配了 resume_args，pi 没配
	if byName["codex"].CanResume != true {
		t.Fatal("codex should report can_resume=true")
	}
	if byName["pi"].CanResume != false {
		t.Fatal("pi should report can_resume=false")
	}
}

// --- Health ---

func TestHealthReportsLimits(t *testing.T) {
	client, _, _ := setup(t, testToken)
	resp, err := client.Health(authCtx(testToken), &pb.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Healthy {
		t.Fatal("should be healthy")
	}
	if resp.Version != "test-1" {
		t.Fatalf("version = %q", resp.Version)
	}
	if resp.MaxConcurrentTotal != 7 {
		t.Fatalf("maxConcurrentTotal = %d, want 7", resp.MaxConcurrentTotal)
	}
}

// --- ListRuns / KillRun ---

func TestListRunsEmpty(t *testing.T) {
	client, _, _ := setup(t, testToken)
	resp, err := client.ListRuns(authCtx(testToken), &pb.ListRunsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 0 {
		t.Fatalf("expected no runs, got %v", resp.Runs)
	}
}

func TestKillRunNotFound(t *testing.T) {
	client, _, _ := setup(t, testToken)
	resp, err := client.KillRun(authCtx(testToken), &pb.KillRunRequest{RunId: "nope"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Killed {
		t.Fatal("should not report killed for unknown run")
	}
	if resp.Message == "" {
		t.Fatal("should explain why")
	}
}

func TestKillRunRequiresID(t *testing.T) {
	client, _, _ := setup(t, testToken)
	_, err := client.KillRun(authCtx(testToken), &pb.KillRunRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v, want InvalidArgument", err)
	}
}

// --- UpdateConfig ---

func TestUpdateConfigAppliesLimits(t *testing.T) {
	client, mgr, _ := setup(t, testToken)

	total := int32(13)
	perEngine := int32(5)
	timeout := int32(90)
	resp, err := client.UpdateConfig(authCtx(testToken), &pb.UpdateConfigRequest{
		MaxConcurrentTotal:     &total,
		MaxConcurrentPerEngine: &perEngine,
		TurnTimeoutSeconds:     &timeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Applied {
		t.Fatal("should be applied")
	}
	if resp.MaxConcurrentTotal != 13 || resp.MaxConcurrentPerEngine != 5 || resp.TurnTimeoutSeconds != 90 {
		t.Fatalf("unexpected effective values: %+v", resp)
	}
	// 底层 manager 也应更新
	limits := mgr.CurrentLimits()
	if limits.MaxConcurrentTotal != 13 || limits.TurnTimeout != 90*time.Second {
		t.Fatalf("manager limits not updated: %+v", limits)
	}
}

func TestUpdateConfigPartialPatch(t *testing.T) {
	client, mgr, _ := setup(t, testToken)
	before := mgr.CurrentLimits()

	only := int32(25)
	if _, err := client.UpdateConfig(authCtx(testToken), &pb.UpdateConfigRequest{
		MaxConcurrentTotal: &only,
	}); err != nil {
		t.Fatal(err)
	}
	after := mgr.CurrentLimits()
	if after.MaxConcurrentTotal != 25 {
		t.Fatalf("total not updated: %d", after.MaxConcurrentTotal)
	}
	// 未提供的字段保持不变
	if after.MaxConcurrentPerEngine != before.MaxConcurrentPerEngine {
		t.Fatalf("per-engine changed unexpectedly: %d -> %d",
			before.MaxConcurrentPerEngine, after.MaxConcurrentPerEngine)
	}
	if after.TurnTimeout != before.TurnTimeout {
		t.Fatalf("timeout changed unexpectedly")
	}
}

func TestUpdateConfigRejectsNonPositive(t *testing.T) {
	client, mgr, _ := setup(t, testToken)
	before := mgr.CurrentLimits()

	zero := int32(0)
	if _, err := client.UpdateConfig(authCtx(testToken), &pb.UpdateConfigRequest{
		MaxConcurrentTotal: &zero,
	}); err != nil {
		t.Fatal(err)
	}
	// 非正值被忽略，保持原值
	if mgr.CurrentLimits().MaxConcurrentTotal != before.MaxConcurrentTotal {
		t.Fatal("non-positive value should be ignored")
	}
}

// --- 并发限制与 UpdateConfig 的交互 ---

func TestLoweringLimitDoesNotKillRunning(t *testing.T) {
	client, mgr, _ := setup(t, testToken)
	// 降低上限不应影响已有 run（这里没有真 run，只验证不会 panic/报错）
	one := int32(1)
	if _, err := client.UpdateConfig(authCtx(testToken), &pb.UpdateConfigRequest{
		MaxConcurrentTotal: &one,
	}); err != nil {
		t.Fatal(err)
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("active should stay 0, got %d", mgr.ActiveCount())
	}
}
