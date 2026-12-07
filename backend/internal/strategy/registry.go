package strategy

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/etfs"
)

// 策略注册表：代码内定义全部策略的元数据与运行方式，启动时 upsert 进 strategies 表。
// 三类运行方式（Strategy.Kind）：
//
//	stock  选股类——周度 / 月度决策日生成推荐列表，进 recommendations 与绩效跟踪（community.go）
//	etf    ETF 择时 / 轮动 / 配置 / 网格——日频信号，不进周度推荐（etfstrategies.go）
//	event  事件类（涨停监测）——只提供当日名单与回测，不生成推荐（limitup.go）
//
// Risk 字段里的「实测」均指 2026-10-08 开盘 ~ 2026-12-02 收盘的同口径离线回测
//（同一窗口沪深 300 为 -6.4%），只代表那一段下跌市，不是长期收益的承诺。
// 「近三年 / 近五年」是 2026-12-07 用「策略回测」页跑的长样本（同期沪深 300 近三年 +18.0%、近五年 -18.1%；
// 明细与数据范围见 docs/data-conventions.md 第 8.5 节）：只靠两个月分不清"策略不行"还是"这段行情不行"。
// 产品内回测（「策略回测」页）与离线回测相差较大的策略（均线多头、MACD 金叉），文案里同时写明「产品内复测」的数字与原因。

// 调仓频率。
const (
	RebalanceWeekly  = "weekly"
	RebalanceMonthly = "monthly"
	RebalanceDaily   = "daily"
)

// MetricDef 推荐明细里展示的一个指标（Factors JSON 的键）。
type MetricDef struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Unit  string `json:"unit"` // "%" | "亿" | "日" | ""（原值）
}

// StockStrategyDef 选股类策略定义。
type StockStrategyDef struct {
	Code     string
	Name     string
	Category string // pick 社区选股 / dividend 红利
	Source   string
	Rule     string
	Risk     string

	Rebalance   string // weekly | monthly
	Scheduled   bool   // 是否随定时任务自动运行（ML 策略训练耗时，保持手动）
	NeedsBasics bool   // 依赖每日指标截面（股息率 / 市值）
	Params      string // strategies.params（新建时写入；已有行不覆盖）

	Metrics []MetricDef // 推荐明细展示的指标
	Primary string      // 列表里直接展示的那个指标（Metrics 之一）

	// score 在决策日的全市场数据上选股。返回的候选已按优先顺序排好。
	score func(sc *scoreCtx, topN int) []Candidate
}

// 策略类别（注册表 Category 列，前端按它分组）。
const (
	CatFactor   = "factor"   // 因子模型
	CatML       = "ml"       // 机器学习
	CatPick     = "pick"     // 社区选股
	CatDividend = "dividend" // 红利
	CatTiming   = "timing"   // 择时
	CatRotation = "rotation" // 轮动
	CatAlloc    = "alloc"    // 配置
	CatGrid     = "grid"     // 网格
	CatEvent    = "event"    // 事件
)

// CategoryLabel 类别中文名。
var CategoryLabel = map[string]string{
	CatFactor: "因子模型", CatML: "机器学习", CatPick: "社区选股", CatDividend: "红利",
	CatTiming: "择时", CatRotation: "轮动", CatAlloc: "配置", CatGrid: "网格", CatEvent: "事件",
}

// researchNote 各策略近两个月实测结果的统一说明，拼在风险提示后面。
const researchNote = "（「实测」为 2026-10-08 ~ 12-02 的同口径回测，同期沪深 300 为 -6.4%，只代表这一段下跌市）"

func pctMetric(key, label string) MetricDef { return MetricDef{Key: key, Label: label, Unit: "%"} }
func rawMetric(key, label string) MetricDef { return MetricDef{Key: key, Label: label} }
func yiMetric(key, label string) MetricDef  { return MetricDef{Key: key, Label: label, Unit: "亿"} }

