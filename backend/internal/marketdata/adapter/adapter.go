// Package adapter 封装外部行情数据源。所有外部接口的字段映射集中在此层，
// 接口改版只改这里（见 docs/data-conventions.md 第 5 节）。
//
// 数据源能力矩阵：
//   - 东方财富：股票列表 / K线(raw+hfq) / 指数 / 财务（push2his 被限流时 K 线不可用，列表走 push2delay）
//   - 腾讯：    K线(raw+hfq，按年分页) / 指数（无成交额列，Amount 近似）
//   - 新浪：    K线(raw，约4年) / 指数 / 实时行情（独有）
//   - 网易：    历史 CSV 已停服（502），未接入
package adapter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sync"
	"time"
)

// jitterPause 随机抖动 0~350ms：固定节律是明显的机器人特征，打散后更像自然浏览。
func jitterPause() time.Duration {
	return time.Duration(rand.Intn(350)) * time.Millisecond
}

// StockInfo 股票基础信息（来自列表接口）。
type StockInfo struct {
	Code         string // 6 位代码
	Name         string
	Industry     string
	ListDate     string // YYYY-MM-DD
	Market       int    // 市场号（东财 1=沪 0=深/北）
	Supplemental bool   // 备用名单只补充在市股票，行业分类可能不同，不据此判定退市
}

// KlineRow 日K（不复权）。
type KlineRow struct {
	Date   string // YYYY-MM-DD
	Open   float64
	Close  float64
	High   float64
	Low    float64
	Volume int64   // 股（接口单位为手，已 ×100）
	Amount float64 // 元

	PreClose float64 // 昨收（除权后口径；仅 Tushare 提供，其余源为 0）

	Code string // 证券代码（6 位）；仅按日全市场接口 DailyByDate 填充，逐股接口留空
}

// FinRow 财务指标（按报告期）。AnnounceDate 为公告日，因子按此对齐。
type FinRow struct {
	ReportPeriod string // YYYY-MM-DD
	AnnounceDate string // YYYY-MM-DD
	EPS          float64
	BPS          float64
	ROE          float64 // 百分数
	RevenueYoY   float64 // 百分数
	ProfitYoY    float64 // 百分数
	GrossMargin  float64 // 百分数
}

// Quote 实时行情快照（新浪源）。
type Quote struct {
	Code      string
	Name      string
	Price     float64
	Open      float64
	PrevClose float64
	High      float64
	Low       float64
	Volume    float64 // 股
	Amount    float64 // 元
	Time      string  // 2026-09-17 15:34:58
}

// MarketOf 由代码推导市场号（secid 用：5、6 开头为沪——沪市股票 6 开头，沪市基金 / ETF 5 开头）。
func MarketOf(code string) int {
	if len(code) == 6 && (code[0] == '6' || code[0] == '5') {
		return 1
	}
	return 0
}

// Source 行情数据源统一接口。
type Source interface {
	ListStocks(ctx context.Context) ([]StockInfo, error)
	StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error)
	// StockHfqCloses 后复权收盘价 map[date]close。
	// 后复权历史的稳定性是复权因子方案的根基（docs/data-conventions.md 第 1 节）。
	StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error)
	IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error)
	// EtfKlines 场内基金日线（不复权）。
	EtfKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error)
	// EtfAdjCloses 场内基金的**前复权**收盘价 map[date]close：复权因子 = 它 ÷ 不复权收盘，
	// 用来补平份额拆分、分红在不复权价上留下的缺口。必须是前复权（乘法口径、以最新价为基准），原因见实现。
	EtfAdjCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error)
	Financials(ctx context.Context, code string, limit int) ([]FinRow, error)
}

// RealtimeSource 实时行情能力（新浪实现；其他源将来可实现同一接口）。
type RealtimeSource interface {
	RealtimeQuotes(ctx context.Context, marketOf func(code string) int, codes []string) (map[string]Quote, error)
}

// AdjFactorSource 直接提供复权因子的能力（Tushare 的 adj_factor 接口，
// 后复权口径与本项目一致，无需从 hfq/raw 推导）。sync 层优先使用。
type AdjFactorSource interface {
	AdjFactors(ctx context.Context, market int, code, beg, end string) (map[string]float64, error)
}

