#!/usr/bin/env bash
# 生成 gRPC 代码。需要 protoc + protoc-gen-go + protoc-gen-go-grpc。
set -euo pipefail
cd "$(dirname "$0")/.."

protoc -I proto \
  --go_out=. --go_opt=module=github.com/aibridge/ai-bridge/sidecar \
  --go-grpc_out=. --go-grpc_opt=module=github.com/aibridge/ai-bridge/sidecar \
  proto/agentmanagerv1/agentmanager.proto