// stockStrategies 选股类策略注册表。顺序即前端分组内的展示顺序（由优到劣按实测收益排列）。
var stockStrategies = []StockStrategyDef{
	{
		Code: "div_lowvol", Name: "红利低波选股", Category: CatDividend,
		Source:    "雪球热门的红利低波策略（中证红利低波指数的选股版）",
		Rule:      "月末取股息率（TTM）最高的 50 只，按 60 日波动率从低到高买前 10 只，等权",
		Risk:      "防御型，牛市里通常跑输成长；实测 +5.7%、最大回撤 3.6%" + researchNote,
		Rebalance: RebalanceMonthly, Scheduled: true, NeedsBasics: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("dv_ttm", "股息率TTM"), pctMetric("vol60", "60日波动率"), pctMetric("ret20", "20日涨幅"), rawMetric("pe", "市盈率TTM")},
		Primary: "dv_ttm",
		score:   scoreDivLowVol,
	},
	{
		Code: "low_vol", Name: "低波动", Category: CatPick,
		Source: "量化社区经典（聚宽 / 果仁「低波动率」）",
		Rule:   "全市场 60 日波动率最低的 10 只，等权",
		Risk: "防御型，单边上涨行情里跑输；实测 -0.8%、最大回撤 5.5%，产品内近两个月 -0.7%；近五年 +46.3%、最大回撤 17%" +
			"（同期沪深 300 -17.3%），近三年 +40.4%，2022 ~ 2026 分年度 -3.4% / +6.5% / +45.0% / +8.8% / -7.6%，是这批里各窗口都最稳的" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("vol60", "60日波动率"), pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅")},
		Primary: "vol60",
		score:   scoreLowVol,
	},
	{
		Code: "low_val", Name: "低估值", Category: CatPick,
		Source: "问财预置「市盈率 0~20」",
		Rule:   "市盈率 TTM 在 0~20 之间、取最低的 10 只，等权",
		Risk: "容易踩到盈利下滑的价值陷阱；实测 -2.6%、最大回撤 7.5%，产品内近两个月 -6.9%（财报口径不同）；近五年 +13.0%，" +
			"收益集中在 2024 年，近两年 -20.4%，2022 ~ 2026 分年度 -1.7% / -7.4% / +36.8% / +11.7% / -19.4%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10, "pe_max": 20}`,
		Metrics: []MetricDef{rawMetric("pe", "市盈率TTM"), rawMetric("pb", "市净率"), pctMetric("roe", "ROE"), pctMetric("ret20", "20日涨幅")},
		Primary: "pe",
		score:   scoreLowVal,
	},
	{
		Code: "high_div", Name: "高股息", Category: CatDividend,
		Source:    "雪球红利策略",
		Rule:      "月末取股息率（TTM）最高的 10 只，等权",
		Risk:      "高股息里常混有一次性特别分红与周期顶部的公司（价值陷阱）；实测 +1.2%、最大回撤 7.8%" + researchNote,
		Rebalance: RebalanceMonthly, Scheduled: true, NeedsBasics: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("dv_ttm", "股息率TTM"), rawMetric("pe", "市盈率TTM"), pctMetric("profit_yoy", "净利同比"), pctMetric("ret20", "20日涨幅")},
		Primary: "dv_ttm",
		score:   scoreHighDiv,
	},
	{
		Code: "ma_bull", Name: "均线多头排列", Category: CatPick,
		Source: "问财预置策略",
		Rule:   "MA5 > MA10 > MA20 > MA60，按 MA5/MA60 从高到低取前 10 只",
		Risk: "追涨型，震荡与急跌市里买在阶段高点；调研实测 -12.5%、最大回撤 24.6%，产品内按同一规则复测 -14.9%（满足条件的股票很多，取哪 10 只对结果影响大）。" +
			"拉长看更清楚：近五年 -98.9%，2022 ~ 2026 只有 2025 年赚钱（+16.6%），其余年度亏 46% ~ 83%；" +
			"从满足条件的股票里随机抽 10 只，五年也是 -87% ~ -37%——周度追涨这个打法本身不成立，开盘涨停的按买不进算，结论没变" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("ma_ratio", "MA5较MA60"), pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅")},
		Primary: "ma_ratio",
		score:   scoreMABull,
	},
	{
		Code: "high_roe", Name: "高 ROE", Category: CatPick,
		Source: "问财常见问法「ROE 最高」",
		Rule:   "净资产收益率（最新可知年报 / 季报）最高的 10 只，等权",
		Risk: "高 ROE 多为热门白马，估值已高，下跌市里补跌；实测 -13.3%、最大回撤 23.5%，产品内近两个月 -12.9%；近五年 -44.2%" +
			"（低于全部随机对照），五个年度里只有 2025 年赚钱：2022 ~ 2026 分年度 -15.9% / -15.7% / -9.9% / +41.7% / -37.3%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("roe", "ROE"), rawMetric("pb", "市净率"), rawMetric("pe", "市盈率TTM")},
		Primary: "roe",
		score:   scoreHighROE,
	},
	{
		Code: "high_growth", Name: "高增长", Category: CatPick,
		Source:    "问财预置「净利润增长 > 30%」",
		Rule:      "净利润同比 > 30% 且营收同比 > 0，按流通市值从大到小取前 10 只",
		Risk:      "盈利基数效应与财报滞后，增速回落地雷；实测 -17.5%、最大回撤 20.7%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true, NeedsBasics: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("profit_yoy", "净利同比"), pctMetric("revenue_yoy", "营收同比"), yiMetric("circ_mv", "流通市值")},
		Primary: "profit_yoy",
		score:   scoreHighGrowth,
	},
	{
		Code: "growth_value", Name: "高增长 + 低估值", Category: CatPick,
		Source: "聚宽社区「高增长价投」",
		Rule:   "净利润同比 > 30% 且市盈率 TTM 在 0~20 之间，按 ROE 从高到低取前 10 只",
		Risk: "低市盈率常源于股价已大跌（戴维斯双杀）；实测 -17.8%、最大回撤 28.9%，产品内近两个月 -17.4%；近五年 -34.4%" +
			"（低于全部随机对照），五个年度里只有 2025 年赚钱（+81.5%），其余年度都亏，最大回撤 60%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("profit_yoy", "净利同比"), rawMetric("pe", "市盈率TTM"), pctMetric("roe", "ROE")},
		Primary: "profit_yoy",
		score:   scoreGrowthValue,
	},
	{
		Code: "vol_breakout", Name: "放量突破", Category: CatPick,
		Source: "问财问法「放量突破」",
		Rule:   "当日最高价创 60 日新高且成交量超过 5 日均量 2 倍，按量比从高到低取前 10 只",
		Risk: "追涨型，假突破多；实测 -19.1%、最大回撤 33.6%，产品内近两个月 -24.3%（5 笔开盘涨停买不进）；近五年 -97.5%，" +
			"2022 ~ 2024、2026 每年亏 50% ~ 72%，只有 2025 年小亏（-4.9%）；候选不多（近两个月平均 38 只），与怎么排序关系不大" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{rawMetric("vol_ratio", "量比"), pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅")},
		Primary: "vol_ratio",
		score:   scoreVolBreakout,
	},
	{
		Code: "small_cap", Name: "小市值", Category: CatPick,
		Source:    "聚宽社区经典",
		Rule:      "流通市值最小的 10 只，等权",
		Risk:      "壳价值炒作，小盘踩踏时跌幅最大，流动性差；实测 -21.9%、最大回撤 30.6%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true, NeedsBasics: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{yiMetric("circ_mv", "流通市值"), pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅")},
		Primary: "circ_mv",
		score:   scoreSmallCap,
	},
	{
		Code: "oversold", Name: "超跌反弹", Category: CatPick,
		Source: "问财预置「底部反转」",
		Rule:   "20 日跌幅最大的 10 只（博弈超跌反弹），等权",
		Risk: "接飞刀：下跌趋势里低位之后还有低位；实测 -21.9%、最大回撤 39.8%，产品内近两个月 -20.8%；近五年 +23.1% 但最大回撤 50%，" +
			"2022 ~ 2026 分年度 +5.9% / +0.8% / +0.2% / +93.9% / -37.3%——赌的是急跌后的反弹，年份之间天差地别；" +
			"选到的常有停牌、退市整理期的股票，近五年有 10 只没能按期卖出" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅"), pctMetric("vol60", "60日波动率")},
		Primary: "ret20",
		score:   scoreOversold,
	},
	{
		Code: "macd_cross", Name: "MACD 金叉", Category: CatPick,
		Source:    "问财问法、同花顺回测平台",
		Rule:      "近 3 个交易日内 DIF 上穿 DEA（金叉），按金叉新鲜度与 DIF-DEA 取前 10 只",
		Risk:      "震荡市里金叉死叉频繁切换；调研实测 -5.6%、最大回撤 29.3%，产品内按同一规则复测 -22.3%：每周有数百到上千只股票出现金叉，取哪 10 只对结果影响极大（实验里换一种并列排序，同一区间从约 -27% 到约 -2%），单次回测没有参考价值；近五年 -86.7%（低于全部随机对照），2022 ~ 2026 分年度 -36.3% / -16.5% / -54.8% / -7.5% / -39.2%" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{rawMetric("cross_ago", "金叉距今(日)"), pctMetric("dif_dea", "DIF-DEA"), pctMetric("ret20", "20日涨幅")},
		Primary: "cross_ago",
		score:   scoreMACDCross,
	},
	{
		Code: "momentum_6m", Name: "动量", Category: CatPick,
		Source: "量化社区经典",
		Rule:   "6 个月动量（跳过最近 1 个月）从高到低取前 10 只，等权",
		Risk: "趋势反转时回撤最猛，实测 -34.2%、最大回撤 42.6%，为本批里最差，产品内近两个月 -33.0%；近五年 -92.5%（低于全部随机对照），" +
			"2022 ~ 2026 五个年度里只有 2025 年微涨（+1.8%），其余亏 24% ~ 64%：A 股中长期的动量效应弱、反转强，追半年涨幅最大的 10 只长期是大输家" + researchNote,
		Rebalance: RebalanceWeekly, Scheduled: true,
		Params:  `{"top_n": 10}`,
		Metrics: []MetricDef{pctMetric("mom_6m", "6月动量"), pctMetric("ret20", "20日涨幅"), pctMetric("ret60", "60日涨幅")},
		Primary: "mom_6m",
		score:   scoreMomentum6M,
	},
}