// AdjFactorByDateSource 按交易日拉全市场当日因子的能力（免费档批量的唯一可行路径）。
type AdjFactorByDateSource interface {
	AdjFactorsByDate(ctx context.Context, date string) (map[string]float64, error)
}

// DailyByDateSource 按交易日一次拉取全市场不复权日线（含昨收）的能力（Tushare 独有）。
// 昨收是除权后口径：相邻两日的 close(prev)/pre_close(cur) 即真实收益，复权因子据此链式推导。
type DailyByDateSource interface {
	DailyByDate(ctx context.Context, date string) ([]KlineRow, error)
}

// BasicRow 每日指标（估值 / 股息率 / 市值 / 换手），按交易日的全市场截面。
type BasicRow struct {
	Code         string
	Close        float64
	PETtm        float64 // 市盈率 TTM
	PB           float64 // 市净率
	DVRatio      float64 // 股息率（%，近 12 个月宣告分红口径）
	DVTtm        float64 // 股息率 TTM（%）
	TotalShare   float64 // 总股本（股）
	FloatShare   float64 // 流通股本（股）
	TotalMV      float64 // 总市值（元）
	CircMV       float64 // 流通市值（元）
	TurnoverRate float64 // 换手率（%）
}

// CalendarDay 交易日历里的一天。
type CalendarDay struct {
	Date string // YYYY-MM-DD
	Open bool
}

// TradeCalendarSource 交易日历（含未来的开休市安排）。Tushare 独有（trade_cal）。
// 指数日线只能给出"到目前为止哪些天开过市"，"本周 / 本月之后还有没有交易日"要靠未来的安排：
// 周度策略在其所在周的最后一个交易日生成、月度策略在每月最后一个交易日生成，判断都离不开它。
type TradeCalendarSource interface {
	TradeCalendar(ctx context.Context, beg, end string) ([]CalendarDay, error)
}

// BasicsByDateSource 按交易日拉取全市场每日指标的能力（Tushare 独有）。
// BasicsByDate 只发起一次 HTTP 调用、返回 offset 起的至多 limit 行——该接口有调用额度，
// 翻页与记账都由调用方掌握。
type BasicsByDateSource interface {
	BasicsByDate(ctx context.Context, date string, offset, limit int) ([]BasicRow, error)
}

// ---- 多源组合与故障转移 ----

const (
	healthFails    = 10               // 连续失败阈值：标记源不健康
	healthCooldown = 10 * time.Minute // 不健康冷却期，过后允许重试
)

// 各数据源按能力实现以下小接口（不要求全家桶）。
type (
	listProvider interface {
		ListStocks(ctx context.Context) ([]StockInfo, error)
	}
	klinesProvider interface {
		StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error)
	}
	hfqProvider interface {
		StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error)
	}
	calendarProvider interface {
		TradeCalendar(ctx context.Context, beg, end string) ([]CalendarDay, error)
	}
	qfqProvider interface {
		StockQfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error)
	}
	indexProvider interface {
		IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error)
	}
	finProvider interface {
		Financials(ctx context.Context, code string, limit int) ([]FinRow, error)
	}
)

// srcEntry 一个候选源的健康状态机（进程内）。
type srcEntry struct {
	name        string
	impl        any
	mu          sync.Mutex
	fails       int
	cooldownEnd time.Time
}

func (e *srcEntry) available() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Now().After(e.cooldownEnd)
}

func (e *srcEntry) recordOK() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fails = 0
}

func (e *srcEntry) recordFail() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fails++
	if e.fails >= healthFails {
		e.cooldownEnd = time.Now().Add(healthCooldown)
		e.fails = 0
	}
}

// Composite 组合数据源：按能力路由到候选链，逐源故障转移 + 进程内健康熔断。
type Composite struct {
	em *Eastmoney
	tx *Tencent
	sn *Sina
	ts *Tushare // 配置了 TUSHARE_TOKEN 时启用（官方 token 制接口，无 IP 封锁）

	rawChain  []*srcEntry // 不复权K线候选链
	hfqChain  []*srcEntry // 后复权候选链（新浪无此能力，不入链）
	etfChain  []*srcEntry // 场内基金不使用个股专属接口
	idxChain  []*srcEntry // 指数候选链
	listChain []*srcEntry // 股票列表候选链
	finChain  []*srcEntry // 财务候选链
}

