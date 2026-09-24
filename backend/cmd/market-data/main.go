// market-data 服务：对接公开行情接口（东财为主、新浪兜底），负责抓取与存储。
//
// 常驻模式：go run ./cmd/market-data（gRPC :9091 + 交易日增量 cron）
// 一次性模式：go run ./cmd/market-data -sync <kind>（冷启动与排查用，跑完退出）
//
//	sync kinds: stock_list | indexes | backfill | incremental | financials | factors
//	可选 -codes 600519,000001 限定股票范围
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"
	"google.golang.org/grpc"

	"stocker/backend/internal/marketdata"
	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/internal/marketdata/sync"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/logger"
	pb "stocker/backend/pkg/proto/marketdata/v1"
)

func main() {
	var (
		syncKind = flag.String("sync", "", "一次性同步任务: stock_list|indexes|backfill|incremental|financials")
		codesArg = flag.String("codes", "", "限定股票代码，逗号分隔（可空）")
		quoteArg = flag.String("quote", "", "打印实时行情（新浪源），逗号分隔代码，如 600519,000001")
		begArg   = flag.String("beg", "", "day-factors 起始日期 YYYY-MM-DD")
		endArg   = flag.String("end", "", "day-factors 截止日期（空=至今）")
	)
	flag.Parse()

	logg := logger.New("market-data")
	cfg := config.LoadMarketData()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, logg, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	if err := database.Migrate(ctx, logg, db); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	runner := &sync.Runner{
		DB:  db,
		Src: adapter.NewSource(logg, cfg.RateLimitRPS, cfg.BarsSource, cfg.TushareToken, cfg.TushareQPS),
		Cfg: cfg,
		Log: logg,
	}

	if *syncKind != "" {
		runOneShot(ctx, runner, *syncKind, *codesArg, *begArg, *endArg)
		return
	}

	if *quoteArg != "" {
		rs, ok := runner.Src.(adapter.RealtimeSource)
		if !ok {
			log.Fatalf("当前数据源不支持实时行情")
		}
		codes := strings.Split(*quoteArg, ",")
		quotes, err := rs.RealtimeQuotes(ctx, adapter.MarketOf, codes)
		if err != nil {
			log.Fatalf("实时行情失败: %v", err)
		}
		for _, c := range codes {
			c = strings.TrimSpace(c)
			if q, ok := quotes[c]; ok {
				pct := 0.0
				if q.PrevClose > 0 {
					pct = (q.Price/q.PrevClose - 1) * 100
				}
				log.Printf("%s  现价 %.2f  涨跌 %+0.2f%%  高 %.2f 低 %.2f  成交额 %.0f 元  %s",
					c, q.Price, pct, q.High, q.Low, q.Amount, q.Time)
			}
		}
		return
	}

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.GRPCAddr, err)
	}
	gs := grpc.NewServer()
	pb.RegisterMarketDataServiceServer(gs, marketdata.New(logg, db, cfg))

	startDailyCron(ctx, logg, runner, cfg)

	go func() {
		logg.Info("market-data listening", "addr", cfg.GRPCAddr)
		if err := gs.Serve(lis); err != nil {
			logg.Error("grpc serve error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	gs.GracefulStop()
	logg.Info("market-data stopped")
}

func runOneShot(ctx context.Context, runner *sync.Runner, kind, codesArg, begArg, endArg string) {
	var codes []string
	if codesArg != "" {
		for _, c := range strings.Split(codesArg, ",") {
			if c = strings.TrimSpace(c); c != "" {
				codes = append(codes, c)
			}
		}
	}
	var err error
	switch kind {
	case "stock_list":
		err = runner.SyncStockList(ctx, true)
	case "indexes":
		err = runner.SyncIndexes(ctx)
	case "backfill":
		err = runner.SyncDailyBarsBackfill(ctx, codes)
	case "incremental":
		err = runner.SyncDailyBarsIncremental(ctx, codes)
	case "financials":
		err = runner.SyncFinancials(ctx, codes)
	case "factors":
		err = runner.SyncFactors(ctx, codes)
	case "day-factors":
		err = runner.SyncFactorsByDate(ctx, begArg, endArg)
	default:
		log.Fatalf("未知 -sync 类型: %s", kind)
	}
	if err != nil {
		log.Fatalf("同步失败: %v", err)
	}
}

// startDailyCron 交易日收盘后增量同步（先查交易日历，非交易日跳过）。
func startDailyCron(ctx context.Context, logg interface{ Info(string, ...any) }, runner *sync.Runner, cfg config.MarketData) {
	c := cron.New(cron.WithLocation(time.Local))
	_, err := c.AddFunc(cfg.DailySyncCron, func() {
		if ctx.Err() != nil {
			return
		}
		today := time.Now().Format("2006-01-02")
		if !runner.IsTradeDay(context.Background(), today) {
			logg.Info("skip daily sync: not a trade day", "date", today)
			return
		}
		if err := runner.SyncIndexes(context.Background()); err != nil {
			logg.Info("indexes sync failed", "error", err)
		}
		if err := runner.SyncDailyBarsIncremental(context.Background(), nil); err != nil {
			logg.Info("incremental sync failed", "error", err)
		}
	})
	if err != nil {
		log.Printf("cron add failed: %v", err)
		return
	}
	c.Start()
	go func() {
		<-ctx.Done()
		c.Stop()
	}()
}
