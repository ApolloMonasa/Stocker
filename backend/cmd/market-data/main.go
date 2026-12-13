// market-data 服务：对接公开行情接口（东财为主、新浪兜底），负责抓取与存储。
//
// 常驻模式：go run ./cmd/market-data（gRPC :9091 + 交易日增量 cron）
// 一次性模式：go run ./cmd/market-data -sync <kind>（冷启动与排查用，跑完退出）
//
//	sync kinds: stock_list | indexes | backfill | incremental | financials | factors | day-factors
//	            | bydate（按日全市场行情 + 链式重算复权因子，-beg/-end 可选）
//	            | etf（ETF 标的池日线） | basics（每日指标：股息率 / 市值；-count N = 本次最多调用 N 次补历史决策日）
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

	"stocker/backend/internal/marketdata"
	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/internal/marketdata/sync"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/logger"
	pb "stocker/backend/pkg/proto/marketdata/v1"
	"stocker/backend/pkg/serviceauth"
)

func main() {
	var (
		syncKind = flag.String("sync", "", "一次性同步任务: stock_list|indexes|backfill|incremental|financials|factors|day-factors|bydate|etf|basics")
		countArg = flag.Int("count", 0, "basics 本次最多调用的次数（0 = 只保证最新交易日的截面；Tushare 限 1 次/小时、5 次/天）")
		codesArg = flag.String("codes", "", "限定股票代码，逗号分隔（可空）")
		quoteArg = flag.String("quote", "", "打印实时行情（新浪源），逗号分隔代码，如 600519,000001")
		begArg   = flag.String("beg", "", "day-factors 起始日期 YYYY-MM-DD")
		endArg   = flag.String("end", "", "day-factors 截止日期（空=至今）")
	)
	flag.Parse()

	logg := logger.New("market-data")
	cfg := config.LoadMarketData()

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

	runner := &sync.Runner{DB: db, Cfg: cfg, Log: logg}
	if err := runner.LoadSource(); err != nil {
		log.Fatalf("加载行情配置失败: %v", err)
	}

	if *syncKind != "" {
		runOneShot(ctx, runner, *syncKind, *codesArg, *begArg, *endArg, *countArg)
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
	gs, err := serviceauth.NewServer("market-data", logg)
	if err != nil {
		log.Fatalf("load service identity: %v", err)
	}
	pb.RegisterMarketDataServiceServer(gs, marketdata.New(runner))
	if err := runner.PrepareService(ctx); err != nil {
		log.Fatalf("恢复行情服务状态失败: %v", err)
	}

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

func runOneShot(ctx context.Context, runner *sync.Runner, kind, codesArg, begArg, endArg string, countArg int) {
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
		err = runner.StockList(true).Run(ctx)
	case "indexes":
		err = runner.Indexes().Run(ctx)
	case "backfill":
		err = runner.DailyBarsBackfill(codes).Run(ctx)
	case "incremental":
		err = runner.DailyBarsIncremental(codes).Run(ctx)
	case "financials":
		err = runner.Financials(codes).Run(ctx)
	case "factors":
		err = runner.Factors(codes).Run(ctx)
	case "day-factors":
		err = runner.FactorsByDate(begArg, endArg).Run(ctx)
	case "bydate":
		err = runner.DailyByDate(begArg, endArg).Run(ctx)
	case "etf":
		err = runner.EtfBars().Run(ctx)
	case "basics":
		err = runner.Basics(countArg, begArg).Run(ctx)
	default:
		log.Fatalf("未知 -sync 类型: %s", kind)
	}
	if err != nil {
		log.Fatalf("同步失败: %v", err)
	}
}

// startDailyCron 定时任务：交易日收盘后增量同步；每日指标每半小时"滴灌"一次。
// cron 表达式为 5 字段（分 时 日 月 周），按本地时区（桌面版注入为北京时间）解释。
func startDailyCron(ctx context.Context, logg interface{ Info(string, ...any) }, runner *sync.Runner, cfg config.MarketData) {
	c := cron.New(cron.WithLocation(time.Local))
	_, err := c.AddFunc(cfg.DailySyncCron, func() {
		if ctx.Err() != nil {
			return
		}
		today := time.Now().Format("2006-01-02")
		if !runner.IsTradeDay(ctx, today) {
			logg.Info("skip daily sync: not a trade day", "date", today)
			return
		}
		if err := runner.Indexes().Run(ctx); err != nil {
			logg.Info("indexes sync failed", "error", err)
		}
		if err := runner.DailyBarsIncremental(nil).Run(ctx); err != nil {
			logg.Info("incremental sync failed", "error", err)
		}
	})
	if err != nil {
		log.Printf("cron add failed: %v", err)
		return
	}
	// 每日指标（股息率 / 市值）：红利、小市值、高增长策略用。Tushare 对这个接口限 1 次/小时、5 次/天，
	// 所以不是"每天同步一次"而是每半小时检查一次——先保证最新交易日的截面，再用富余的额度补一个历史决策日
	// （周末也在补）。没配 Tushare token、没有该取的日期或额度不够时任务静默返回，不留运行记录。
	// 页面可随时启用/移除 Token，任务在执行时判断配置。
	if _, err := c.AddFunc(cfg.BasicsSyncCron, func() {
		if ctx.Err() != nil {
			return
		}
		if err := runner.SyncBasicsDrip(ctx); err != nil {
			logg.Info("basics sync failed", "error", err)
		}
	}); err != nil {
		log.Printf("cron add basics failed: %v", err)
	}
	// 启动后也滴灌一次：桌面版只在应用开着时才有定时任务，刚打开就该把能取的取了
	time.AfterFunc(2*time.Minute, func() {
		if ctx.Err() != nil {
			return
		}
		if err := runner.SyncBasicsDrip(ctx); err != nil {
			logg.Info("basics sync failed", "error", err)
		}
	})
	// 财务指标：数据过期了才刷新（上一次成功同步超过 FinancialSyncDays 天）。每天三次检查，一个季度最多真正抓一次；
	// 财务没有别的定时任务，财报季过后不重新同步的话，估值 / 成长类策略就一直用着上一期的财报。
	refreshFinancials := func() {
		if ctx.Err() != nil {
			return
		}
		ran, err := runner.SyncFinancialsIfStale(ctx, cfg.FinancialSyncDays)
		switch {
		case err != nil:
			logg.Info("financials refresh failed", "error", err)
		case ran:
			logg.Info("financials refresh started: data was stale", "stale_days", cfg.FinancialSyncDays)
		}
	}
	if _, err := c.AddFunc(cfg.FinancialSyncCron, refreshFinancials); err != nil {
		log.Printf("cron add financials failed: %v", err)
	}
	time.AfterFunc(5*time.Minute, refreshFinancials) // 启动后也查一次（桌面版只在应用开着时才有定时任务）
	c.Start()
	go func() {
		<-ctx.Done()
		c.Stop()
	}()
}
