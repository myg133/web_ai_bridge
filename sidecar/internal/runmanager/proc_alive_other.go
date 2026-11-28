//go:build !windows

package runmanager

// isWindows 在非 Windows 平台恒为 false，让 processAlive 走 Unix 路径。
func isWindows() bool { return false }
