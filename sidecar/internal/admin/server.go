// Package admin 实现 sidecar 的管理面（gRPC）。
//
// 只做运维：查看 engine/run、杀掉卡住的 run、运行时调限制。
// 对话（调用面）仍走 HTTP+SSE，不在此服务内。
package admin

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/aibridge/ai-bridge/sidecar/gen/agentmanagerv1"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

// Server 实现 AgentManager 服务。
type Server struct {
	pb.UnimplementedAgentManagerServer

	log      *slog.Logger
	manager  *runmanager.Manager
	registry *engine.Registry
	version  string
	started  time.Time

	totalRuns atomic.Int64

	// auditor 记录管理写操作的审计事件。nil 表示不审计。
	auditor AdminAuditor
}

// AdminAuditor 接收管理操作事件。
//
// 接口定义在此、实现在 cmd/sidecar：admin 包不依赖 pkg/store/pkg/audit，
// 否则会把数据库耦合进 gRPC 服务层。
type AdminAuditor interface {
	Record(ctx context.Context, ev AdminAuditEvent)
}

// AdminAuditEvent 是一次管理写操作。
type AdminAuditEvent struct {
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
	ErrorCode    string
	Before       map[string]any
	After        map[string]any
}

// 审计结果常量。
const (
	AuditSuccess = "success"
	AuditFailure = "failure"
)

// 审计 action 常量 —— 只写 `<domain>.<verb>` 两段。
//
// 完整 action 由上报层拼成 `<module>.<domain>.<verb>`（契约 §8.1）：
//
//	> 外部模块的 action 请用 `<module>.<domain>.<verb>`（如 aibridge.site.update）
//
// 为什么要拼前缀（契约原文）：
//
//	> 平台自己的审计事件与外部事件写进**同一张表**，表里没有「来源模块」列 ——
//	> 不设保留点的话，外部模块上报 iam.login.succeeded 就能冒充平台登录事件。
//
// ⚠️ **保留前缀**（外部不得使用，用了 → 422 `AUDIT_ACTION_RESERVED`）：
//
//	app. audit. config. iam. key. login. logout. mfa.
//	notify. oauth. org. rbac. sso. storage. tenant. user.
//
// 本 sidecar 用 `run` / `limits` 作 domain，都不在保留列表内。
const (
	// AudDomainRunKill 对应 gRPC KillRun。
	AudDomainRunKill = "run.kill"
	// AudDomainLimitsUpdate 对应 gRPC UpdateConfig（并发/超时限制）。
	AudDomainLimitsUpdate = "limits.update"
)

// Options 是构造 Server 的参数。
type Options struct {
	Log      *slog.Logger
	Manager  *runmanager.Manager
	Registry *engine.Registry
	Version  string
	// Auditor 可选。为 nil 时不记录管理审计。
	Auditor AdminAuditor
}

// New 创建管理面服务。
func New(opts Options) *Server {
	return &Server{
		log:      opts.Log,
		manager:  opts.Manager,
		registry: opts.Registry,
		version:  opts.Version,
		started:  time.Now(),
		auditor:  opts.Auditor,
	}
}

// ListEngines 列出 engine 及其负载。
func (s *Server) ListEngines(ctx context.Context, _ *pb.ListEnginesRequest) (*pb.ListEnginesResponse, error) {
	limits := s.manager.CurrentLimits()
	runs := s.manager.Runs()

	// 按 engine 统计活跃 run 数
	active := map[string]int32{}
	for _, r := range runs {
		active[r.Engine]++
	}

	infos := make([]*pb.EngineInfo, 0)
	for _, name := range s.registry.Names() {
		eng, ok := s.registry.Get(name)
		if !ok {
			continue
		}
		info := &pb.EngineInfo{
			Name:          name,
			ActiveRuns:    active[name],
			MaxConcurrent: int32(limits.MaxConcurrentPerEngine),
			CanResume:     eng.CanResume(),
		}
		// 探测可用性（不阻塞太久）
		available, version := probeEngine(ctx, name)
		info.Available = available
		info.Version = version
		infos = append(infos, info)
	}
	return &pb.ListEnginesResponse{Engines: infos}, nil
}

// probeEngine 检查 engine 可执行文件是否可用。
//
// 这里不向 Engine 接口加方法 —— 探测方式依赖具体命令，
// 属于「尽力而为」的诊断信息，不值得为它污染接口。
func probeEngine(ctx context.Context, name string) (bool, string) {
	// 常见 agent 的版本探测参数
	versionArgs := map[string][]string{
		"pi":    {"--version"},
		"codex": {"--version"},
	}
	args, ok := versionArgs[name]
	if !ok {
		// 未知 engine：只检查命令是否在 PATH 中
		_, err := exec.LookPath(name)
		return err == nil, ""
	}

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	out, err := cmd.Output()
	if err != nil {
		return false, ""
	}
	return true, strings.TrimSpace(string(out))
}

