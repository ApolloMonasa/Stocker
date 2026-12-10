package gateway

import (
	"fmt"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/serviceauth"
)

// Clients 通过双向 TLS 连接本实例的行情服务与策略服务。
type Clients struct {
	MD mdpb.MarketDataServiceClient
	ST stpb.StrategyServiceClient
}

func DialClients(marketDataAddr, strategyAddr string) (*Clients, error) {
	// NewClient 是惰性连接，目标服务未起时首次 RPC 才报错
	mdConn, err := serviceauth.Dial(marketDataAddr, "market-data")
	if err != nil {
		return nil, fmt.Errorf("dial market-data: %w", err)
	}
	stConn, err := serviceauth.Dial(strategyAddr, "strategy")
	if err != nil {
		mdConn.Close()
		return nil, fmt.Errorf("dial strategy: %w", err)
	}
	return &Clients{
		MD: mdpb.NewMarketDataServiceClient(mdConn),
		ST: stpb.NewStrategyServiceClient(stConn),
	}, nil
}
