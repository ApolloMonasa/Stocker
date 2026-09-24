// strategy 服务：多因子打分、周度推荐生成、绩效跟踪与回测。
//
// 常驻模式：go run ./cmd/strategy（gRPC :9092 + 周五收盘后推荐 cron + 交易日绩效跟踪 cron）
// 一次性模式：go run ./cmd/strategy -run（立即生成本周推荐，跑完退出，测试用）
package main

import (
	"context"
	"flag"
	"log"
	"log/slog"
	"net"
	"os/signal"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"
	"google.golang.org/grpc"

	"stocker/backend/internal/strategy"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/logger"
	pb "stocker/backend/pkg/proto/strategy/v1"
)

func main() {
	runOnce := flag.Bool("run", false, "立即生成一次推荐后退出")
	strategyCode := flag.String("strategy", "multi_factor", "策略: multi_factor|logreg|gbdt")
	flag.Parse()

	logg := logger.New("strategy")
	cfg := config.LoadStrategy()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, logg, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	if err := database.Migrate(ctx, logg, db); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	srv := strategy.New(logg, db, cfg)

	if *runOnce {
		res, err := srv.RunStrategyInternal(ctx, *strategyCode)
		if err != nil {
			log.Fatalf("运行失败: %v", err)
		}
		log.Printf("完成: week=%s 推荐=%d 只 (run_id=%d, data_date=%s) %s",
			res.Week, res.Recommended, res.RunID, res.DataDate, res.Skipped)
		return
	}

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.GRPCAddr, err)
	}
	gs := grpc.NewServer()
	pb.RegisterStrategyServiceServer(gs, srv)

	startCrons(ctx, logg, srv, cfg)

	go func() {
		logg.Info("strategy listening", "addr", cfg.GRPCAddr)
		if err := gs.Serve(lis); err != nil {
			logg.Error("grpc serve error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	gs.GracefulStop()
	logg.Info("strategy stopped")
}

// startCrons 周度推荐（周五收盘后）+ 绩效跟踪（交易日收盘后）。
// 调度口径见 docs/data-conventions.md 第 3/4 节。
func startCrons(ctx context.Context, logg *slog.Logger, srv *strategy.Server, cfg config.Strategy) {
	c := cron.New(cron.WithLocation(time.Local))

	if _, err := c.AddFunc(cfg.RunCron, func() {
		if ctx.Err() != nil {
			return
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := srv.RunStrategyInternal(bgCtx, "multi_factor"); err != nil {
			logg.Error("scheduled strategy run failed", "error", err)
		}
	}); err != nil {
		log.Printf("add run cron: %v", err)
	}

	if _, err := c.AddFunc(cfg.TrackCron, func() {
		if ctx.Err() != nil {
			return
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := srv.TrackRecommendationsNow(bgCtx); err != nil {
			logg.Error("scheduled track failed", "error", err)
		}
	}); err != nil {
		log.Printf("add track cron: %v", err)
	}

	c.Start()
	go func() {
		<-ctx.Done()
		c.Stop()
	}()
}
