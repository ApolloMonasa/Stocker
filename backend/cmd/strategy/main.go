// strategy 服务：多因子打分、周度推荐生成、绩效跟踪与回测。
//
// 常驻模式：go run ./cmd/strategy（gRPC :9092 + 交易日收盘后的推荐 cron（按周末 / 月末判断）+ 绩效跟踪 cron）
// 一次性模式：go run ./cmd/strategy -run（运行选股策略，周度策略在本周未就绪时回到上周）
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

	"stocker/backend/internal/strategy"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/logger"
	pb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/serviceauth"
)

func main() {
	runOnce := flag.Bool("run", false, "立即生成一次推荐后退出")
	strategyCode := flag.String("strategy", "multi_factor", "策略代码：multi_factor|logreg|gbdt 或社区选股策略（如 low_vol、div_lowvol），见 strategies 表")
	flag.Parse()

	logg := logger.New("strategy")
	cfg := config.LoadStrategy()

	// 须在 goroutine 启动前固定时区（桌面打包经 TZ_NAME 指定北京时间；未设置则沿用系统时区）
	if err := config.ApplyTimezone(); err != nil {
		log.Fatalf("apply timezone: %v", err)
	}

	ctx, stop := signal.NotifyContext(serviceauth.WithSystem(context.Background()), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, logg, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	if err := database.Migrate(ctx, logg, db); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	srv := strategy.New(logg, db, cfg)

	// 把代码内的策略注册表同步进 strategies 表（新增行写默认参数，已有行只刷新展示信息）
	if err := srv.EnsureStrategies(ctx); err != nil {
		log.Fatalf("注册策略: %v", err)
	}

	if *runOnce {
		res, err := srv.RunStrategyInternal(ctx, *strategyCode)
		if err != nil {
			log.Fatalf("运行失败: %v", err)
		}
		log.Printf("完成: week=%s 推荐=%d 只 (run_id=%d, data_date=%s) %s",
			res.Week, res.Recommended, res.RunID, res.DataDate, res.Skipped+res.Note)
		return
	}

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.GRPCAddr, err)
	}
	gs, err := serviceauth.NewServer("strategy", logg)
	if err != nil {
		log.Fatalf("load service identity: %v", err)
	}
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

// startCrons 推荐生成 + 绩效跟踪（均为交易日收盘后）。
// 调度口径见 docs/data-conventions.md 第 3/4 节：推荐生成的 cron 每个交易日都会触发，
// 由 RunDueStrategies 判断当天是否为周末 / 月末——周度策略在其所在周的最后一个交易日运行，
// 月度策略在每月最后一个交易日运行（不一定是周五），非决策日直接跳过。
func startCrons(ctx context.Context, logg *slog.Logger, srv *strategy.Server, cfg config.Strategy) {
	c := cron.New(cron.WithLocation(time.Local))

	if _, err := c.AddFunc(cfg.RunCron, func() {
		if ctx.Err() != nil {
			return
		}
		bgCtx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		defer cancel()
		res, err := srv.RunDueStrategies(bgCtx)
		if err != nil {
			logg.Error("scheduled strategy run failed", "error", err)
			return
		}
		for _, r := range res {
			if r.Skipped != "" {
				logg.Warn("scheduled strategy skipped", "week", r.Week, "recommended", r.Recommended, "detail", r.Skipped)
			} else {
				logg.Info("scheduled strategy run finished", "run_id", r.RunID, "week", r.Week, "recommended", r.Recommended, "note", r.Note)
			}
		}
	}); err != nil {
		log.Printf("add run cron: %v", err)
	}

	if _, err := c.AddFunc(cfg.TrackCron, func() {
		if ctx.Err() != nil {
			return
		}
		bgCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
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
