package gateway

import (
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
)

// Clients 封装对内部微服务的 gRPC 客户端。gateway 不直连数据库，
// 所有数据均经 market-data / strategy 服务获取（边界规则见 AGENTS.md）。
type Clients struct {
	MD mdpb.MarketDataServiceClient
	ST stpb.StrategyServiceClient
}

func DialClients(marketDataAddr, strategyAddr string) (*Clients, error) {
	// NewClient 是惰性连接，目标服务未起时首次 RPC 才报错
	mdConn, err := grpc.NewClient(marketDataAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("dial market-data: %w", err)
	}
	stConn, err := grpc.NewClient(strategyAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("dial strategy: %w", err)
	}
	return &Clients{
		MD: mdpb.NewMarketDataServiceClient(mdConn),
		ST: stpb.NewStrategyServiceClient(stConn),
	}, nil
}
