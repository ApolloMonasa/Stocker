// Package config 从环境变量（可选 .env）加载各服务配置，全部提供默认值，零配置可本地启动。
package config

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"stocker/backend/pkg/quota"
)

func loadDotenv() {
	// 依次尝试仓库根目录与服务目录（服务通常在 backend/ 下启动）。
	// godotenv 不覆盖已存在的环境变量，重复调用安全。
	for _, p := range []string{".env", "../.env", "../../.env"} {
		if err := godotenv.Load(p); err == nil {
			return
		}
	}
}

func init() { loadDotenv() }

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		// 旧模板里的空值（如 TUSHARE_TOKEN=   # 说明）会被 godotenv 解析成整段注释。
		// 仅处理那三项可选配置，其他变量可能合法地以 # 开头。
		if (key == "TUSHARE_TOKEN" || key == "CORS_ORIGINS" || key == "GATEWAY_STATIC_DIR") && strings.HasPrefix(v, "#") {
			return def
		}
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

func getenvFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return def
}

func getenvBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			return b
		}
	}
	return def
}

func getenvSlice(key string, def []string) []string {
	if v := getenv(key, ""); v != "" {
		parts := strings.Split(v, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	return def
}

// Common 是三个服务共享的连接配置。
type Common struct {
	DatabaseURL    string
	MarketDataAddr string
	StrategyAddr   string

	// 每日指标接口（Tushare daily_basic）的调用限制，免费档为每天 5 次（滚动 24 小时）、每小时 1 次。
	// market-data 据此记账放行，strategy 据此在页面上展示进度。
	BasicsMaxPerDay      int
	BasicsMinIntervalMin int

	// 是否配置了 TUSHARE_TOKEN（只看有没有、不读值——token 本身只有 market-data 用，判定口径与它一致）。
	// strategy 据此区分"没配 token"与"配了 token、还在等接口额度"两种提示。
	BasicsEnabled bool
}

func commonFromEnv() Common {
	return Common{
		DatabaseURL:          getenv("DATABASE_URL", "postgres://stocker:stocker@localhost:5432/stocker?sslmode=disable"),
		MarketDataAddr:       getenv("MARKET_DATA_GRPC_ADDR", "localhost:9091"),
		StrategyAddr:         getenv("STRATEGY_GRPC_ADDR", "localhost:9092"),
		BasicsMaxPerDay:      getenvInt("BASICS_MAX_PER_DAY", 5),
		BasicsMinIntervalMin: getenvInt("BASICS_MIN_INTERVAL_MIN", 61),
		BasicsEnabled:        getenv("TUSHARE_TOKEN", "") != "",
	}
}

// BasicsQuota 每日指标接口的调用限制（非法取值回落到免费档默认）。
func (c Common) BasicsQuota() quota.Limits {
	return quota.Limits{MaxPerDay: c.BasicsMaxPerDay, MinInterval: time.Duration(c.BasicsMinIntervalMin) * time.Minute}.Normalized()
}

// Gateway 是 gateway 服务配置。
type Gateway struct {
	Common
	HTTPAddr     string
	CORSOrigins  []string
	StaticDir    string // 前端静态文件目录（生产模式托管；空 = 关闭）
	SecureCookie bool
}

func LoadGateway() Gateway {
	return Gateway{
		Common:       commonFromEnv(),
		HTTPAddr:     getenv("GATEWAY_HTTP_ADDR", ":8080"),
		CORSOrigins:  getenvSlice("CORS_ORIGINS", nil),
		StaticDir:    getenv("GATEWAY_STATIC_DIR", ""),
		SecureCookie: getenvBool("SESSION_COOKIE_SECURE", false),
	}
}

// MarketData 是 market-data 服务配置。
type MarketData struct {
	Common
	GRPCAddr       string
	RateLimitRPS   float64 // 对外部行情接口的每秒请求数上限
	SyncBatchSize  int     // 回填时每批股票数
	HistoryYears   int     // 冷启动回填年数
	IncludeSTAR    bool    // 科创板
	IncludeBSE     bool    // 北交所
	DailySyncCron  string  // 交易日增量同步
	BasicsSyncCron string  // 每日指标（股息率 / 市值）的滴灌任务；5 字段 cron（分 时 日 月 周）
	BarsSource     string  // K 线数据源：eastmoney | tencent | sina | auto（默认）
	TushareToken   string  // 由环境变量管理的 Tushare Pro Token
	TushareQPS     float64 // Tushare 专属限速（免费档 50 次/分钟 ≈ 0.8）
	// FinancialPeriods 每只股票抓多少期（季度）财务指标。五年行情 + TTM 要用到决策日前 4 期，所以要 28 期左右；
	// 以前固定 12 期，基本面类策略只能回测近三年。每只股票仍是一次调用，多抓几期不多花额度。
	FinancialPeriods int
	// FinancialSyncCron 财务指标的刷新检查（5 字段 cron）：上一次成功同步距今超过 FinancialSyncDays 天才真正抓取，
	// 所以只是检查的话不产生任何调用。财务没有别的定时任务，财报季过后全靠它刷新。
	FinancialSyncCron string
	FinancialSyncDays int
}

func LoadMarketData() MarketData {
	return MarketData{
		Common:         commonFromEnv(),
		GRPCAddr:       getenv("MARKET_DATA_GRPC_ADDR", ":9091"),
		RateLimitRPS:   getenvFloat("RATE_LIMIT_RPS", 3),
		SyncBatchSize:  getenvInt("SYNC_BATCH_SIZE", 50),
		HistoryYears:   getenvInt("HISTORY_YEARS", 5),
		IncludeSTAR:    getenvBool("INCLUDE_STAR", false),
		IncludeBSE:     getenvBool("INCLUDE_BSE", false),
		DailySyncCron:  getenv("DAILY_SYNC_CRON", "0 17 * * 1-5"),
		BasicsSyncCron: getenv("BASICS_SYNC_CRON", "20,50 9-23 * * *"),
		BarsSource:     getenv("BARS_SOURCE", "auto"),
		TushareToken:   getenv("TUSHARE_TOKEN", ""),
		TushareQPS:     getenvFloat("TUSHARE_QPS", 0.8),

		FinancialPeriods: getenvInt("FINANCIAL_PERIODS", 28),

		FinancialSyncCron: getenv("FINANCIAL_SYNC_CRON", "30 10,15,21 * * *"),
		FinancialSyncDays: getenvInt("FINANCIAL_SYNC_DAYS", 30),
	}
}

// Strategy 是 strategy 服务配置。
type Strategy struct {
	Common
	GRPCAddr     string
	RunCron      string  // 周度推荐生成
	TrackCron    string  // 绩效跟踪
	IncludeSTAR  bool    // 股票池是否含科创板
	IncludeBSE   bool    // 股票池是否含北交所
	DefaultTopN  int     // 默认持仓数
	IndustryCap  int     // 单行业数量上限
	MinListDays  int     // 上市天数下限
	MinAvgAmount float64 // 近 20 日日均成交额下限（元）
	FeeBps       float64 // 回测单边费率（万分之）
	RFAnnual     float64 // 组合优化用的年化无风险利率
}

func LoadStrategy() Strategy {
	return Strategy{
		Common:   commonFromEnv(),
		GRPCAddr: getenv("STRATEGY_GRPC_ADDR", ":9092"),
		// 每个交易日 18:00 触发，由策略服务判断当天是否为周末 / 月末（月度策略的决策日不一定是周五）。
		// 20:00、22:00 再各试一次：行情同步在 18:00 前没完成的话，当天的决策日推荐当晚还能补上（同一周只生成一次，重复触发是空操作）
		RunCron:      getenv("STRATEGY_RUN_CRON", "0 18,20,22 * * 1-5"),
		TrackCron:    getenv("TRACK_CRON", "0 18 * * 1-5"),
		IncludeSTAR:  getenvBool("INCLUDE_STAR", false),
		IncludeBSE:   getenvBool("INCLUDE_BSE", false),
		DefaultTopN:  getenvInt("DEFAULT_TOP_N", 10),
		IndustryCap:  getenvInt("INDUSTRY_CAP", 3),
		MinListDays:  getenvInt("MIN_LIST_DAYS", 365),
		MinAvgAmount: getenvFloat("MIN_AVG_AMOUNT", 30_000_000),
		FeeBps:       getenvFloat("FEE_BPS", 5),
		RFAnnual:     getenvFloat("RF_ANNUAL", 0.015),
	}
}
