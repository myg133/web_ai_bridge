//go:build windows

package runmanager

import (
	"os/exec"
	"time"
)

// setProcessGroup 在 Windows 上无 POSIX 进程组概念。
// 依赖 exec.CommandContext 的默认 kill 行为。
func setProcessGroup(cmd *exec.Cmd) {}

// killProcessGroup 尽力 kill 进程（Windows 不支持 SIGTERM）。
func killProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	// 给 OS 一点时间回收
	time.Sleep(grace / 10)
}
