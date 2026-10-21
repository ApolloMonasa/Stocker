// Package config 从环境变量（可选 .env）加载各服务配置，全部提供默认值，零配置可本地启动。
package config

import (
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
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
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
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
}

func commonFromEnv() Common {
	return Common{
		DatabaseURL:    getenv("DATABASE_URL", "postgres://stocker:stocker@localhost:5432/stocker?sslmode=disable"),
		MarketDataAddr: getenv("MARKET_DATA_GRPC_ADDR", "localhost:9091"),
		StrategyAddr:   getenv("STRATEGY_GRPC_ADDR", "localhost:9092"),
	}
}

// Gateway 是 gateway 服务配置。
type Gateway struct {
	Common
	HTTPAddr    string
	CORSOrigins []string
	StaticDir   string // 前端静态文件目录（生产模式托管；空 = 关闭）
	AdminToken  string // /admin 接口令牌（空 = 不鉴权，仅建议本地开发留空；公网部署务必设置）
}

func LoadGateway() Gateway {
	return Gateway{
		Common:      commonFromEnv(),
		HTTPAddr:    getenv("GATEWAY_HTTP_ADDR", ":8080"),
		CORSOrigins: getenvSlice("CORS_ORIGINS", []string{"http://localhost:5173"}),
		StaticDir:   getenv("GATEWAY_STATIC_DIR", ""),
		AdminToken:  getenv("ADMIN_TOKEN", ""),
	}
}

// MarketData 是 market-data 服务配置。
type MarketData struct {
	Common
	GRPCAddr      string
	RateLimitRPS  float64 // 对外部行情接口的每秒请求数上限
	SyncBatchSize int     // 回填时每批股票数
	HistoryYears  int     // 冷启动回填年数
	IncludeSTAR   bool    // 科创板
	IncludeBSE    bool    // 北交所
	DailySyncCron string  // 交易日增量同步
	BarsSource    string  // K线数据源：eastmoney（默认）| tencent | sina | auto
	TushareToken  string  // Tushare Pro token（官方接口，免 IP 封锁）
	TushareQPS    float64 // Tushare 专属限速（免费档 50 次/分钟 ≈ 0.8）
}

func LoadMarketData() MarketData {
	return MarketData{
		Common:        commonFromEnv(),
		GRPCAddr:      getenv("MARKET_DATA_GRPC_ADDR", ":9091"),
		RateLimitRPS:  getenvFloat("RATE_LIMIT_RPS", 4),
		SyncBatchSize: getenvInt("SYNC_BATCH_SIZE", 50),
		HistoryYears:  getenvInt("HISTORY_YEARS", 5),
		IncludeSTAR:   getenvBool("INCLUDE_STAR", false),
		IncludeBSE:    getenvBool("INCLUDE_BSE", false),
		DailySyncCron: getenv("DAILY_SYNC_CRON", "0 17 * * 1-5"),
		BarsSource:    getenv("BARS_SOURCE", "eastmoney"),
		TushareToken:  getenv("TUSHARE_TOKEN", ""),
		TushareQPS:    getenvFloat("TUSHARE_QPS", 0.8),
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
		Common:       commonFromEnv(),
		GRPCAddr:     getenv("STRATEGY_GRPC_ADDR", ":9092"),
		RunCron:      getenv("STRATEGY_RUN_CRON", "0 18 * * 5"),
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
