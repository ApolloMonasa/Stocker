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
	"log/slog"
	"math/rand"
	"sync"
	"time"
)

// jitterPause 随机抖动 0~350ms：固定节律是明显的机器人特征，打散后更像自然浏览。
var jitterRand = rand.New(rand.NewSource(time.Now().UnixNano()))

func jitterPause() time.Duration {
	return time.Duration(jitterRand.Intn(350)) * time.Millisecond
}

// StockInfo 股票基础信息（来自列表接口）。
type StockInfo struct {
	Code     string // 6 位代码
	Name     string
	Industry string
	ListDate string // YYYY-MM-DD
	Market   int    // 市场号（东财 1=沪 0=深/北）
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

// MarketOf 由代码推导市场号（secid 用：6 开头为沪）。
func MarketOf(code string) int {
	if len(code) == 6 && code[0] == '6' {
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
	indexProvider interface {
		IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error)
	}
	finProvider interface {
		Financials(ctx context.Context, code string, limit int) ([]FinRow, error)
	}
	realtimeProvider interface {
		RealtimeQuotes(ctx context.Context, marketOf func(code string) int, codes []string) (map[string]Quote, error)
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

	rawChain []*srcEntry // 不复权K线候选链
	hfqChain []*srcEntry // 后复权候选链（新浪无此能力，不入链）
	idxChain []*srcEntry // 指数候选链
	finChain []*srcEntry // 财务候选链
}

var _ Source = (*Composite)(nil)
var _ RealtimeSource = (*Composite)(nil)
var _ AdjFactorSource = (*Composite)(nil)
var _ AdjFactorByDateSource = (*Composite)(nil)

// NewSource 构造组合源。barsSource:
//
//	auto（推荐）—— 按东财→腾讯→新浪自动故障转移
//	eastmoney | tencent | sina —— 固定首选源（失败仍会向后兜底）
func NewSource(log *slog.Logger, qps float64, barsSource, tushareToken string, tushareQPS float64) *Composite {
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
	// 有 token 时 tushare 优先（官方接口稳定；固定单源模式同样插入，失败向后兜底）
	c.rawChain = prepend(c.rawChain, ts)
	c.hfqChain = prepend(c.hfqChain, ts)
	c.idxChain = prepend(c.idxChain, ts)
	c.finChain = []*srcEntry{em}
	c.finChain = prepend(c.finChain, ts)
	return c
}

var (
	errAllCooling = errors.New("所有数据源均处于冷却期（疑似全被限流），稍后重试")
	errNoSource   = errors.New("无可用数据源实现该能力")
)

// tryChain 逐源尝试：跳过冷却中/无该能力的源；成功即返回；
// 解析错误同样触发转移——数据源改版时自动切换到下一家。
// call 返回 supported=false 表示该源不实现此能力。
func tryChain[T any](chain []*srcEntry, call func(impl any) (v T, supported bool, err error)) (T, error) {
	var zero T
	var lastErr error
	for _, e := range chain {
		if !e.available() {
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
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errAllCooling
	}
	return zero, lastErr
}

func (c *Composite) ListStocks(ctx context.Context) ([]StockInfo, error) {
	// 列表目前仅东财实现（含 push2delay 主机回退）
	return tryChain(c.rawChain, func(impl any) ([]StockInfo, bool, error) {
		p, ok := impl.(listProvider)
		if !ok {
			return nil, false, nil
		}
		v, err := p.ListStocks(ctx)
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

// RealtimeQuotes 实时行情（新浪）。
func (c *Composite) RealtimeQuotes(ctx context.Context, marketOf func(code string) int, codes []string) (map[string]Quote, error) {
	return c.sn.RealtimeQuotes(ctx, marketOf, codes)
}

// 默认导出的指数代码
const (
	IndexSSE    = "000001" // 上证指数（兼作交易日历来源）
	IndexCSI300 = "000300" // 沪深300（回测基准）
)
