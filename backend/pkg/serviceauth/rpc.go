package serviceauth

import (
	"context"
	"crypto/tls"
	"log/slog"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type actorKey struct{}

const actorHeader = "stocker-actor"

func WithUser(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, actorKey{}, strconv.FormatInt(id, 10))
}

func WithSystem(ctx context.Context) context.Context {
	return context.WithValue(ctx, actorKey{}, "system")
}

// Actor 返回已验证的用户 ID 或本地任务的 system，身份尚未建立时返回空串。
func Actor(ctx context.Context) string {
	actor, _ := ctx.Value(actorKey{}).(string)
	return actor
}

func Dial(target, role string) (*grpc.ClientConn, error) {
	cfg, err := loadTLS(Directory(), "gateway")
	if err != nil {
		return nil, err
	}
	cfg.ServerName = role
	return grpc.NewClient(target, grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithUnaryInterceptor(sendActor))
}

func sendActor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	actor := Actor(ctx)
	if actor == "" {
		return status.Error(codes.Unauthenticated, "缺少调用者身份")
	}
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs(actorHeader, actor))
	return invoke(ctx, method, req, reply, cc, opts...)
}

func NewServer(role string, log *slog.Logger) (*grpc.Server, error) {
	cfg, err := loadTLS(Directory(), role)
	if err != nil {
		return nil, err
	}
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		return cs.PeerCertificates[0].VerifyHostname("gateway")
	}
	return grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		actors := metadata.ValueFromIncomingContext(ctx, actorHeader)
		if len(actors) == 1 {
			actor := actors[0]
			if actor == "system" && strings.HasSuffix(info.FullMethod, "/HealthCheck") {
				return next(WithSystem(ctx), req)
			}
			if id, err := strconv.ParseInt(actor, 10, 64); err == nil && id > 0 {
				log.Info("grpc", "method", info.FullMethod, "user_id", id)
				return next(WithUser(ctx, id), req)
			}
		}
		return nil, status.Error(codes.Unauthenticated, "内部请求缺少有效身份")
	})), nil
}
