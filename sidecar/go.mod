module github.com/aibridge/ai-bridge/sidecar

go 1.25.9

require (
	github.com/aibridge/ai-bridge/go v0.0.0
	github.com/coder/websocket v1.8.15 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/aibridge/ai-bridge/go => ../go
