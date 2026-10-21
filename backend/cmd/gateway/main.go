// gateway 服务：对外 HTTP 入口，聚合 market-data 与 strategy 的 gRPC 接口。
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"stocker/backend/internal/gateway"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/logger"
)

func main() {
	logg := logger.New("gateway")
	cfg := config.LoadGateway()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	clients, err := gateway.DialClients(cfg.MarketDataAddr, cfg.StrategyAddr)
	if err != nil {
		log.Fatalf("dial internal services: %v", err)
	}

	srv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: gateway.NewRouter(logg, clients, cfg.CORSOrigins, cfg.StaticDir, cfg.AdminToken),
	}

	go func() {
		logg.Info("gateway listening", "addr", cfg.HTTPAddr,
			"market_data", cfg.MarketDataAddr, "strategy", cfg.StrategyAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logg.Error("http server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	logg.Info("gateway stopped")
}