var stockByCode = func() map[string]*StockStrategyDef {
	m := make(map[string]*StockStrategyDef, len(stockStrategies)+3)
	for i := range stockStrategies {
		m[stockStrategies[i].Code] = &stockStrategies[i]
	}
	return m
}()

// StockStrategyByCode 查选股类社区策略；不存在返回 nil。
func StockStrategyByCode(code string) *StockStrategyDef {
	return stockByCode[code]
}

// IsMLStrategy 机器学习策略（walk-forward）。
func IsMLStrategy(code string) bool { return code == "logreg" || code == "gbdt" }

// StockStrategyList 选股类策略注册表（只读视图）。
func StockStrategyList() []StockStrategyDef {
	return append([]StockStrategyDef(nil), stockStrategies...)
}

// ---------------------------------------------------------------------------
// ETF 策略注册表
// ---------------------------------------------------------------------------

// EtfStrategyDef ETF 择时 / 轮动 / 配置 / 网格类策略定义。
type EtfStrategyDef struct {
	Code      string
	Name      string
	Category  string // timing / rotation / alloc / grid
	Source    string
	Rule      string
	Risk      string
	Rebalance string  // daily | weekly | monthly（信号检查 / 再平衡频率）
	Params    string  // 默认参数（JSON），strategies.params 可覆盖
	kind      etfKind // 信号类型：择时轮动 / 配置 / 网格
}

