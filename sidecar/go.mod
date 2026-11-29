module github.com/aibridge/ai-bridge/sidecar

go 1.25.9

require (
	github.com/aibridge/ai-bridge/go v0.0.0
	github.com/coder/websocket v1.8.15
	google.golang.org/grpc v1.68.0
	google.golang.org/protobuf v1.34.2
	gopkg.in/yaml.v3 v3.0.1
)

require (
	golang.org/x/net v0.29.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20240903143218-8af14fe29dc1 // indirect
)

replace github.com/aibridge/ai-bridge/go => ../go
