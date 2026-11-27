package admin

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// AuthInterceptor 校验 Authorization: Bearer <token>。
//
// 管理面能杀进程，必须鉴权。token 从环境变量读取（由 main 注入），
// 比较用 subtle.ConstantTimeCompare 防时序侧信道。
//
// token 为空时**拒绝所有请求**，而不是放行 —— 否则忘配 token
// 就等于把管理面暴露出去。
func AuthInterceptor(token string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler) (any, error) {
		if token == "" {
			return nil, status.Error(codes.Unauthenticated,
				"admin token not configured; admin API is disabled")
		}
		if err := checkBearer(ctx, token); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func checkBearer(ctx context.Context, want string) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing metadata")
	}
	vals := md.Get("authorization")
	if len(vals) == 0 {
		return status.Error(codes.Unauthenticated, "missing authorization header")
	}
	got := strings.TrimSpace(vals[0])
	const prefix = "bearer "
	if len(got) <= len(prefix) || !strings.EqualFold(got[:len(prefix)], prefix) {
		return status.Error(codes.Unauthenticated, "authorization must be a Bearer token")
	}
	got = strings.TrimSpace(got[len(prefix):])
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return status.Error(codes.Unauthenticated, "invalid token")
	}
	return nil
}

// FromHTTPHeader 把 HTTP Authorization 头转成 gRPC metadata。
// 供 grpc-gateway 或自定义桥接使用；当前直接 gRPC 不需要。
func FromHTTPHeader(h http.Header) metadata.MD {
	if v := h.Get("Authorization"); v != "" {
		return metadata.Pairs("authorization", v)
	}
	return metadata.MD{}
}