// etfStrategies ETF 策略注册表。
var etfStrategies = []EtfStrategyDef{
	{
		Code: "etf_erba", Name: "二八轮动", Category: CatTiming,
		Source:    "雪球《二八轮动和超级二八轮动策略介绍》（老罗话指数投资）",
		Rule:      "每日收盘比较沪深300ETF 与中证500ETF 的近 20 日涨幅，持有较强的一只；两者都下跌则改持国债ETF；次日开盘执行",
		Risk:      "追涨杀跌的趋势策略，震荡市里来回切换；实测 +1.0%（37 个交易日在持国债）" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"fast": "510300", "slow": "510500", "fallback": "511010", "lookback": 20}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_erba_tri", Name: "三标的轮动（上证50 / 创业板50 / 黄金）", Category: CatRotation,
		Source: "BigQuant《ETF 二八轮动策略》（相关性最低的三只 ETF 版）",
		Rule:   "上证50ETF、创业板50ETF、黄金ETF 三只里，取近 20 日涨幅最大的一只满仓持有，全部下跌则空仓；每 5 个交易日检查一次",
		Risk: "原文 2018~2023 年化 21.7% 为样本内结果，2022 年 7 月后长期未创新高；调研实测 -0.3%，产品内复测 +1.7%。" +
			"结果对「检查日从哪天起算」非常敏感：起点平移几天，两个月的窗口在 -0.7% ~ +2.8% 之间，近一年不同起点差别更大——" +
			"卡片下方的相位区间与平均，比单个数字更值得看。本系统的检查日按交易日历固定，回测与实时信号用同一套日历" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"pool": ["510050", "159949", "518880"], "lookback": 20, "every": 5}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_hold_divlowvol", Name: "红利低波 ETF 持有", Category: CatAlloc,
		Source:    "雪球热门的红利低波策略（整只买入 ETF；选股版见「红利低波选股」）",
		Rule:      "满仓持有红利低波 ETF（512890），不做择时",
		Risk:      "防御型，牛市里通常跑输；实测 +3.6%、最大回撤 2.8%" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"weights": {"512890": 1.0}}`,
		kind:      etfKindWeights,
	},
	{
		Code: "etf_stock_bond", Name: "股债 20/80", Category: CatAlloc,
		Source:    "经典股债配置",
		Rule:      "20% 沪深300ETF + 80% 十年国债ETF，每月首个交易日开盘再平衡",
		Risk:      "股票仓位低，牛市里收益有限；实测 -0.3%" + researchNote,
		Rebalance: RebalanceMonthly,
		Params:    `{"weights": {"510300": 0.2, "511260": 0.8}}`,
		kind:      etfKindWeights,
	},
	{
		Code: "etf_ma_timing", Name: "双均线择时（沪深300）", Category: CatTiming,
		Source:    "雪球《沪深 300 双均线策略回测：为何全线跑输基准》",
		Rule:      "沪深300ETF 的 20 日均线上穿 60 日均线则持有，下穿则空仓；每日检查，次日开盘执行",
		Risk:      "长期跑输买入持有（雪球十年回测的结论），只在单边下跌里靠空仓占优；实测 0%（全程未进场）" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"code": "510300", "fast": 20, "slow": 60}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_abs_mom", Name: "绝对动量（沪深300）", Category: CatTiming,
		Source: "经典 Dual Momentum，社区常用作择时过滤",
		Rule:   "沪深300ETF 的 12 个月动量（跳过最近 1 个月）大于 0 则持有，否则空仓；每日检查",
		Risk: "信号稀疏，一年只交易几次；急跌反转时进场滞后；调研实测 0%（不复权价下全程未进场），" +
			"产品内按含分红的前复权价复测 -2.0%：9-30 的 12 个月动量为 +2.0%，10-08 开盘进场、下一个决策日即退出" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"code": "510300", "lookback": 230, "skip": 20}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_all_weather", Name: "全天候（简化）", Category: CatAlloc,
		Source:    "社区流行的全天候简化版",
		Rule:      "沪深300ETF 30% + 十年国债ETF 40% + 黄金ETF 15% + 豆粕ETF 15%，每月首个交易日开盘再平衡",
		Risk:      "依赖股债商的低相关，商品大跌时会拖累；实测 -3.4%" + researchNote,
		Rebalance: RebalanceMonthly,
		Params:    `{"weights": {"510300": 0.3, "511260": 0.4, "518880": 0.15, "159985": 0.15}}`,
		kind:      etfKindWeights,
	},
	{
		Code: "etf_mom_rot", Name: "13 日动量轮动", Category: CatRotation,
		Source:    "PandaAIQuant《ETF 轮动策略优化路径的实证研究》（策略一）",
		Rule:      "纳指 / 创业板 / 日经 / 国债 / 黄金五只 ETF 里，取 13 日动量 > 0 且收盘在 10 日均线之上的动量最大者满仓持有，都不满足则空仓；每日检查",
		Risk:      "单一动量信号，Top1 满仓集中度高；原文十年年化 7.0%、最大回撤 -34%；调研实测 -5.1%，产品内复测 -4.9%" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"pool": ["513100", "159915", "513520", "511010", "518880"], "lookback": 13, "ma": 10}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_rsrs", Name: "RSRS 评分轮动", Category: CatRotation,
		Source: "PandaAIQuant《ETF 轮动策略优化路径的实证研究》（策略二）",
		Rule:   "对 25 日对数收盘价做线性回归，年化斜率 × R² 为评分（R² ≥ 0.8 时改用 15 日），RSI(14) > 95 记 0 分；五只 ETF 里每日持有评分最高者，评分 ≤ 0 则空仓",
		Risk: "原文十年年化 27.9% 为样本内结果，且含「得分≥25 归零」「冷却」等拟合规则，本实现未复现这些细节；" +
			"调研实测 -6.0%，产品内复测 -7.4%（标的里的国债 ETF 收益主要来自分红，产品内用含分红的前复权价）" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"pool": ["513100", "159915", "513520", "511010", "518880"]}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_sector_rot", Name: "行业 ETF 动量轮动", Category: CatRotation,
		Source:    "社区最常见的行业 ETF 轮动",
		Rule:      "24 只行业 ETF 里取 20 日动量最强的一只满仓持有，动量 ≤ 0 则空仓；每周最后一个交易日收盘出信号，下周首个交易日开盘执行",
		Risk:      "单行业满仓，踩错方向回撤大；实测 -12.2%、最大回撤 16.4%" + researchNote,
		Rebalance: RebalanceWeekly,
		Params:    `{"group": "sector", "lookback": 20}`,
		kind:      etfKindSignal,
	},
	{
		Code: "etf_grid_hs300", Name: "沪深300ETF 网格", Category: CatGrid,
		Source:    "社区流行的网格交易",
		Rule:      "以最新收盘价为基准，50% 底仓，每下跌 5% 买入一格、每上涨 5% 卖出一格（每格 10% 资金）",
		Risk:      "单边下跌时越跌越买、仓位越来越重；实测 -2.7%（买入持有 -6.1%）" + researchNote,
		Rebalance: RebalanceDaily,
		Params:    `{"code": "510300", "step_pct": 0.05, "base_pct": 0.5}`,
		kind:      etfKindGrid,
	},
}

var etfByCode = func() map[string]*EtfStrategyDef {
	m := make(map[string]*EtfStrategyDef, len(etfStrategies))
	for i := range etfStrategies {
		m[etfStrategies[i].Code] = &etfStrategies[i]
	}
	return m
}()

// EtfStrategyByCode 查 ETF 策略；不存在返回 nil。
func EtfStrategyByCode(code string) *EtfStrategyDef { return etfByCode[code] }

// EtfStrategyList ETF 策略注册表（只读视图）。
func EtfStrategyList() []EtfStrategyDef { return append([]EtfStrategyDef(nil), etfStrategies...) }

// 事件类策略。
const (
	EventLimitUpCode = "limit_up"
	EventLimitUpName = "涨停监测（打板）"
)

// EnsureStrategies 把代码内注册表 upsert 进 strategies 表：新增行写入默认参数，
// 已有行只刷新展示与调度信息，不碰用户可能改过的 params 与 enabled。
func (s *Server) EnsureStrategies(ctx context.Context) error {
	rows := []database.Strategy{
		{Code: "multi_factor", Name: "等权多因子", Params: []byte(`{"top_n": 10, "industry_cap": 3, "weights": {"momentum_20": 0.13, "momentum_60": 0.13, "value": 0.18, "quality": 0.18, "growth": 0.13, "low_vol": 0.13, "reversal": 0.12}}`),
			Enabled: true, Kind: "stock", Category: CatFactor, Rebalance: RebalanceWeekly,
			Description: "6 组因子行业内分位等权合成", Source: "Stocker 内置", Rule: "动量 / 估值 / 质量 / 成长 / 低波动 / 反转六组因子各取行业内分位后等权相加，取前 10 只",
			Risk: "严格口径：任一组因子缺失即剔除；近五年 +29.4%、最大回撤 33%，近三年 +57.9%（同期沪深 300 +15.0%）、最大回撤 20%，" +
				"收益集中在 2024 年：2022 ~ 2026 分年度 -4.5% / -1.4% / +46.7% / +15.7% / -13.7%，近一年 -14.6%"},
		{Code: "logreg", Name: "逻辑回归", Params: []byte(`{"algo": "logreg", "epochs": 80, "lr": 0.5, "l2": 0.0001, "top_n": 10, "industry_cap": 3, "retrain_every": 13}`),
			Enabled: true, Kind: "stock", Category: CatML, Rebalance: RebalanceWeekly,
			Description: "二分类：预测下周跑赢沪深300 概率", Source: "Stocker 内置", Rule: "以历史每周截面因子分位为特征训练逻辑回归，按下周跑赢沪深 300 的概率排序取前 10 只",
			Risk: "训练耗时数分钟，不随定时任务自动运行；双窗口回测里窗口二为负；近三年回测 +35.4%、最大回撤 44%，近五年 +22.4%，" +
				"都落在随机选股的区间内；近一年 -54.6%，低于全部随机对照"},
		{Code: "gbdt", Name: "梯度提升树", Params: []byte(`{"algo": "gbdt", "n_trees": 300, "max_depth": 5, "min_leaf": 40, "lr": 0.05, "subsample": 0.8, "colsample": 0.8, "top_n": 10, "industry_cap": 3, "retrain_every": 13}`),
			Enabled: true, Kind: "stock", Category: CatML, Rebalance: RebalanceWeekly,
			Description: "直方图 GBDT 二分类（LightGBM 风格）", Source: "Stocker 内置", Rule: "同一套 18 维特征训练直方图 GBDT，按预测概率排序取前 10 只",
			Risk: "训练耗时数分钟（五年窗口超过接口的 10 分钟上限，页面上跑不了），不随定时任务自动运行；近三年回测 +118.2%、最大回撤 18%，" +
				"高于全部 30 次随机对照；但拉长到五年只有 +42.3%（落在随机区间内），近一年 -52.1%（低于全部随机对照）——" +
				"数字对数据范围和撮合口径非常敏感，不要据此下结论"},
	}
	for i := range stockStrategies {
		d := &stockStrategies[i]
		rows = append(rows, database.Strategy{
			Code: d.Code, Name: d.Name, Params: []byte(d.Params), Enabled: true,
			Kind: "stock", Category: d.Category, Rebalance: d.Rebalance,
			Description: d.Rule, Source: d.Source, Rule: d.Rule, Risk: d.Risk,
		})
	}
	for i := range etfStrategies {
		d := &etfStrategies[i]
		rows = append(rows, database.Strategy{
			Code: d.Code, Name: d.Name, Params: []byte(d.Params), Enabled: true,
			Kind: "etf", Category: d.Category, Rebalance: d.Rebalance,
			Description: d.Rule, Source: d.Source, Rule: d.Rule, Risk: d.Risk,
		})
	}
	rows = append(rows, database.Strategy{
		Code: EventLimitUpCode, Name: EventLimitUpName, Params: []byte(`{}`), Enabled: true,
		Kind: "event", Category: CatEvent, Rebalance: RebalanceDaily,
		Description: "每日收盘涨停名单与「次日开盘买」的可执行口径回测",
		Source:      "量化社区短线打法（首板 / 连板接力）",
		Rule:        "收盘封在涨停价的股票按首板 / 连板 / 一字分类列出，并回测「次日开盘买入、再次日开盘卖出」",
		Risk:        "封板价成交的回测不可信（好板排不到、排得到的多半要炸）；可执行口径实测 -33% ~ -45%" + researchNote,
	})
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "code"}},
		DoUpdates: clause.AssignmentColumns([]string{"kind", "category", "rebalance", "description",
			"source", "rule", "risk"}),
	}).CreateInBatches(rows, 100).Error
}

// ----------------------------------------------------------------------------
// 决策日工具
// ----------------------------------------------------------------------------

// lastOfDayMonth 每个自然月的最后一个交易日（升序）。
func lastOfDayMonth(openDates []string) []string {
	var out []string
	var lastKey, lastDate string
	for _, d := range openDates {
		if len(d) != 10 {
			continue
		}
		key := d[:7]
		if key != lastKey && lastKey != "" {
			out = append(out, lastDate)
		}
		lastKey, lastDate = key, d
	}
	if lastDate != "" {
		out = append(out, lastDate)
	}
	sort.Strings(out)
	return out
}

// IsLastTradeDayOfWeek dataDate 是否所在 ISO 周（周一 ~ 周日）的最后一个交易日。
func (s *Server) IsLastTradeDayOfWeek(ctx context.Context, dataDate string) bool {
	ok, err := s.isLastTradeDayOfWeek(ctx, dataDate)
	return err == nil && ok
}

// isLastTradeDayOfWeek 同上，把查日历的报错交给调用方（ETF 每周检查的日程要把错误说清楚，不能默默当成"不是"）。
func (s *Server) isLastTradeDayOfWeek(ctx context.Context, dataDate string) (bool, error) {
	t, err := time.ParseInLocation("2006-01-02", dataDate, time.Local)
	if err != nil {
		return false, err
	}
	// 下一个周一：本周余下的日子都落在它之前。Go 的 Weekday 以周日为 0，换成周一 = 1 … 周日 = 7，
	// 到下一个周一还有 8 − isoWeekday 天（周一当天是 7 天，不是 0 天）
	isoWeekday := (int(t.Weekday())+6)%7 + 1
	nextMonday := t.AddDate(0, 0, 8-isoWeekday).Format("2006-01-02")
	return s.noMoreOpenDays(ctx, dataDate, nextMonday)
}

// IsLastTradeDayOfMonth dataDate 是否当月最后一个交易日。
func (s *Server) IsLastTradeDayOfMonth(ctx context.Context, dataDate string) bool {
	t, err := time.ParseInLocation("2006-01-02", dataDate, time.Local)
	if err != nil {
		return false
	}
	ok, err := s.noMoreOpenDays(ctx, dataDate, time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.Local).Format("2006-01-02"))
	return err == nil && ok
}

// noMoreOpenDays dataDate 之后、limit 之前（不含）是否已经没有交易日——也就是"dataDate 是这一周 / 这个月的
// 最后一个交易日"。周度策略在其所在周的最后一个交易日生成、月度策略在每月最后一个交易日生成，都靠它判断。
//
// 交易日历由指数日线生成，只到最新行情日为止；配了 TUSHARE_TOKEN 时「同步指数」会把它向后延伸到明年年底
// （Tushare 的 trade_cal 给出未来的开休市安排）。所以分两种情形：
//
//   - 日历覆盖到了 limit 的前一天：直接看这一段里还有没有开市日；
//   - 没覆盖到（没配 token，或数据还没同步）：覆盖不到的那段里只要还有工作日就不能下结论——节假日安排
//     无从得知——按"还有交易日"处理；只剩周末的才能确定。
//
// 以前的写法只看"日历里 dataDate 之后有没有开市日"：日历停在最新行情日时它永远没有，月度策略因此每周都生成；
// 而"下一个交易日换周了吗"永远是否，周度策略的定时任务从来不触发。
func (s *Server) noMoreOpenDays(ctx context.Context, dataDate, limit string) (bool, error) {
	var last string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Select("COALESCE(MAX(date), '')").Scan(&last).Error; err != nil {
		return false, err
	}
	lt, err := time.ParseInLocation("2006-01-02", limit, time.Local)
	if err != nil {
		return false, err
	}
	coveredTo := lt.AddDate(0, 0, -1).Format("2006-01-02") // 需要覆盖到的前一天
	if last != "" && last < coveredTo {
		coveredTo = last
	}
	var n int64
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date > ? AND date <= ?", dataDate, coveredTo).Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	// 覆盖不到的那一段 (coveredTo, limit)：周六、周日从不交易，其余日子在不知道休市安排时只能当作会开市
	uncovered, _ := time.ParseInLocation("2006-01-02", coveredTo, time.Local)
	for d := uncovered.AddDate(0, 0, 1); d.Before(lt); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd >= time.Monday && wd <= time.Friday {
			return false, nil
		}
	}
	return true, nil
}

// rebalanceDates 决策日序列：weekly 取每周最后一个交易日，monthly 取每月最后一个交易日。
func rebalanceDates(openDates []string, rebalance string) []string {
	if rebalance == RebalanceMonthly {
		return lastOfDayMonth(openDates)
	}
	return lastOfDayWeek(openDates)
}

// parseTopN 从 strategies.params 取 top_n，缺省 10。
func parseTopN(raw json.RawMessage) int {
	var p struct {
		TopN int `json:"top_n"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	if p.TopN <= 0 {
		return 10
	}
	return p.TopN
}

var _ = etfs.List
