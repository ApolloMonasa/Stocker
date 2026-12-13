// gateway 服务：对外 HTTP 入口，聚合 market-data 与 strategy 的 gRPC 接口。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"stocker/backend/internal/gateway"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/logger"
	"stocker/backend/pkg/serviceauth"
)

func main() {
	initPKI := flag.Bool("init-pki", false, "初始化本实例的服务凭据后退出")
	flag.Parse()
	if *initPKI {
		if err := serviceauth.Provision(serviceauth.Directory()); err != nil {
			log.Fatal(err)
		}
		return
	}
	logg := logger.New("gateway")
	cfg := config.LoadGateway()

	// 须在 goroutine 启动前固定时区（桌面打包经 TZ_NAME 指定北京时间；未设置则沿用系统时区）
	if err := config.ApplyTimezone(); err != nil {
		log.Fatalf("apply timezone: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	clients, err := gateway.DialClients(cfg.MarketDataAddr, cfg.StrategyAddr)
	if err != nil {
		log.Fatalf("dial internal services: %v", err)
	}

	// 账号体系：网关为用户域的属主，直连 PostgreSQL（users 表读写归网关）
	db, err := database.Open(ctx, logg, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	if err := database.Migrate(ctx, logg, db); err != nil {
		log.Fatalf("run migrations: %v", err)
	}
	listener, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	if err := gateway.RecoverInitialization(db); err != nil {
		log.Fatalf("恢复初始化进度失败: %v", err)
	}

	srv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: gateway.NewRouter(logg, clients, db, cfg.CORSOrigins, cfg.StaticDir, cfg.SecureCookie),
	}

	go func() {
		logg.Info("gateway listening", "addr", cfg.HTTPAddr,
			"market_data", cfg.MarketDataAddr, "strategy", cfg.StrategyAddr)
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
