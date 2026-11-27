package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	pb "github.com/aibridge/ai-bridge/sidecar/gen/agentmanagerv1"
)

// runAdmin 是 `sidecar admin <subcommand>` 的实现。
//
// 一个最小的管理 CLI，同时作为管理端的参考实现：
//
//	sidecar admin health     --addr 127.0.0.1:9101 --token-env SIDECAR_ADMIN_TOKEN
//	sidecar admin engines    ...
//	sidecar admin runs       [--session <id>]
//	sidecar admin kill       --run <run-id>
//	sidecar admin set-limits [--total N] [--per-engine N] [--timeout SEC]
//
// 输出为 JSON，便于脚本/前端消费。
func runAdmin(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: sidecar admin <health|engines|runs|kill|set-limits> [flags]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("admin "+sub, flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:9101", "admin gRPC address")
	tokenEnv := fs.String("token-env", "SIDECAR_ADMIN_TOKEN", "env var holding the admin token")
	token := fs.String("token", "", "admin token (overrides --token-env)")

	// 子命令专有参数
	runID := fs.String("run", "", "run id (for kill)")
	sessionID := fs.String("session", "", "filter by session id (for runs)")
	total := fs.Int("total", 0, "max concurrent total (for set-limits)")
	perEngine := fs.Int("per-engine", 0, "max concurrent per engine (for set-limits)")
	timeout := fs.Int("timeout", 0, "turn timeout seconds (for set-limits)")

	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	tok := *token
	if tok == "" {
		tok = os.Getenv(*tokenEnv)
	}
	if tok == "" {
		fmt.Fprintf(os.Stderr, "admin: no token (set --token or $%s)\n", *tokenEnv)
		return 2
	}

	conn, err := grpc.NewClient(*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "admin: connect:", err)
		return 1
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+tok)
	client := pb.NewAgentManagerClient(conn)

	var out any
	switch sub {
	case "health":
		out, err = client.Health(ctx, &pb.HealthRequest{})
	case "engines":
		out, err = client.ListEngines(ctx, &pb.ListEnginesRequest{})
	case "runs":
		out, err = client.ListRuns(ctx, &pb.ListRunsRequest{SessionId: *sessionID})
	case "kill":
		if *runID == "" {
			fmt.Fprintln(os.Stderr, "admin kill: --run is required")
			return 2
		}
		out, err = client.KillRun(ctx, &pb.KillRunRequest{RunId: *runID})
	case "set-limits":
		req := &pb.UpdateConfigRequest{}
		if *total > 0 {
			v := int32(*total)
			req.MaxConcurrentTotal = &v
		}
		if *perEngine > 0 {
			v := int32(*perEngine)
			req.MaxConcurrentPerEngine = &v
		}
		if *timeout > 0 {
			v := int32(*timeout)
			req.TurnTimeoutSeconds = &v
		}
		out, err = client.UpdateConfig(ctx, req)
	default:
		fmt.Fprintf(os.Stderr, "admin: unknown subcommand %q\n", sub)
		return 2
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "admin:", err)
		return 1
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return 0
}
