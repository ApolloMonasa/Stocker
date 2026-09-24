package database

import (
	"time"

	"gorm.io/datatypes"
)

// User 账户体系预留；v1 仅一条 id=1 的默认个人用户。
type User struct {
	ID        int64 `gorm:"primaryKey"`
	Name      string
	CreatedAt time.Time
}

// Stock 股票基础信息。
type Stock struct {
	Code      string `gorm:"primaryKey;size:16"` // 6 位代码，如 600519
	Name      string `gorm:"size:32"`
	Exchange  string `gorm:"size:8;index"` // SH / SZ / BJ
	Industry  string `gorm:"size:64"`
	ListDate  string `gorm:"size:10"` // YYYY-MM-DD
	IsST      bool
	Delisted  bool
	UpdatedAt time.Time
}

// DailyBar 个股日线。存不复权 OHLC；前复权价 = 原始价 × AdjFactor，
// 口径见 docs/data-conventions.md，除权后无需重抓历史。
type DailyBar struct {
	StockCode string `gorm:"primaryKey;size:16"`
	TradeDate string `gorm:"primaryKey;size:10"`
	Open      float64
	High      float64
	Low       float64
	Close     float64
	Volume    int64   // 股
	Amount    float64 // 元
	AdjFactor float64 `gorm:"default:1"`
}

func (DailyBar) TableName() string { return "daily_bars" }

// IndexBar 指数日线（指数无复权概念）。
type IndexBar struct {
	IndexCode string `gorm:"primaryKey;size:16"`
	TradeDate string `gorm:"primaryKey;size:10"`
	Open      float64
	High      float64
	Low       float64
	Close     float64
	Volume    int64
	Amount    float64
}

func (IndexBar) TableName() string { return "index_bars" }

// TradeCalendar 交易日历，由上证指数全量日线生成。
type TradeCalendar struct {
	Date   string `gorm:"primaryKey;size:10"`
	IsOpen bool
}

func (TradeCalendar) TableName() string { return "trade_calendar" }

// FinancialMetric 财务指标快照。因子与回测必须按 AnnounceDate 对齐取
// “当时可知”的数据，避免前视偏差（如一季报最晚 4 月底公布）。
// PE/PB 不落库（依赖价格会失真），存 eps/bps，由因子层用当时价格推导。
type FinancialMetric struct {
	ID           int64   `gorm:"primaryKey"`
	StockCode    string  `gorm:"size:16;uniqueIndex:uq_fin_code_period,priority:1"`
	ReportPeriod string  `gorm:"size:10;uniqueIndex:uq_fin_code_period,priority:2"` // 报告期，如 2025-06-30
	AnnounceDate string  `gorm:"size:10;index"`                                     // 公告日 YYYY-MM-DD
	EPS          float64 // 基本每股收益（元）
	BPS          float64 // 每股净资产（元）
	ROE          float64 // 百分数
	RevenueYoY   float64 `gorm:"column:revenue_yoy"` // 百分数
	ProfitYoY    float64 `gorm:"column:profit_yoy"`  // 百分数
	GrossMargin  float64 // 百分数
}

func (FinancialMetric) TableName() string { return "financial_metrics" }

// Strategy 策略注册表；v1 仅 code=multi_factor 一条。
type Strategy struct {
	ID      int64          `gorm:"primaryKey"`
	Code    string         `gorm:"size:64;uniqueIndex"`
	Name    string         `gorm:"size:128"`
	Params  datatypes.JSON // 因子权重、TopN 等参数
	Enabled bool           `gorm:"default:true"`
}

func (Strategy) TableName() string { return "strategies" }

// SyncRun market-data 域的同步任务记录。
type SyncRun struct {
	ID         int64          `gorm:"primaryKey"`
	Kind       string         `gorm:"size:32;index"` // stock_list / daily_bars / financials / indexes
	Status     string         `gorm:"size:16"`       // running / success / failed
	Detail     datatypes.JSON // 统计或错误摘要
	StartedAt  time.Time
	FinishedAt *time.Time
}

func (SyncRun) TableName() string { return "sync_runs" }

// StrategyRun 策略运行记录。
type StrategyRun struct {
	ID         int64  `gorm:"primaryKey"`
	StrategyID int64  `gorm:"index"`
	Week       string `gorm:"size:10;index"` // 如 2026-W38
	Status     string `gorm:"size:16"`
	Detail     datatypes.JSON
	StartedAt  time.Time
	FinishedAt *time.Time
}

func (StrategyRun) TableName() string { return "strategy_runs" }

// Recommendation 周度推荐。PriceAtRec 为推荐日收盘（前复权，展示用）；
// BuyPrice 为下一交易日开盘（前复权），是绩效跟踪与回测的买入基准。
type Recommendation struct {
	ID         int64  `gorm:"primaryKey"`
	RunID      int64  `gorm:"index"`
	StrategyID int64  `gorm:"uniqueIndex:uq_rec_week_strategy_stock,priority:2"`
	Week       string `gorm:"size:10;uniqueIndex:uq_rec_week_strategy_stock,priority:1"`
	StockCode  string `gorm:"size:16;uniqueIndex:uq_rec_week_strategy_stock,priority:3"`
	UserID     int64  `gorm:"default:1"` // 账户体系预留
	Score      float64
	Factors    datatypes.JSON
	PriceAtRec float64
	BuyPrice   float64
	Ret1W      *float64 `gorm:"column:ret_1w"` // 百分数，绩效跟踪任务回填
	Ret1M      *float64 `gorm:"column:ret_1m"`
	RetToDate  *float64
	CreatedAt  time.Time
}

func (Recommendation) TableName() string { return "recommendations" }
