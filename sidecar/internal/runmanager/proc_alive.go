package runmanager

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// processAlive 判断 PID 是否仍存活。
//
// 语义是「不确认死亡就当作活着」—— 宁可多杀一个已退出的 PID（无副作用），
// 也不要漏掉真正还在烧 token 的孤儿。
//
// 平台差异（实测得出）：
//   - Unix：signal 0 是标准的存活探测，EPERM 说明存在但无权操作。
//   - Windows：os.Process.Signal 只支持 os.Kill，传 syscall.Signal(0)
//     会返回 "not supported by windows"，无法据此判断存活。
//     因此 Windows 上必须走别的路径。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if isWindows() {
		return windowsProcessAlive(pid)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// ProcessAlive 是 processAlive 的导出版本（供 main 包调用）。
func ProcessAlive(pid int) bool { return processAlive(pid) }

// KillPID 终止指定 PID 的进程，等待它真正退出。
//
// 用于清理上次崩溃遗留的孤儿。与 Run.Kill 的区别：这里没有 Run 对象，
// 只有裸 PID（记录来自上一次进程生命周期）。
func KillPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		// 已经退出不算错误
		if !processAlive(pid) {
			return nil
		}
		return err
	}
	// 等它消失，最多 2s
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}
