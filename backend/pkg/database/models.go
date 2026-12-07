package database

import (
	"time"

	"gorm.io/datatypes"
)

// User 账户。Name 即用户名（唯一）；PasswordHash 为 bcrypt 散列，
// 空串 = 不可登录的系统默认用户（id=1）。
type User struct {
	ID           int64  `gorm:"primaryKey"`
	Name         string `gorm:"size:64;uniqueIndex"`
	PasswordHash string
	CreatedAt    time.Time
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
	// PreClose 昨收（除权后口径）。adj(t) = adj(prev) × close(prev) / pre_close(t)，
	// 由按日行情同步（Tushare daily）写入；逐股源无此列时为 0，因子沿用 hfq/raw 推导。
	PreClose float64 `gorm:"default:0"`
}

func (DailyBar) TableName() string { return "daily_bars" }

// EtfBar 场内基金日线（不复权）。ETF 分红不频繁，择时 / 轮动 / 配置类策略直接用不复权价；
// 表中 amount 为成交额（腾讯源无此列时按 close × volume 近似）。
type EtfBar struct {
	EtfCode   string `gorm:"primaryKey;size:16"`
	TradeDate string `gorm:"primaryKey;size:10"`
	Open      float64
	High      float64
	Low       float64
	Close     float64
	Volume    int64   // 股
	Amount    float64 // 元
	// 复权因子 = 前复权收盘 ÷ 不复权收盘（份额拆分、分红时跳变；最新一天约为 1）；0 = 还不知道。
	// 行情是不复权的，ETF 策略的回测与信号在读取时换算成前复权价。
	AdjFactor float64 `gorm:"column:adj_factor"`
}

func (EtfBar) TableName() string { return "etf_bars" }

// StockBasic 每日指标截面（Tushare daily_basic）。股息率、市值在决策日取"当时最近的截面"，
// 用于红利与小市值类策略；PE/PB 这里仅作展示，因子层的估值仍用当时价格 + eps/bps 推导。
type StockBasic struct {
	StockCode    string `gorm:"primaryKey;size:16"`
	TradeDate    string `gorm:"primaryKey;size:10"`
	Close        float64
	PETtm        float64 `gorm:"column:pe_ttm"`
	PB           float64 `gorm:"column:pb"`
	DVRatio      float64 `gorm:"column:dv_ratio"`      // 股息率 %（宣告口径）
	DVTtm        float64 `gorm:"column:dv_ttm"`        // 股息率 TTM %
	TotalShare   float64 `gorm:"column:total_share"`   // 股
	FloatShare   float64 `gorm:"column:float_share"`   // 股
	TotalMV      float64 `gorm:"column:total_mv"`      // 元
	CircMV       float64 `gorm:"column:circ_mv"`       // 流通市值（元）
	TurnoverRate float64 `gorm:"column:turnover_rate"` // %
}

func (StockBasic) TableName() string { return "stock_basics" }

// StockBasicDay 每日指标某个截面日期的进度：行数与是否取完。
type StockBasicDay struct {
	TradeDate string    `gorm:"primaryKey;size:10"`
	Rows      int       // 已入库行数
	Complete  bool      // 是否已取完（单次调用最多 6000 行，超出时要分多次）
	FetchedAt time.Time `gorm:"column:fetched_at"`
}

func (StockBasicDay) TableName() string { return "stock_basic_days" }

// ApiCall 外部接口的一次调用（含被限频拒绝的），按最近 24 小时统计每日额度。
type ApiCall struct {
	ID       int64     `gorm:"primaryKey"`
	ApiName  string    `gorm:"size:32;index:idx_api_calls_api_time"`
	CalledAt time.Time `gorm:"column:called_at;index:idx_api_calls_api_time"`
}

func (ApiCall) TableName() string { return "api_calls" }

// ApiBackoff 某个接口被限频后的退避期限：到 Until 之前不再调用。
type ApiBackoff struct {
	ApiName string    `gorm:"primaryKey;size:32"`
	Until   time.Time `gorm:"column:until_at"`
	Reason  string
}

func (ApiBackoff) TableName() string { return "api_backoffs" }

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

// Strategy 策略注册表。Code 唯一；Kind 区分运行方式：
//
//	stock   选股类：周度 / 月度决策日生成推荐列表，进 recommendations 与绩效跟踪
//	etf     ETF 择时 / 轮动 / 配置 / 网格类：日频信号，不进周度推荐
//	event   事件类（涨停监测）：只提供当日名单与回测，不生成推荐
type Strategy struct {
	ID      int64          `gorm:"primaryKey"`
	Code    string         `gorm:"size:64;uniqueIndex"`
	Name    string         `gorm:"size:128"`
	Params  datatypes.JSON // 因子权重、TopN 等参数
	Enabled bool           `gorm:"default:true"`
	// 以下为注册表的展示与调度信息（由代码内的注册表 upsert，见 strategy.EnsureStrategies）
	Kind        string `gorm:"size:16;default:stock"`  // stock | etf | event
	Category    string `gorm:"size:32"`                // factor 因子模型 / ml 机器学习 / pick 社区选股 / dividend 红利 / timing 择时 ...
	Rebalance   string `gorm:"size:16;default:weekly"` // weekly | monthly | daily
	Description string `gorm:"size:512"`
	Source      string `gorm:"size:256"` // 策略出处
	Rule        string `gorm:"size:512"` // 规则一句话
	Risk        string `gorm:"size:512"` // 已知风险与回测提示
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
