package config

import "os"

// readExample 读取仓库里的示例配置，确保它与实现保持同步。
func readExample() ([]byte, error) {
	return os.ReadFile("../../sidecar.example.yaml")
}
