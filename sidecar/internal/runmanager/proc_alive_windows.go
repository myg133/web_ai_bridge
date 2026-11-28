//go:build windows

package runmanager

import "syscall"

const processQueryLimitedInformation = 0x1000

// windowsProcessAlive 用 OpenProcess 探测 PID 是否存活。
//
// 为什么不用 os.Process.Signal：Windows 上只支持 os.Kill，
// 传 Signal(0) 会返回 "not supported by windows"。
func windowsProcessAlive(pid int) bool {
	const stillActive = 259 // STILL_ACTIVE

	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		// OpenProcess 失败通常意味着进程不存在（或无权访问）。
		// 无权访问时保守当作「不存活」，避免误杀系统进程。
		return false
	}
	defer syscall.CloseHandle(h)

	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// isWindows 在 Windows 上恒为 true，让 processAlive 走 Windows 路径。
func isWindows() bool { return true }
