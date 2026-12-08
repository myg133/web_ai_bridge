// Command platform-cli 与平台底座交互（manifest 推送 / 激活 / 查询）。
//
// 用法：
//
//	export PLATFORM_BASE_URL=https://platform.internal
//	export PLATFORM_SERVICE_TOKEN=sat.aibridge.xxx.yyy
//
//	platform-cli manifest push --version 1.4.0 --base-url https://aibridge.example.com
//	platform-cli manifest activate --version 1.4.0
//	platform-cli manifest status
//
// 为什么单独一个命令而不是集成进 ai-bridge 主进程：
// 推送 manifest 是**发布期**动作（跟着版本走），不是运行期行为。
// 把它放进主进程会让「发布」这件事隐式依赖服务正在运行。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/config"
	"github.com/aibridge/ai-bridge/go/pkg/manifest"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "manifest":
		os.Exit(runManifest(os.Args[2:]))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: platform-cli manifest <push|activate|status> [flags]

env:
  PLATFORM_BASE_URL       平台根地址，如 https://platform.internal
  PLATFORM_SERVICE_TOKEN  服务令牌 sat.<appId>.<tokenId>.<secret>`)
}

func runManifest(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	cmd := args[0]
	fs := flag.NewFlagSet("manifest "+cmd, flag.ContinueOnError)

	baseURL := fs.String("base-url", os.Getenv("PLATFORM_BASE_URL"),
		"platform base URL (env PLATFORM_BASE_URL)")
	token := fs.String("token", os.Getenv("PLATFORM_SERVICE_TOKEN"),
		"service token (env PLATFORM_SERVICE_TOKEN)")
	appID := fs.String("app", firstNonEmpty(os.Getenv("PLATFORM_APP_ID"), os.Getenv("AIBRIDGE_APP_ID")),
		"application id (env PLATFORM_APP_ID, default aibridge)")
	permPrefix := fs.String("perm-prefix", os.Getenv("PLATFORM_PERMISSION_PREFIX"),
		"permission module prefix (env PLATFORM_PERMISSION_PREFIX, default aibridge)")
	version := fs.String("version", "", "app version (x.y.z), required for push/activate")
	runtimeURL := fs.String("runtime-url", "", "this app's public base URL, required for push")
	dryRun := fs.Bool("dry-run", false, "validate locally and print the bundle without pushing")

	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	switch cmd {
	case "push":
		if *version == "" || *runtimeURL == "" {
			fmt.Fprintln(os.Stderr, "push requires --version and --runtime-url")
			return 2
		}
		resolvedApp := config.ResolveAppID(*appID)
		m := manifest.AIBridge(resolvedApp, *runtimeURL, *version,
			config.ResolvePermissionPrefix(*permPrefix))

		// 先做本地校验并打印结果 —— 即使 dry-run 也值得跑
		if errs := m.Validate(); len(errs) > 0 {
			fmt.Fprintln(os.Stderr, "local validation failed:")
			for _, e := range errs {
				fmt.Fprintln(os.Stderr, "  -", e)
			}
			return 1
		}
		hash, err := manifest.ContentHash(m)
		if err != nil {
			fmt.Fprintln(os.Stderr, "content hash:", err)
			return 1
		}
		fmt.Printf("local validation OK\n  version: %s\n  contentHash: %s\n", *version, hash)

		if *dryRun {
			fmt.Println("dry-run: not pushing")
			return 0
		}
		if *baseURL == "" || *token == "" {
			fmt.Fprintln(os.Stderr, "push requires --base-url and --token")
			return 2
		}

		c := manifest.NewClient(manifest.ClientConfig{
			BaseURL: *baseURL, Token: *token, AppID: resolvedApp,
		})
		res, err := c.Publish(ctx, m)
		if err != nil {
			fmt.Fprintln(os.Stderr, "publish failed:", err)
			return 1
		}
		// ⚠️ 必须看 Action，不能只看有没有 error —— 平台对内容错误返回 200
		fmt.Printf("action: %s  revision: %d\n", res.Action, res.Revision)
		if len(res.Issues) > 0 {
			fmt.Println("issues:")
			for _, is := range res.Issues {
				fmt.Println("  -", is)
			}
		}
		if !res.Published() {
			fmt.Fprintln(os.Stderr, "\nNOT published — fix the issues above and retry")
			return 1
		}
		fmt.Println("\npublished. Next: platform-cli manifest activate --version", *version)
		return 0

	case "activate":
		resolvedApp := config.ResolveAppID(*appID)
		if *version == "" {
			fmt.Fprintln(os.Stderr, "activate requires --version")
			return 2
		}
		if *baseURL == "" || *token == "" {
			fmt.Fprintln(os.Stderr, "activate requires --base-url and --token")
			return 2
		}
		c := manifest.NewClient(manifest.ClientConfig{
			BaseURL: *baseURL, Token: *token, AppID: resolvedApp,
		})
		res, err := c.Activate(ctx, *version)
		if err != nil {
			fmt.Fprintln(os.Stderr, "activate failed:", err)
			return 1
		}
		fmt.Printf("action: %s  version: %s  revision: %d  previous: %s\n",
			res.Action, res.Version, res.Revision, res.Previous)
		return 0

	case "status":
		resolvedApp := config.ResolveAppID(*appID)
		if *baseURL == "" || *token == "" {
			fmt.Fprintln(os.Stderr, "status requires --base-url and --token")
			return 2
		}
		c := manifest.NewClient(manifest.ClientConfig{
			BaseURL: *baseURL, Token: *token, AppID: resolvedApp,
		})
		act, err := c.GetActive(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "status failed:", err)
			return 1
		}
		fmt.Printf("appId:       %s\nversion:     %s\ncontract:    %s\nstatus:      %s\ncontentHash: %s\n",
			act.AppID, act.Version, act.Contract, act.Status, act.ContentHash)
		if act.Manifest != nil && len(act.Manifest.Capabilities) > 0 {
			fmt.Printf("capabilities: %s\n", strings.Join(act.Manifest.Capabilities, ", "))
		}
		return 0

	default:
		usage()
		return 2
	}
}

// firstNonEmpty 返回第一个非空值。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
