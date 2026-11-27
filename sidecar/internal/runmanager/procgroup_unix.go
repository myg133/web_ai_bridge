//go:build unix

package runmanager

import (
	"os/exec"
	"syscall"
	"time"
)

// setProcessGroup 把子进程放入独立进程组，便于连同其子进程一起 kill。
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup 先 SIGTERM 整个进程组，宽限期后 SIGKILL。
func killProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	pgid := -cmd.Process.Pid
	_ = syscall.Kill(pgid, syscall.SIGTERM)

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		// 进程组已不存在则直接返回
		if err := syscall.Kill(pgid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pgid, syscall.SIGKILL)
}