var _ Source = (*Composite)(nil)
var _ RealtimeSource = (*Composite)(nil)
var _ AdjFactorSource = (*Composite)(nil)
var _ AdjFactorByDateSource = (*Composite)(nil)
var _ DailyByDateSource = (*Composite)(nil)
var _ BasicsByDateSource = (*Composite)(nil)
var _ TradeCalendarSource = (*Composite)(nil)

// TradeCalendar 交易日历。只有 Tushare 提供（其它源没有未来的开休市安排）；没配 token 时报错，
// 调用方据此跳过日历延伸。
func (c *Composite) TradeCalendar(ctx context.Context, beg, end string) ([]CalendarDay, error) {
	chain := []*srcEntry{}
	if c.ts != nil {
		chain = append(chain, &srcEntry{name: "tushare", impl: c.ts})
	}
	return tryChain(chain, func(impl any) ([]CalendarDay, bool, error) {
		p, ok := impl.(calendarProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.TradeCalendar(ctx, beg, end)
		return v, true, err
	})
}

// EtfAdjCloses 场内基金的前复权收盘价。复权因子 = 前复权收盘 ÷ 不复权收盘。
//
// 为什么是前复权而不是后复权（个股用的是后复权）：
//   - 腾讯给 ETF 的后复权带加性分量（像把累计现金分红直接加回价格），不是乘法复权——酒ETF 2024 年 9 月底
//     连续涨停时它每天只涨 6% 左右，而原始价与前复权都是 10%。"后复权 ÷ 不复权"因此逐日漂移，不能当因子用；
//   - 前复权是乘法口径，而且以最新价格为基准：各家、各次取数的结果一致，换数据源也不会把因子拼坏。
//
// 前复权每次公司行为后整体重定基准，所以**一旦发生拆分 / 分红，这只 ETF 的全部历史因子都要重算**——
// 同步任务对比重叠窗口里的因子，对不上就整段重算（syncEtfFactors）。腾讯在前（实测数据完整），
// 东财兜底；不走 Tushare：基金的复权因子是另一个接口，免费档没有权限，adj_factor 还按小时限次。
func (c *Composite) EtfAdjCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	chain := []*srcEntry{{name: "tencent", impl: c.tx}, {name: "eastmoney", impl: c.em}}
	return tryChain(chain, func(impl any) (map[string]float64, bool, error) {
		p, ok := impl.(qfqProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.StockQfqCloses(ctx, market, code, beg, end)
		return v, true, err
	})
}

// NewSource 构造组合源。barsSource:
//
//	auto（推荐）—— 按东财→腾讯→新浪自动故障转移
//	eastmoney | tencent | sina —— 固定首选源（失败仍会向后兜底）
func NewSource(log *slog.Logger, qps float64, barsSource, tushareToken string, tushareQPS float64) Source {
	c := &Composite{
		em: NewEastmoney(log, qps),
		tx: NewTencent(log, qps),
		sn: NewSina(log, qps),
	}
	if tushareToken != "" {
		// Tushare 按积分限频（免费档 50 次/分钟），必须独立限速：超频会被官方拒绝
		if tushareQPS <= 0 || tushareQPS > qps {
			tushareQPS = qps
		}
		c.ts = NewTushare(log, tushareToken, tushareQPS)
		log.Info("tushare enabled (official token API)", "qps", tushareQPS)
	}
	em := &srcEntry{name: "eastmoney", impl: c.em}
	tx := &srcEntry{name: "tencent", impl: c.tx}
	sn := &srcEntry{name: "sina", impl: c.sn}
	var ts *srcEntry
	if c.ts != nil {
		ts = &srcEntry{name: "tushare", impl: c.ts}
	}

	prepend := func(chain []*srcEntry, e *srcEntry) []*srcEntry {
		if e == nil {
			return chain
		}
		return append([]*srcEntry{e}, chain...)
	}

	switch barsSource {
	case "eastmoney":
		c.rawChain = []*srcEntry{em, tx, sn}
		c.hfqChain = []*srcEntry{em, tx}
		c.idxChain = []*srcEntry{em, tx}
	case "tencent":
		c.rawChain = []*srcEntry{tx, em, sn}
		c.hfqChain = []*srcEntry{tx, em}
		c.idxChain = []*srcEntry{tx, em}
	case "sina":
		c.rawChain = []*srcEntry{sn, tx, em}
		c.hfqChain = []*srcEntry{tx, em} // 新浪无 hfq，链首固定腾讯
		c.idxChain = []*srcEntry{sn, tx, em}
	case "tushare":
		if ts == nil {
			log.Warn("BARS_SOURCE=tushare 但未配置 TUSHARE_TOKEN，回退 auto")
		}
		c.rawChain = []*srcEntry{tx, em, sn}
		c.hfqChain = []*srcEntry{tx, em}
		c.idxChain = []*srcEntry{tx, em}
	default: // auto
		c.rawChain = []*srcEntry{em, tx, sn}
		c.hfqChain = []*srcEntry{em, tx}
		c.idxChain = []*srcEntry{em, tx, sn}
	}
	c.etfChain = c.rawChain
	if barsSource == "auto" || barsSource == "" {
		c.etfChain = []*srcEntry{tx, em, sn}
	}
	// 东财列表、行情、财务分别走不同主机，Tushare 各接口也有独立权限和限额。
	// 复用客户端的限速器，但不让 K 线主机断连导致列表和财务也进入冷却。
	c.listChain = []*srcEntry{
		{name: "eastmoney", impl: c.em},
		{name: "东方财富数据中心", impl: &selectionList{em: c.em, endpoint: emSelection}},
	}
	c.finChain = []*srcEntry{{name: "eastmoney", impl: c.em}}
	if c.ts != nil {
		c.listChain = prepend(c.listChain, &srcEntry{name: "tushare", impl: c.ts})
		c.finChain = prepend(c.finChain, &srcEntry{name: "tushare", impl: c.ts})
	}
	// 有 token 时 tushare 优先（官方接口稳定；固定单源模式同样插入，失败向后兜底）
	c.rawChain = prepend(c.rawChain, ts)
	c.hfqChain = prepend(c.hfqChain, ts)
	c.idxChain = prepend(c.idxChain, ts)
	if c.ts == nil {
		// 只暴露真正可用的能力，避免类型断言让定时任务误走 Tushare 专属接口。
		return struct {
			Source
			RealtimeSource
		}{c, c}
	}
	return c
}

var (
	errAllCooling = errors.New("所有数据源均处于冷却期（疑似全被限流），稍后重试")
	errNoSource   = errors.New("链上没有可用的数据源实现该能力")
)

// tryChain 逐源尝试：跳过冷却中/无该能力的源；成功即返回；
// 解析错误同样触发转移——数据源改版时自动切换到下一家。
// call 返回 supported=false 表示该源不实现此能力。
// 全部失败时把每个源的失败原因连同来源名一起返回（用换行分隔）：
// 同一条链上前后几家各有各的原因（例如 Tushare 超频、东财断连），只留最后一个就看不出全貌。
// 一个源都没去调用时：有源因冷却被跳过就报冷却（它们可能实现这项能力），否则说明这条链上根本没有源实现它。
func tryChain[T any](chain []*srcEntry, call func(impl any) (v T, supported bool, err error)) (T, error) {
	var zero T
	var errs []error
	cooling := 0 // 处于冷却期、没去调用的源：不知道它们是否实现这项能力
	for _, e := range chain {
		if !e.available() {
			cooling++
			continue
		}
		v, supported, err := call(e.impl)
		if !supported {
			continue
		}
		if err == nil {
			e.recordOK()
			return v, nil
		}
		e.recordFail()
		errs = append(errs, fmt.Errorf("%s: %w", e.name, err))
	}
	if len(errs) == 0 {
		// 没有源被冷却跳过，却也没有任何一个实现这项能力：不是限流，别报成"冷却"——
		// 例如把 BARS_SOURCE 固定成一家不支持这项能力的源，照"冷却"去排查只会白等。
		if cooling == 0 {
			return zero, errNoSource
		}
		return zero, errAllCooling
	}
	return zero, errors.Join(errs...)
}

func (c *Composite) ListStocks(ctx context.Context) ([]StockInfo, error) {
	// 优先使用已配置的 Tushare 或东财行情列表，失败时尝试东财数据中心的在市股票名单。
	return tryChain(c.listChain, func(impl any) ([]StockInfo, bool, error) {
		p, ok := impl.(listProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.ListStocks(ctx)
		if err == nil && len(v) == 0 {
			err = errors.New("股票列表为空")
		}
		return v, true, err
	})
}

func (c *Composite) StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error) {
	return tryChain(c.rawChain, func(impl any) ([]KlineRow, bool, error) {
		p, ok := impl.(klinesProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.StockKlines(ctx, market, code, beg, end)
		return v, true, err
	})
}

// EtfKlines 场内基金日线：腾讯优先（实测稳定支持 ETF），东财 / 新浪兜底。
// Tushare 不入链——它的 ETF 行情属于 fund_daily，免费档无权限，走 daily 会被当成深市代码。
func (c *Composite) EtfKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error) {
	return tryChain(c.etfChain, func(impl any) ([]KlineRow, bool, error) {
		p, ok := impl.(klinesProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.StockKlines(ctx, market, code, beg, end)
		return v, true, err
	})
}

func (c *Composite) StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	return tryChain(c.hfqChain, func(impl any) (map[string]float64, bool, error) {
		p, ok := impl.(hfqProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.StockHfqCloses(ctx, market, code, beg, end)
		return v, true, err
	})
}

func (c *Composite) IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error) {
	return tryChain(c.idxChain, func(impl any) ([]KlineRow, bool, error) {
		p, ok := impl.(indexProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.IndexKlines(ctx, indexCode, beg, end)
		return v, true, err
	})
}

func (c *Composite) Financials(ctx context.Context, code string, limit int) ([]FinRow, error) {
	return tryChain(c.finChain, func(impl any) ([]FinRow, bool, error) {
		p, ok := impl.(finProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.Financials(ctx, code, limit)
		return v, true, err
	})
}

// AdjFactorsByDate 按交易日拉取全市场因子（Tushare 独有；未配置 token 返回错误）。
func (c *Composite) AdjFactorsByDate(ctx context.Context, date string) (map[string]float64, error) {
	if c.ts == nil {
		return nil, errors.New("tushare 未配置（TUSHARE_TOKEN 为空）")
	}
	return c.ts.AdjFactorsByDate(ctx, date)
}

// AdjFactors 直接复权因子链（Tushare 独有能力）。
func (c *Composite) AdjFactors(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	return tryChain(c.hfqChain, func(impl any) (map[string]float64, bool, error) {
		p, ok := impl.(AdjFactorSource)
		if !ok {
			return nil, false, nil
		}
		v, err := p.AdjFactors(ctx, market, code, beg, end)
		return v, true, err
	})
}

// DailyByDate 按交易日拉取全市场日线（Tushare 独有；未配置 token 返回错误）。
func (c *Composite) DailyByDate(ctx context.Context, date string) ([]KlineRow, error) {
	if c.ts == nil {
		return nil, errors.New("tushare 未配置（TUSHARE_TOKEN 为空）")
	}
	return c.ts.DailyByDate(ctx, date)
}

// BasicsByDate 按交易日拉取全市场每日指标（Tushare 独有；未配置 token 返回错误）。
func (c *Composite) BasicsByDate(ctx context.Context, date string, offset, limit int) ([]BasicRow, error) {
	if c.ts == nil {
		return nil, errors.New("tushare 未配置（TUSHARE_TOKEN 为空）")
	}
	return c.ts.BasicsByDate(ctx, date, offset, limit)
}

// RealtimeQuotes 实时行情（新浪）。
func (c *Composite) RealtimeQuotes(ctx context.Context, marketOf func(code string) int, codes []string) (map[string]Quote, error) {
	return c.sn.RealtimeQuotes(ctx, marketOf, codes)
}

// 默认导出的指数代码
const (
	IndexSSE    = "000001" // 上证指数（兼作交易日历来源）
	IndexCSI300 = "000300" // 沪深300（回测基准）
)
