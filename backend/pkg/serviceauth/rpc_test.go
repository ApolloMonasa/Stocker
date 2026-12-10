package serviceauth

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	pb "stocker/backend/pkg/proto/marketdata/v1"
)

type healthProbe struct {
	pb.UnimplementedMarketDataServiceServer
}

func (healthProbe) HealthCheck(ctx context.Context, _ *pb.HealthCheckRequest) (*pb.HealthCheckResponse, error) {
	return &pb.HealthCheckResponse{Status: Actor(ctx)}, nil
}

func TestServiceIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pki")
	t.Setenv("STOCKER_PKI_DIR", dir)
	if err := Provision(dir); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer("market-data", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	pb.RegisterMarketDataServiceServer(server, healthProbe{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(l)
	defer server.Stop()
	conn, err := Dial(l.Addr().String(), "market-data")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := pb.NewMarketDataServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for label, c := range map[string]context.Context{"42": WithUser(ctx, 42), "system": WithSystem(ctx)} {
		reply, err := client.HealthCheck(c, &pb.HealthCheckRequest{})
		if err != nil || reply.GetStatus() != label {
			t.Fatalf("身份 %s: %v, %v", label, reply, err)
		}
	}
	if _, err := client.HealthCheck(ctx, &pb.HealthCheckRequest{}); err == nil {
		t.Fatal("调用缺少身份")
	}
	roots, err := loadTLS(dir, "market-data")
	if err != nil {
		t.Fatal(err)
	}
	guest, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: roots.RootCAs, ServerName: "market-data", MinVersion: tls.VersionTLS13})))
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	if _, err := pb.NewMarketDataServiceClient(guest).HealthCheck(ctx, &pb.HealthCheckRequest{}); err == nil {
		t.Fatal("内部端口接受了无证书客户端")
	}
}