// Health 返回存活与总体负载。
func (s *Server) Health(_ context.Context, _ *pb.HealthRequest) (*pb.HealthResponse, error) {
	limits := s.manager.CurrentLimits()
	return &pb.HealthResponse{
		Healthy:            true,
		Version:            s.version,
		ActiveRuns:         int32(s.manager.ActiveCount()),
		TotalRuns:          s.totalRuns.Load(),
		UptimeSeconds:      int64(time.Since(s.started).Seconds()),
		MaxConcurrentTotal: int32(limits.MaxConcurrentTotal),
	}, nil
}

// ListRuns 列出进行中的 run。
func (s *Server) ListRuns(_ context.Context, req *pb.ListRunsRequest) (*pb.ListRunsResponse, error) {
	snaps := s.manager.RunsForSession(req.GetSessionId())
	out := make([]*pb.RunInfo, 0, len(snaps))
	for _, sn := range snaps {
		out = append(out, &pb.RunInfo{
			RunId:     sn.RunID,
			SessionId: sn.SessionID,
			Engine:    sn.Engine,
			UserId:    sn.UserID,
			StartedAt: timestamppb.New(sn.StartedAt),
			Pid:       int32(sn.PID),
			State:     sn.State,
		})
	}
	return &pb.ListRunsResponse{Runs: out}, nil
}

// KillRun 强制终止一个 run。
func (s *Server) KillRun(ctx context.Context, req *pb.KillRunRequest) (*pb.KillRunResponse, error) {
	id := req.GetRunId()
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "run_id is required")
	}
	killed, msg := s.manager.KillRun(id)
	if killed {
		s.log.Warn("run killed via admin API", "run", id)
	}
	// KillRun 是真正的管理写操作（会终止用户正在进行的任务），
	// 必须留痕：谁、什么时候、杀了哪个 run、成功与否。
	if s.auditor != nil {
		res, code := AuditSuccess, ""
		if !killed {
			res, code = AuditFailure, "RUN_NOT_FOUND_OR_FINISHED"
		}
		s.auditor.Record(ctx, AdminAuditEvent{
			Action:       AudDomainRunKill,
			ResourceType: "run",
			ResourceID:   id,
			Result:       res,
			ErrorCode:    code,
			Before:       map[string]any{"state": "running"},
			After:        map[string]any{"killed": killed},
		})
	}
	return &pb.KillRunResponse{Killed: killed, Message: msg}, nil
}

// UpdateConfig 运行时调整限制。
func (s *Server) UpdateConfig(ctx context.Context, req *pb.UpdateConfigRequest) (*pb.UpdateConfigResponse, error) {
	patch := runmanager.LimitsPatch{
		MaxConcurrentTotal:     intPtr(req.MaxConcurrentTotal),
		MaxConcurrentPerEngine: intPtr(req.MaxConcurrentPerEngine),
		TurnTimeoutSec:         intPtr(req.TurnTimeoutSeconds),
	}
	beforeLimits := s.manager.CurrentLimits()
	limits := s.manager.UpdateLimits(patch)
	if s.auditor != nil {
		// action 用 `limits.update` 而非 `config.update`：
		// 契约 §8.4 把 `config.update` 保留给**平台自己的系统级配置写入**
		//（resource.type = app）。复用同名会让平台审计页按 action 归类时
		// 把"sidecar 调并发上限"与"平台改配置"混在一起。
		s.auditor.Record(ctx, AdminAuditEvent{
			Action:       AudDomainLimitsUpdate,
			ResourceType: "limits",
			ResourceID:   "default",
			Result:       AuditSuccess,
			Before: map[string]any{
				"maxConcurrentTotal":     beforeLimits.MaxConcurrentTotal,
				"maxConcurrentPerEngine": beforeLimits.MaxConcurrentPerEngine,
				"turnTimeoutSeconds":     int(beforeLimits.TurnTimeout.Seconds()),
			},
			After: map[string]any{
				"maxConcurrentTotal":     limits.MaxConcurrentTotal,
				"maxConcurrentPerEngine": limits.MaxConcurrentPerEngine,
				"turnTimeoutSeconds":     int(limits.TurnTimeout.Seconds()),
			},
		})
	}
	s.log.Info("limits updated via admin API",
		"maxConcurrentTotal", limits.MaxConcurrentTotal,
		"maxConcurrentPerEngine", limits.MaxConcurrentPerEngine,
		"turnTimeout", limits.TurnTimeout)
	return &pb.UpdateConfigResponse{
		Applied:                true,
		MaxConcurrentTotal:     int32(limits.MaxConcurrentTotal),
		MaxConcurrentPerEngine: int32(limits.MaxConcurrentPerEngine),
		TurnTimeoutSeconds:     int32(limits.TurnTimeout.Seconds()),
	}, nil
}

func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

// CountRun 在每次成功启动 run 后调用（供 Health 的 totalRuns 用）。
func (s *Server) CountRun() { s.totalRuns.Add(1) }

var _ = fmt.Sprintf
