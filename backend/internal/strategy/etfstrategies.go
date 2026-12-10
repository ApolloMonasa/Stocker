package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/etfs"
)

// ETF 择时 / 轮动 / 配置 / 网格类策略的信号与回测。
//
// 撮合口径（与离线调研回测一致）：第 t 天收盘出信号，第 t+1 天开盘成交；空仓收益记 0；
// 单边费率取 BacktestParams.FeeBps。净值 = 现金 + 持有份额 × 当日收盘（当日无 K 线时沿用最近收盘）。
// 目标里有 ETF 当天没有 K 线、或开盘封板（要买的在涨停价上、要卖的在跌停价上）的，整次换仓顺延到下一交易日开盘（tradable）。
// 这类策略只输出"当前该持有什么"的分析结论，不进周度推荐，也不代客下单。

// etfKind 策略的信号类型。
type etfKind string

const (
	etfKindSignal  etfKind = "signal"  // 择时 / 轮动：目标为单一 ETF、空仓，或双跌时的避险标的
	etfKindWeights etfKind = "weights" // 配置：固定权重，按频率再平衡（频率为 daily 时即买入持有）
	etfKindGrid    etfKind = "grid"    // 网格：价格 ladder，独立模拟
)

// EtfSeries 单只 ETF 的日线序列（不复权）。
// EtfSeries 一只 ETF 的日线：开高低收已是**前复权价**（原始价 × 当日复权因子 ÷ 最新一天的因子）。
type EtfSeries struct {
	Code                string
	Dates               []string
	Open, High, Low, Cl []float64
	adj                 []float64 // 各日复权因子（0 = 未知），adjustForward 用
	idx                 map[string]int
}

// adjustForward 把开高低收换算成前复权价。
//
// 为什么要换算：ETF 份额拆分在不复权价上就是"腰斩"——2026 年通信 ETF（515880）拆了两次、半导体 ETF（512480）
// 拆了一次——分红也会留下缺口；直接用不复权价，回测会把这些记成真实亏损（行业轮动曾被算成近一年 −60%）。
//
// 因子未知的行沿用上一个已知因子（全未知则不调整）。最新一天的前复权价等于实际价格，
// 所以网格计划的档位仍是实际可挂单的价格；回测里所有买卖都用同一口径，收益是真实收益。
func (e *EtfSeries) adjustForward() {
	n := len(e.Dates)
	if n == 0 || len(e.adj) != n {
		return
	}
	carried := make([]float64, n)
	last := 0.0
	for i := 0; i < n; i++ {
		if e.adj[i] > 0 {
			last = e.adj[i]
		}
		carried[i] = last
	}
	if last <= 0 {
		return
	}
	for i := 0; i < n; i++ {
		k := carried[i] / last
		e.Open[i] *= k
		e.High[i] *= k
		e.Low[i] *= k
		e.Cl[i] *= k
	}
}

// at 最后一个日期 <= date 的下标；没有则 -1。
func (e *EtfSeries) at(date string) int {
	if i, ok := e.idx[date]; ok {
		return i
	}
	lo, hi := 0, len(e.Dates)
	for lo < hi {
		mid := (lo + hi) / 2
		if e.Dates[mid] <= date {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo - 1
}

// etfTarget 一个目标持仓。
type etfTarget struct {
	Kind    string             // asset 单一标的 | cash 空仓 | fallback 避险标的 | weights 配置 | grid 网格
	Weights map[string]float64 // code → 权重（和为 1）；cash 为空
	Note    string             // 信号说明
	Metrics map[string]float64 // 信号指标
}

func (t *etfTarget) sameAs(o *etfTarget) bool {
	if t == nil || o == nil {
		return t == o
	}
	if len(t.Weights) != len(o.Weights) {
		return false
	}
	for c, w := range t.Weights {
		if math.Abs(w-o.Weights[c]) > 1e-9 {
			return false
		}
	}
	return true
}

// EtfSwitch 一次目标持仓变化（执行日、新目标）。
type EtfSwitch struct {
	Date   string
	Target etfTarget
}

// etfParams 解析后的策略参数（strategies.params 覆盖注册表默认值）。
type etfParams map[string]any

func (p etfParams) str(k, def string) string {
	if v, ok := p[k].(string); ok && v != "" {
		return v
	}
	return def
}

func (p etfParams) num(k string, def float64) float64 {
	if v, ok := p[k].(float64); ok && v > 0 {
		return v
	}
	return def
}

func (p etfParams) codes(k string) []string {
	raw, ok := p[k].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p etfParams) weights() map[string]float64 {
	raw, ok := p["weights"].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]float64, len(raw))
	for k, v := range raw {
		if f, ok := v.(float64); ok && f > 0 {
			out[k] = f
		}
	}
	return out
}

// parseEtfParams 注册表默认参数 ← strategies.params 覆盖。
func parseEtfParams(def *EtfStrategyDef, raw json.RawMessage) etfParams {
	m := map[string]any{}
	_ = json.Unmarshal([]byte(def.Params), &m)
	if len(raw) > 0 {
		var over map[string]any
		if json.Unmarshal(raw, &over) == nil {
			for k, v := range over {
				m[k] = v
			}
		}
	}
	return m
}

// poolCodes 策略涉及的 ETF 代码（并集）。
func (p etfParams) poolCodes(def *EtfStrategyDef) []string {
	set := map[string]bool{}
	add := func(codes ...string) {
		for _, c := range codes {
			if c != "" {
				set[c] = true
			}
		}
	}
	switch def.Code {
	case "etf_erba":
		add(p.str("fast", "510300"), p.str("slow", "510500"), p.str("fallback", "511010"))
	case "etf_ma_timing", "etf_abs_mom", "etf_grid_hs300":
		add(p.str("code", "510300"))
	case "etf_mom_rot", "etf_rsrs", "etf_erba_tri":
		add(p.codes("pool")...)
	case "etf_sector_rot":
		add(etfs.Codes(p.str("group", "sector"))...)
	default:
		for c := range p.weights() {
			set[c] = true
		}
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// loadEtfSeries 加载若干 ETF 的日线（[cutoff, end]）。
func (s *Server) loadEtfSeries(ctx context.Context, codes []string, cutoff, end string) (map[string]*EtfSeries, error) {
	var rows []database.EtfBar
	if err := s.DB.WithContext(ctx).
		Where("etf_code IN ? AND trade_date >= ? AND trade_date <= ?", codes, cutoff, end).
		Order("etf_code, trade_date").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]*EtfSeries{}
	for _, b := range rows {
		e := out[b.EtfCode]
		if e == nil {
			e = &EtfSeries{Code: b.EtfCode, idx: map[string]int{}}
			out[b.EtfCode] = e
		}
		e.idx[b.TradeDate] = len(e.Dates)
		e.Dates = append(e.Dates, b.TradeDate)
		e.Open = append(e.Open, b.Open)
		e.High = append(e.High, b.High)
		e.Low = append(e.Low, b.Low)
		e.Cl = append(e.Cl, b.Close)
		e.adj = append(e.adj, b.AdjFactor)
	}
	for _, e := range out {
		e.adjustForward()
	}
	return out, nil
}

// etfEval 信号计算上下文：各 ETF 的序列与信号日期。
type etfEval struct {
	series map[string]*EtfSeries
	date   string
	p      etfParams
}

// ret 近 n 个交易日涨幅（截至信号日）。数据不足返回 NaN。
func (ev *etfEval) ret(code string, n int) float64 {
	e := ev.series[code]
	if e == nil {
		return math.NaN()
	}
	i := e.at(ev.date)
	if i-n < 0 || e.Cl[i-n] <= 0 {
		return math.NaN()
	}
	return e.Cl[i]/e.Cl[i-n] - 1
}

// retSkip 截至 Skip 个交易日前、回看 lookback 个交易日的涨幅。
func (ev *etfEval) retSkip(code string, lookback, skip int) float64 {
	e := ev.series[code]
	if e == nil {
		return math.NaN()
	}
	i := e.at(ev.date)
	if i-lookback < 0 || e.Cl[i-lookback] <= 0 {
		return math.NaN()
	}
	return e.Cl[i-skip]/e.Cl[i-lookback] - 1
}

// sma 近 n 个交易日收盘均值。
func (ev *etfEval) sma(code string, n int) float64 {
	e := ev.series[code]
	if e == nil {
		return math.NaN()
	}
	i := e.at(ev.date)
	if i-n+1 < 0 {
		return math.NaN()
	}
	var sum float64
	for _, c := range e.Cl[i-n+1 : i+1] {
		sum += c
	}
	return sum / float64(n)
}

// rsi RSI(n)，简单平均口径。
func (ev *etfEval) rsi(code string, n int) float64 {
	e := ev.series[code]
	if e == nil {
		return math.NaN()
	}
	i := e.at(ev.date)
	if i-n < 0 {
		return math.NaN()
	}
	var gain, loss float64
	for j := i - n + 1; j <= i; j++ {
		d := e.Cl[j] - e.Cl[j-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	if loss == 0 {
		return 100
	}
	return 100 - 100/(1+(gain/float64(n))/(loss/float64(n)))
}

// rsrs 对最近 n 个交易日的对数收盘价做线性回归，返回 年化斜率 × R²。
func (ev *etfEval) rsrs(code string, n int) (score, r2 float64) {
	e := ev.series[code]
	if e == nil {
		return math.NaN(), math.NaN()
	}
	i := e.at(ev.date)
	if i-n+1 < 0 {
		return math.NaN(), math.NaN()
	}
	var sx, sy, sxx, sxy, syy float64
	xm := float64(n-1) / 2
	for k := 0; k < n; k++ {
		x := float64(k)
		y := math.Log(e.Cl[i-n+1+k])
		sx += x
		sy += y
	}
	ym := sy / float64(n)
	for k := 0; k < n; k++ {
		x := float64(k)
		y := math.Log(e.Cl[i-n+1+k])
		sxx += (x - xm) * (x - xm)
		sxy += (x - xm) * (y - ym)
		syy += (y - ym) * (y - ym)
	}
	if sxx == 0 || syy == 0 {
		return 0, 0
	}
	b := sxy / sxx
	r2 = (sxy * sxy) / (sxx * syy)
	return b * 250 * r2, r2
}

// normalizeWeights 权重归一化到和为 1。
func normalizeWeights(w map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(w))
	var sum float64
	for _, v := range w {
		sum += v
	}
	if sum <= 0 {
		return out
	}
	for k, v := range w {
		out[k] = v / sum
	}
	return out
}

func single(code string) map[string]float64 { return map[string]float64{code: 1} }

// etfSignal 在信号日计算某个 ETF 策略的目标持仓。配置类策略返回固定权重。
func etfSignal(def *EtfStrategyDef, ev *etfEval) etfTarget {
	switch def.Code {
	case "etf_erba": // 二八轮动：谁强持谁，双跌持国债
		fast, slow := ev.p.str("fast", "510300"), ev.p.str("slow", "510500")
		lb := int(ev.p.num("lookback", 20))
		a, b := ev.ret(fast, lb), ev.ret(slow, lb)
		if math.IsNaN(a) || math.IsNaN(b) {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "行情不足，空仓"}
		}
		leader := fast
		if b > a {
			leader = slow
		}
		metrics := map[string]float64{"mom_" + fast: a * 100, "mom_" + slow: b * 100}
		if a <= 0 && b <= 0 {
			fb := ev.p.str("fallback", "511010")
			return etfTarget{Kind: "fallback", Weights: single(fb),
				Note: fmt.Sprintf("%s 与 %s 近 %d 日都下跌，改持%s", etfs.Name(fast), etfs.Name(slow), lb, etfs.Name(fb)), Metrics: metrics}
		}
		return etfTarget{Kind: "asset", Weights: single(leader),
			Note:    fmt.Sprintf("%s 近 %d 日涨幅更高（%.1f%% 对 %.1f%%）", etfs.Name(leader), lb, math.Max(a, b)*100, math.Min(a, b)*100),
			Metrics: metrics}

	case "etf_ma_timing": // 双均线择时
		code := ev.p.str("code", "510300")
		f, sl := int(ev.p.num("fast", 20)), int(ev.p.num("slow", 60))
		fast, slow := ev.sma(code, f), ev.sma(code, sl)
		if math.IsNaN(slow) {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "行情不足，空仓"}
		}
		if fast > slow {
			return etfTarget{Kind: "asset", Weights: single(code),
				Note:    fmt.Sprintf("%d 日均线（%.3f）在 %d 日均线（%.3f）之上，持有%s", f, fast, sl, slow, etfs.Name(code)),
				Metrics: map[string]float64{"ma_fast": fast, "ma_slow": slow}}
		}
		return etfTarget{Kind: "cash", Weights: map[string]float64{},
			Note:    fmt.Sprintf("%d 日均线（%.3f）在 %d 日均线（%.3f）之下，空仓", f, fast, sl, slow),
			Metrics: map[string]float64{"ma_fast": fast, "ma_slow": slow}}

	case "etf_abs_mom": // 绝对动量
		code := ev.p.str("code", "510300")
		lb, skip := int(ev.p.num("lookback", 230)), int(ev.p.num("skip", 20))
		m := ev.retSkip(code, lb, skip)
		if math.IsNaN(m) {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "行情不足，空仓"}
		}
		if m > 0 {
			return etfTarget{Kind: "asset", Weights: single(code),
				Note:    fmt.Sprintf("%s 12 个月动量（跳过最近 1 个月）为 %+.1f%%，持有", etfs.Name(code), m*100),
				Metrics: map[string]float64{"abs_mom": m * 100}}
		}
		return etfTarget{Kind: "cash", Weights: map[string]float64{},
			Note:    fmt.Sprintf("%s 12 个月动量（跳过最近 1 个月）为 %+.1f%%，空仓", etfs.Name(code), m*100),
			Metrics: map[string]float64{"abs_mom": m * 100}}

	case "etf_erba_tri": // 三标的轮动：近 N 日涨幅最大者，全跌则空仓
		pool, lb := ev.p.codes("pool"), int(ev.p.num("lookback", 20))
		best, bestMom := "", 0.0
		metrics := map[string]float64{}
		for _, c := range pool {
			m := ev.ret(c, lb)
			if math.IsNaN(m) {
				continue
			}
			metrics["mom_"+c] = m * 100
			if m > bestMom {
				best, bestMom = c, m
			}
		}
		if len(metrics) == 0 {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "行情不足，空仓"}
		}
		if best == "" {
			return etfTarget{Kind: "cash", Weights: map[string]float64{},
				Note: fmt.Sprintf("三只 ETF 近 %d 日都下跌，空仓", lb), Metrics: metrics}
		}
		return etfTarget{Kind: "asset", Weights: single(best),
			Note: fmt.Sprintf("%s 近 %d 日涨幅最大（%+.1f%%）", etfs.Name(best), lb, bestMom*100), Metrics: metrics}

	case "etf_mom_rot": // 13 日动量轮动
		pool, lb, maN := ev.p.codes("pool"), int(ev.p.num("lookback", 13)), int(ev.p.num("ma", 10))
		best, bestMom := "", math.Inf(-1)
		metrics := map[string]float64{}
		for _, c := range pool {
			m := ev.ret(c, lb)
			if math.IsNaN(m) {
				continue
			}
			metrics["mom_"+c] = m * 100
			ma := ev.sma(c, maN)
			if m <= 0 || math.IsNaN(ma) || ma <= 0 || ev.closeAt(c) <= ma || m <= bestMom {
				continue
			}
			best, bestMom = c, m
		}
		if best == "" {
			return etfTarget{Kind: "cash", Weights: map[string]float64{},
				Note: "标的池里没有「动量为正且收盘在 10 日均线之上」的 ETF，空仓", Metrics: metrics}
		}
		return etfTarget{Kind: "asset", Weights: single(best),
			Note: fmt.Sprintf("%s 近 %d 日动量最强（%+.1f%%）且在 %d 日均线之上", etfs.Name(best), lb, bestMom*100, maN), Metrics: metrics}

	case "etf_rsrs": // RSRS 评分轮动
		pool := ev.p.codes("pool")
		best, bestScore := "", 0.0
		metrics := map[string]float64{}
		for _, c := range pool {
			sc, r2 := ev.rsrs(c, 25)
			if math.IsNaN(sc) {
				continue
			}
			if r2 >= 0.8 { // 趋势很干净时用更短的窗口更灵敏
				sc, _ = ev.rsrs(c, 15)
			}
			if r := ev.rsi(c, 14); !math.IsNaN(r) && r > 95 {
				sc = 0 // 超买：过热不计分
			}
			if sc >= 25 {
				sc = 0 // 原文规则：得分过高（直线拉升）视为不可持续
			}
			metrics["rsrs_"+c] = sc
			if sc > bestScore {
				best, bestScore = c, sc
			}
		}
		if best == "" {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "标的池里没有评分为正的 ETF，空仓", Metrics: metrics}
		}
		return etfTarget{Kind: "asset", Weights: single(best),
			Note: fmt.Sprintf("%s 的 RSRS 评分最高（%.2f）", etfs.Name(best), bestScore), Metrics: metrics}

	case "etf_sector_rot": // 行业动量轮动
		codes := etfs.Codes(ev.p.str("group", "sector"))
		lb := int(ev.p.num("lookback", 20))
		best, bestMom := "", 0.0
		metrics := map[string]float64{}
		for _, c := range codes {
			m := ev.ret(c, lb)
			if math.IsNaN(m) {
				continue
			}
			metrics["mom_"+c] = m * 100
			if m > bestMom {
				best, bestMom = c, m
			}
		}
		if best == "" {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "行业 ETF 行情不足，空仓", Metrics: metrics}
		}
		if bestMom <= 0 {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "全部行业 ETF 近 20 日都下跌，空仓", Metrics: metrics}
		}
		return etfTarget{Kind: "asset", Weights: single(best),
			Note: fmt.Sprintf("%s 近 %d 日动量最强（%+.1f%%）", etfs.Name(best), lb, bestMom*100), Metrics: metrics}

	default: // 配置类：固定权重
		weights := ev.p.weights()
		if len(weights) == 0 {
			return etfTarget{Kind: "cash", Weights: map[string]float64{}, Note: "未配置权重"}
		}
		return etfTarget{Kind: "weights", Weights: normalizeWeights(weights), Note: "按固定权重配置", Metrics: map[string]float64{}}
	}
}

// closeAt 信号日（或之前最近一日）的收盘价。
func (ev *etfEval) closeAt(code string) float64 {
	e := ev.series[code]
	if e == nil {
		return math.NaN()
	}
	i := e.at(ev.date)
	if i < 0 {
		return math.NaN()
	}
	return e.Cl[i]
}

// ---------------------------------------------------------------------------
// 模拟器
// ---------------------------------------------------------------------------

// etfSim ETF 回测模拟器：份额 + 现金，按开盘价调到目标权重。
type etfSim struct {
	series   map[string]*EtfSeries
	fee      float64
	shares   map[string]float64
	cash     float64
	cur      *etfTarget
	switches []EtfSwitch // 目标持仓的变化记录（执行日 + 新目标）
}

// px code 在 date 当天 open / close 的价格；当天没有 K 线时 ok=false。
func (sm *etfSim) px(code, date string, atOpen bool) (float64, bool) {
	e := sm.series[code]
	if e == nil {
		return 0, false
	}
	i, ok := e.idx[date]
	if !ok || i < 0 {
		return 0, false
	}
	v := e.Cl[i]
	if atOpen {
		v = e.Open[i]
	}
	return v, v > 0
}

// lastClose 不晚于 date 的最近一个收盘价（估值用）。
func (sm *etfSim) lastClose(code, date string) float64 {
	e := sm.series[code]
	if e == nil {
		return 0
	}
	i := e.at(date)
	if i < 0 {
		return 0
	}
	return e.Cl[i]
}

// value 组合在 date 的市值（atOpen=true 按开盘价估值；当日无 K 线的标的沿用最近收盘）。
func (sm *etfSim) value(date string, atOpen bool) float64 {
	v := sm.cash
	for _, c := range sortedKeys(sm.shares) { // 按代码升序累加，结果才逐位可复现（见 sortedKeys）
		sh := sm.shares[c]
		if sh <= 0 {
			continue
		}
		if p, ok := sm.px(c, date, atOpen); ok {
			v += sh * p
		} else if lc := sm.lastClose(c, date); lc > 0 {
			v += sh * lc
		}
	}
	return v
}

// clipToSeries 把目标里完全没有行情的 ETF 剔除（权重清零）——否则配置类策略会因为一只缺数据的 ETF 永远换不了仓。
func clipToSeries(t *etfTarget, series map[string]*EtfSeries) {
	if t == nil {
		return
	}
	for c := range t.Weights {
		if e := series[c]; t.Weights[c] > 0 && (e == nil || len(e.Dates) == 0) {
			delete(t.Weights, c)
		}
	}
}

// atLimitOpen e 在 date 是否开盘封板：开盘价相对前一根 K 线收盘的涨幅到了涨停幅度（或跌幅到了跌停幅度）。
// 行情是前复权价，涨跌停价按不复权口径公布，没法逐分比较——用相对幅度判断，留 0.05% 的容差
// （ETF 报价三位小数，一元附近的品种舍入误差不超过 0.05%）。第一根 K 线没有昨收，不判。
func (sm *etfSim) atLimitOpen(e *EtfSeries, date string) (atUp, atDown bool) {
	i, ok := e.idx[date]
	if !ok || i <= 0 || e.Open[i] <= 0 || e.Cl[i-1] <= 0 {
		return false, false
	}
	pct := etfs.LimitPct(e.Code) - 0.0005
	gap := e.Open[i]/e.Cl[i-1] - 1
	return gap >= pct, gap <= -pct
}

// tradable 今天能不能按目标换仓：目标里的每只 ETF 当天都要有 K 线，否则整次换仓顺延到下一交易日开盘
// （每日出信号的策略顺延期间会换成最新的信号）；开盘封板的同样顺延——要买入或加仓的开盘涨停买不进，
// 要卖出或减仓的开盘跌停卖不出。2024-10-08 那种全线跳空高开的交易日，封板的 ETF 按开盘价"买到"是不成立的。
func (sm *etfSim) tradable(t *etfTarget, date string) bool {
	for c, w := range t.Weights {
		if w > 0 {
			if _, ok := sm.px(c, date, true); !ok {
				return false
			}
		}
	}
	total := sm.value(date, true)
	// blocked 这只 ETF 今天按开盘价能不能朝目标的方向成交
	blocked := func(code string) bool {
		e := sm.series[code]
		if e == nil {
			return false
		}
		p, _ := sm.px(code, date, true)
		target, cur := total*t.Weights[code], sm.shares[code]*p
		atUp, atDown := sm.atLimitOpen(e, date)
		switch {
		case target > cur+1e-12:
			return atUp
		case target < cur-1e-12:
			return atDown
		}
		return false
	}
	for c, w := range t.Weights {
		if w > 0 && blocked(c) {
			return false
		}
	}
	for c := range sm.shares {
		if t.Weights[c] <= 0 && blocked(c) {
			return false
		}
	}
	return true
}

// execute 以当日开盘价把组合调到目标权重：先卖后买，单边费率 fee。
func (sm *etfSim) execute(t *etfTarget, date string) {
	total := sm.value(date, true)
	for _, c := range sortedKeys(sm.shares) {
		sh := sm.shares[c]
		if sh <= 0 {
			continue
		}
		p, ok := sm.px(c, date, true)
		if !ok { // 当日无 K 线：卖不出，原样保留
			continue
		}
		sellVal := sh*p - total*t.Weights[c]
		if sellVal <= 1e-12 {
			continue
		}
		sm.shares[c] = sh - sellVal/p
		sm.cash += sellVal * (1 - sm.fee)
	}
	codes := make([]string, 0, len(t.Weights))
	for c, w := range t.Weights {
		if w > 0 {
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	for _, c := range codes {
		p, ok := sm.px(c, date, true)
		if !ok {
			continue
		}
		need := total*t.Weights[c] - sm.shares[c]*p
		if need <= 1e-9 || sm.cash <= 0 {
			continue
		}
		spend := math.Min(need, sm.cash/(1+sm.fee)) // 现金不足时量力而行
		sm.shares[c] += spend / p
		sm.cash -= spend * (1 + sm.fee)
	}
	if sm.cash < 0 && sm.cash > -1e-9 {
		sm.cash = 0
	}
	sm.cur = t
}

// etfIsCheckDay 日历序号为 idx 的交易日是不是「每 every 个交易日检查一次」的检查日。
// 回测（etfEveryDue）与实时信号的日程（etfCheckSchedule）都只认这一个定义——两边各写一遍时曾经差了一天。
func etfIsCheckDay(idx, every int) bool {
	return every > 0 && idx%every == every-1
}

// etfEveryDue 「每 every 个交易日检查一次」：回测区间里下标为 i 的交易日是不是检查日。
// base 为区间第一个交易日的日历序号（tradingDayIndex），所以检查日按日历序号固定，
// 与区间从哪天开始无关；shift 把检查日整体平移几个交易日，只用于相位对照（结果对起点有多敏感）。
func etfEveryDue(base, i, every, shift int) bool {
	return etfIsCheckDay(base+i+shift, every)
}

// etfEpoch 「每 N 个交易日检查一次」的交易日序号起点：上证指数的首个交易日（交易日历从这里开始）。
// 序号要在不同安装里一致，前提是交易日历都从这一天起——「同步指数」取的是全量历史（起止留空），不要改成只取近几年。
const etfEpoch = "1990-12-19"

// tradingDayIndex date 在交易日历里的序号（etfEpoch 当日为 0，之后每个开市日加 1）；
// date 不是开市日时，返回它之前最近一个开市日的序号。
//
// 为什么要有这个序号：「每 N 个交易日检查一次」如果从回测区间的第一天数起，同一个区间换个起始日结果就不同，
// 实时信号也无从知道今天是不是检查日。按日历序号对 N 取余，检查日就与回测起点无关，回测与实时信号用的是同一套日历。
func (s *Server) tradingDayIndex(ctx context.Context, date string) (int, error) {
	var n int64
	err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date < ?", etfEpoch, date).Count(&n).Error
	return int(n), err
}

// etfCheckSchedule 截至 latest（最新行情日）「每 every 个交易日检查一次」的日程：
// last 为最近一个检查日（latest 本身是检查日时就是 latest），next 为下一个检查日
// （交易日历没延伸到那么远时为空），isToday 表示 latest 是不是检查日。
func (s *Server) etfCheckSchedule(ctx context.Context, latest string, every int) (last, next string, isToday bool, err error) {
	idx, err := s.tradingDayIndex(ctx, latest)
	if err != nil {
		return "", "", false, err
	}
	// 距最近一个检查日过了几个交易日（latest 自己就是检查日时为 0）。检查日的序号 ≡ every−1，
	// 所以要从 latest 往回数 (idx % every + 1) 个交易日才落到检查日上。
	back := (idx%every + 1) % every
	last = latest
	if back > 0 {
		var prev []string
		if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
			Where("is_open = true AND date < ?", latest).Order("date DESC").Limit(back).Pluck("date", &prev).Error; err != nil {
			return "", "", false, err
		}
		if len(prev) < back {
			return "", "", false, fmt.Errorf("交易日历太短：找不到 %s 之前第 %d 个开市日", latest, back)
		}
		last = prev[back-1]
	}
	// 下一个检查日在 every − back 个交易日之后（今天是检查日时就是 every 个交易日之后）
	var fut []string
	steps := every - back
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date > ?", latest).Order("date ASC").Limit(steps).Pluck("date", &fut).Error; err != nil {
		return "", "", false, err
	}
	if len(fut) == steps {
		next = fut[len(fut)-1]
	}
	return last, next, back == 0, nil
}

// etfWeeklySchedule 截至 latest（最新行情日）「每周最后一个交易日检查一次」的日程：
// last 为最近一个检查日（latest 本身是本周最后一个交易日时就是 latest），next 为下一个检查日
// （交易日历没延伸到那一周时为空），isToday 表示 latest 是不是检查日。
//
// 「是不是本周最后一个交易日」要看本周之后还有没有开市日：没向后延伸的日历只到最新行情日为止，
// 这时按工作日推断（见 lastTradingDay）——与周度选股策略判断决策日用的是同一个函数。
func (s *Server) etfWeeklySchedule(ctx context.Context, latest string) (last, next string, isToday bool, err error) {
	t, err := time.ParseInLocation("2006-01-02", latest, time.Local)
	if err != nil {
		return "", "", false, fmt.Errorf("日期格式不对: %s", latest)
	}
	isoWeekday := (int(t.Weekday())+6)%7 + 1 // 周一 = 1 … 周日 = 7
	monday := t.AddDate(0, 0, 1-isoWeekday)
	if isToday, err = s.isLastTradeDayOfWeek(ctx, latest); err != nil {
		return "", "", false, err
	}
	if isToday {
		last, monday = latest, t.AddDate(0, 0, 8-isoWeekday) // 下一次检查在下一周
	} else {
		// 今天还在本周中间：上一次检查是上一周（或更早）的最后一个交易日
		var prev string
		if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
			Where("is_open = true AND date < ?", monday.Format("2006-01-02")).
			Order("date DESC").Limit(1).Pluck("date", &prev).Error; err != nil || prev == "" {
			return "", "", false, fmt.Errorf("交易日历太短：找不到 %s 之前的开市日", latest)
		}
		last = prev
	}
	// 下一次检查：那一周的最后一个交易日。日历要覆盖到那一周的周日才下得了结论——只覆盖到一半的话，
	// 后面还有没有开市日无从得知，宁可不给日期（信号说明里只写"沿用哪天的检查结果"）。
	sunday := monday.AddDate(0, 0, 6).Format("2006-01-02")
	var covered string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Select("COALESCE(MAX(date), '')").Scan(&covered).Error; err != nil {
		return "", "", false, err
	}
	if covered >= sunday {
		var fut []string
		if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
			Where("is_open = true AND date >= ? AND date <= ?", monday.Format("2006-01-02"), sunday).
			Order("date DESC").Limit(1).Pluck("date", &fut).Error; err != nil {
			return "", "", false, err
		}
		if len(fut) == 1 {
			next = fut[0]
		}
	}
	return last, next, isToday, nil
}

// etfCheckNote 实时信号里对检查日程的说明（检查周期写在策略规则里，这里只说今天的日程）。
func etfCheckNote(last, next string, isToday bool) string {
	switch {
	case isToday && next != "":
		return fmt.Sprintf("（今天是检查日，下一交易日开盘执行；下次检查 %s 收盘）", next)
	case isToday:
		return "（今天是检查日，下一交易日开盘执行）"
	case next != "":
		return fmt.Sprintf("（今天不是检查日：沿用 %s 收盘的检查结果；下次检查 %s 收盘、次日开盘执行）", last, next)
	}
	return fmt.Sprintf("（今天不是检查日：沿用 %s 收盘的检查结果）", last)
}

func isLastOfWeekDay(dates []string, i int) bool {
	return i+1 < len(dates) && weekOf(dates[i+1]) != weekOf(dates[i])
}

func isLastOfMonthDay(dates []string, i int) bool {
	return i+1 < len(dates) && dates[i+1][:7] != dates[i][:7]
}

// weeklyWinRate 按 ISO 周切分的净值上涨周占比（上涨的周数 / 总周数）；周数不足记 NaN。
func weeklyWinRate(curve []EquityPoint) float64 {
	weeks, wins := 0, 0
	prevNav, lastNav := 0.0, 0.0
	lastWk := ""
	for _, pt := range curve {
		wk := weekOf(pt.Date)
		if wk != lastWk && lastWk != "" && prevNav > 0 {
			weeks++
			if lastNav > prevNav {
				wins++
			}
			prevNav = lastNav
		} else if prevNav <= 0 {
			prevNav = pt.Strategy
		}
		lastWk, lastNav = wk, pt.Strategy
	}
	if lastWk != "" && prevNav > 0 && lastNav > 0 {
		weeks++
		if lastNav > prevNav {
			wins++
		}
	}
	if weeks == 0 {
		return math.NaN()
	}
	return float64(wins) / float64(weeks)
}

func btStats(curve []EquityPoint, rf float64) BacktestResult {
	peak, maxDD := math.Inf(-1), 0.0
	for _, pt := range curve {
		if pt.Strategy > peak {
			peak = pt.Strategy
		}
		if dd := (peak - pt.Strategy) / peak; dd > maxDD {
			maxDD = dd
		}
	}
	final := curve[len(curve)-1]
	years := float64(len(curve)) / 244.0
	annual := (math.Pow(final.Strategy, 1/years) - 1) * 100
	if final.Strategy <= 0 || math.IsInf(annual, 0) || math.IsNaN(annual) {
		annual = math.NaN()
	}
	return BacktestResult{
		OK:              true,
		Curve:           curve,
		TotalReturn:     (final.Strategy - 1) * 100,
		AnnualReturn:    annual,
		MaxDrawdown:     maxDD * 100,
		WinRate:         weeklyWinRate(curve),
		BenchmarkReturn: (final.Benchmark - 1) * 100,
		Sharpe:          weeklySharpe(curve, rf),
	}
}

// etfBacktestFull ETF 策略回测：返回统计、目标持仓变化记录与"截至区间末的下一目标"。
func (s *Server) etfBacktestFull(ctx context.Context, def *EtfStrategyDef, p BacktestParams) (*BacktestResult, []EtfSwitch, *etfTarget, error) {
	if def.kind == etfKindGrid {
		res, cur := s.gridBacktest(ctx, def, p)
		return res, nil, cur, nil
	}
	if p.FeeBps <= 0 {
		p.FeeBps = s.Cfg.FeeBps
	}
	params := s.etfParamsFor(ctx, def)
	end := p.EndDate
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}
	start := p.StartDate
	if start == "" {
		start = dateMinusDays(end, 365)
	}
	pool := params.poolCodes(def)
	series, err := s.loadEtfSeries(ctx, pool, dateMinusDays(start, 460), end)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(series) == 0 {
		return &BacktestResult{OK: false, Message: "ETF 行情缺失（先在「运行状态」页同步指数与 ETF）"}, nil, nil, nil
	}
	// 日历可能已延伸到下一年，只用标的池实际有行情的区间。
	first, last := "", ""
	for _, e := range series {
		if len(e.Dates) > 0 {
			if first == "" || e.Dates[0] < first {
				first = e.Dates[0]
			}
			last = max(last, e.Dates[len(e.Dates)-1])
		}
	}
	start, end = max(start, first), min(end, last)
	var dates []string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date <= ?", start, end).
		Order("date ASC").Pluck("date", &dates).Error; err != nil {
		return nil, nil, nil, err
	}
	var benchRows []database.IndexBar
	if err := s.DB.WithContext(ctx).
		Where("index_code = ? AND trade_date BETWEEN ? AND ? AND close > 0", adapterIndexCSI300, start, end).
		Order("trade_date ASC").Find(&benchRows).Error; err != nil {
		return nil, nil, nil, err
	}
	if len(benchRows) == 0 {
		return &BacktestResult{OK: false, Message: "沪深300 数据缺失（先同步指数）"}, nil, nil, nil
	}
	benchOf := make(map[string]float64, len(benchRows))
	for _, b := range benchRows {
		benchOf[b.TradeDate] = b.Close
	}

	// 策略和基准共用首末估值日；区间内偶缺指数收盘时沿用前值。
	for len(dates) > 0 && benchOf[dates[0]] == 0 {
		dates = dates[1:]
	}
	for len(dates) > 0 && benchOf[dates[len(dates)-1]] == 0 {
		dates = dates[:len(dates)-1]
	}
	if len(dates) < 30 {
		return &BacktestResult{OK: false, Message: "回测区间内交易日不足（ETF 行情自 " + first + " 起）"}, nil, nil, nil
	}

	// 「每 N 个交易日检查一次」的检查日：日期在交易日历里的序号对 N 取余（见 tradingDayIndex），与回测区间的起点无关。
	every := 0
	if def.kind != etfKindWeights {
		every = int(params.num("every", 0))
	}
	base := 0 // 区间第一个交易日的日历序号；daily / weekly 的策略用不到
	if every > 0 {
		if base, err = s.tradingDayIndex(ctx, dates[0]); err != nil {
			return nil, nil, nil, err
		}
	}

	// run 把回测跑一遍。shift 只用于「每 N 个交易日检查一次」的相位对照：把检查日整体平移几个交易日再跑一次，
	// 告诉使用者结果对检查日的起点有多敏感（N 个相位各跑一次，只要总收益）。
	run := func(shift int) (*BacktestResult, []EtfSwitch, *etfTarget) {
		due := func(i int) bool {
			switch {
			case every > 0:
				return etfEveryDue(base, i, every, shift)
			case def.Rebalance == RebalanceWeekly:
				return isLastOfWeekDay(dates, i)
			}
			return true
		}
		sm := &etfSim{series: series, fee: p.FeeBps / 10000, shares: map[string]float64{}, cash: 1.0}
		var pending *etfTarget
		curve := make([]EquityPoint, 0, len(dates))
		bench0, bnav := benchOf[dates[0]], 1.0
		for i, d := range dates {
			if i > 0 && pending != nil { // 上一交易日收盘的信号，今日开盘执行
				clipToSeries(pending, series)
				if sm.tradable(pending, d) {
					if !pending.sameAs(sm.cur) {
						sm.execute(pending, d)
						sm.switches = append(sm.switches, EtfSwitch{Date: d, Target: *pending})
					} else {
						sm.cur = pending
					}
					pending = nil
				}
			}
			nav := sm.value(d, false)
			if close := benchOf[d]; close > 0 {
				bnav = close / bench0
			}
			curve = append(curve, EquityPoint{Date: d, Strategy: nav, Benchmark: bnav})
			// 收盘后出信号：择时 / 轮动类按日、按周或每 N 个交易日检查，配置类只在建仓日与月末出再平衡指令。
			// 区间第一天总是出一次信号，否则开头要空等一个检查周期。
			if def.kind == etfKindWeights {
				if i == 0 || (def.Rebalance == RebalanceMonthly && isLastOfMonthDay(dates, i)) {
					t := etfTarget{Kind: "weights", Weights: normalizeWeights(params.weights()), Note: "按固定权重再平衡"}
					pending = &t
				}
			} else if i == 0 || due(i) {
				t := etfSignal(def, &etfEval{series: series, date: d, p: params})
				pending = &t
			}
		}
		res := btStats(curve, s.Cfg.RFAnnual)
		if len(sm.switches) > 60 {
			sm.switches = sm.switches[len(sm.switches)-60:]
		}
		cur := sm.cur
		if pending != nil {
			cur = pending // 区间末收盘刚出的信号，下一交易日执行
		}
		return &res, sm.switches, cur
	}
	res, switches, cur := run(0)
	if every > 1 { // N = 1 等于每天检查，没有相位可言
		res.PhaseReturns = []float64{res.TotalReturn} // 第一个：本系统检查日历的结果
		for shift := 1; shift < every; shift++ {
			other, _, _ := run(shift)
			if !other.OK {
				res.PhaseReturns = nil
				break
			}
			res.PhaseReturns = append(res.PhaseReturns, other.TotalReturn)
		}
	}
	return res, switches, cur, nil
}

// etfParamsFor 某策略在库里的参数（注册表默认值 ← strategies.params）。
func (s *Server) etfParamsFor(ctx context.Context, def *EtfStrategyDef) etfParams {
	var st database.Strategy
	_ = s.DB.WithContext(ctx).Where("code = ?", def.Code).First(&st).Error
	return parseEtfParams(def, json.RawMessage(st.Params))
}

// backtestEtf RunBacktestNow 的 ETF 分支：与选股类回测同一组统计口径。
func (s *Server) backtestEtf(ctx context.Context, p BacktestParams) (*BacktestResult, error) {
	def := EtfStrategyByCode(p.StrategyCode)
	if def == nil {
		return nil, fmt.Errorf("未知 ETF 策略: %s", p.StrategyCode)
	}
	res, _, _, err := s.etfBacktestFull(ctx, def, p)
	return res, err
}

// EtfSignalNow 某策略截至最新行情的目标持仓（下一交易日起执行），以及该策略近一年回测统计。
func (s *Server) EtfSignalNow(ctx context.Context, code string) (etfTarget, string, error) {
	def := EtfStrategyByCode(code)
	if def == nil {
		return etfTarget{}, "", fmt.Errorf("未知 ETF 策略: %s", code)
	}
	params := s.etfParamsFor(ctx, def)
	var latest string
	if err := s.DB.WithContext(ctx).Model(&database.EtfBar{}).
		Where("etf_code IN ?", params.poolCodes(def)).
		Select("COALESCE(MAX(trade_date), '')").Scan(&latest).Error; err != nil || latest == "" {
		return etfTarget{}, "", fmt.Errorf("ETF 行情缺失（先在「运行状态」页同步指数与 ETF）")
	}
	if def.kind == etfKindGrid {
		plan, err := s.GridPlanNow(ctx, code, defaultGridBudget, 0)
		if err != nil {
			return etfTarget{}, latest, err
		}
		return plan.target(), latest, nil
	}
	series, err := s.loadEtfSeries(ctx, params.poolCodes(def), dateMinusDays(latest, 460), latest)
	if err != nil {
		return etfTarget{}, latest, err
	}
	var target etfTarget
	if def.kind == etfKindWeights {
		target = etfTarget{Kind: "weights", Weights: normalizeWeights(params.weights()), Note: "按固定权重配置，每月首个交易日开盘再平衡"}
	} else {
		target = etfSignal(def, &etfEval{series: series, date: latest, p: params})
		if every := int(params.num("every", 0)); every > 0 {
			// 检查日按交易日历固定（与回测同一套日历）：今天不是检查日时，目标沿用上一次检查的结果。
			// 否则页面每天都在给"今天的第一名"，照着操作就成了每天轮动，与回测不是同一个策略。
			last, next, isToday, err := s.etfCheckSchedule(ctx, latest, every)
			if err != nil {
				return etfTarget{}, latest, err
			}
			if !isToday {
				target = etfSignal(def, &etfEval{series: series, date: last, p: params})
			}
			target.Note += etfCheckNote(last, next, isToday)
		} else if def.Rebalance == RebalanceWeekly {
			// 每周检查一次的策略也是同一个道理：今天不是本周最后一个交易日时，目标沿用上一周检查的结果。
			// 以前每天都按"今天收盘"重新排名——周一到周四页面上显示的是今天的第一名，而策略实际拿着的是
			// 上周五收盘选的那只，照着页面操作就成了每天轮动。
			last, next, isToday, err := s.etfWeeklySchedule(ctx, latest)
			if err != nil {
				return etfTarget{}, latest, err
			}
			if !isToday {
				target = etfSignal(def, &etfEval{series: series, date: last, p: params})
			}
			target.Note += etfCheckNote(last, next, isToday)
		}
	}
	return target, latest, nil
}

// ---------------------------------------------------------------------------
// 网格
// ---------------------------------------------------------------------------

// 网格的默认参数：剩余资金分 5 档，每格 = (1 − 底仓比例) / 5；预算缺省 10 万元。
const (
	gridLevels        = 5
	defaultGridBudget = 100_000.0
)

// gridState 网格模拟状态。资金按"初始资金 = 1"记账，展示时再乘预算。
type gridState struct {
	cash, shares float64 // 现金与持有份额
	base         float64 // 当前档位基准价：每成交一格上移 / 下移一档
	step, unit   float64 // 档位间距、每格金额
	buys, sells  int     // 已触发的买 / 卖格数
}

// newGridState 首日开盘以 basePct 建底仓，其余为现金。
func newGridState(open, basePct, step, unitPct float64) *gridState {
	return &gridState{cash: 1 - basePct, shares: basePct / open, base: open, step: step, unit: unitPct}
}

// stepDay 推进一个交易日：开盘跳空越过档位按开盘价成交，否则盘中触及档位按档位价成交。
// 每天最多触发一格、先卖后买——日线看不到盘中先后，取保守口径。
func (g *gridState) stepDay(open, high, low, fee float64) {
	switch {
	case high >= g.base*(1+g.step) && g.shares > 0:
		q := math.Min(g.unit/g.base, g.shares)
		price := math.Max(open, g.base*(1+g.step))
		g.cash += q * price * (1 - fee)
		g.shares -= q
		g.base *= 1 + g.step
		g.sells++
	case low <= g.base*(1-g.step) && g.cash >= g.unit:
		price := math.Min(open, g.base*(1-g.step))
		q := g.unit / price
		g.cash -= q * price * (1 + fee)
		g.shares += q
		g.base *= 1 - g.step
		g.buys++
	}
}

// simulateGrid 用一只 ETF 的 K 线回放网格：从下标 from 的开盘建仓，回放到 to（含）。
// 每个交易日的净值记入曲线；benchOf 可为 nil（基准记 1）。
func simulateGrid(e *EtfSeries, from, to int, step, basePct, fee float64, benchOf map[string]float64) (*gridState, []EquityPoint) {
	g := newGridState(e.Open[from], basePct, step, (1-basePct)/gridLevels)
	curve := make([]EquityPoint, 0, to-from+1)
	bench0 := benchOf[e.Dates[from]]
	for i := from; i <= to && i < len(e.Dates); i++ {
		if i > from {
			g.stepDay(e.Open[i], e.High[i], e.Low[i], fee)
		}
		nav := g.cash + g.shares*e.Cl[i]
		bnav := 1.0
		if bench0 > 0 && benchOf[e.Dates[i]] > 0 {
			bnav = benchOf[e.Dates[i]] / bench0
		}
		curve = append(curve, EquityPoint{Date: e.Dates[i], Strategy: nav, Benchmark: bnav})
	}
	return g, curve
}

// GridLevel 一档挂单参考。
type GridLevel struct {
	Side   string // buy | sell
	Price  float64
	Shares int64 // 按预算换算、向下取整到 100 份
	Amount float64
}

// GridPlan 网格计划：从起算日回放到最新，给出当前的档位与各档挂单参考。
type GridPlan struct {
	Code                        string
	AnchorDate                  string // 起算日（建底仓的日子）
	AnchorPrice                 float64
	BasePrice                   float64 // 当前档位基准价
	StepPct, BasePct            float64
	UnitAmount                  float64 // 每格金额（元）
	PositionPct                 float64 // 当前仓位占净值比例
	Nav                         float64 // 净值（初始 = 预算）
	NextBuyPrice, NextSellPrice float64
	Buys, Sells                 int
	Levels                      []GridLevel
	Curve                       []EquityPoint // 起算日至今的网格净值
	Benchmark                   []EquityPoint // 同窗口买入持有的净值（对照）
}

// target 把网格的当前状态表述成一个"目标"（供策略列表展示）。
func (p *GridPlan) target() etfTarget {
	return etfTarget{Kind: "grid", Weights: map[string]float64{},
		Note:    fmt.Sprintf("网格：当前仓位 %.0f%%，下一档买入 %.3f、卖出 %.3f", p.PositionPct*100, p.NextBuyPrice, p.NextSellPrice),
		Metrics: map[string]float64{"position_pct": p.PositionPct * 100, "next_buy": p.NextBuyPrice, "next_sell": p.NextSellPrice}}
}

// roundLot 份额向下取整到 100 份（场内基金最小交易单位）。
func roundLot(shares float64) int64 {
	if shares <= 0 {
		return 0
	}
	return int64(shares/100) * 100
}

// GridPlanNow 生成网格计划：budget 为总预算（元），anchorDays 为回放的交易日数（0 取默认 120）。
// 网格的状态取决于起算日，这里从 anchorDays 个交易日前开始回放到底，得到"今天应该挂在哪几档"。
func (s *Server) GridPlanNow(ctx context.Context, code string, budget float64, anchorDays int) (*GridPlan, error) {
	if budget <= 0 {
		budget = defaultGridBudget
	}
	if anchorDays <= 0 {
		anchorDays = 120
	}
	def := EtfStrategyByCode(code)
	if def == nil {
		return nil, fmt.Errorf("未知 ETF 策略: %s", code)
	}
	params := s.etfParamsFor(ctx, def)
	etc := params.str("code", "510300")
	step, basePct := params.num("step_pct", 0.05), params.num("base_pct", 0.5)
	latest := time.Now().Format("2006-01-02")
	series, err := s.loadEtfSeries(ctx, []string{etc}, dateMinusDays(latest, 460), latest)
	if err != nil {
		return nil, err
	}
	e := series[etc]
	if e == nil || len(e.Dates) < 30 {
		return nil, fmt.Errorf("ETF 行情缺失（先在「运行状态」页同步指数与 ETF）")
	}
	to := len(e.Dates) - 1
	from := to - anchorDays
	if from < 0 {
		from = 0
	}
	var benchRows []database.IndexBar
	_ = s.DB.WithContext(ctx).Where("index_code = ? AND trade_date >= ?", adapterIndexCSI300, e.Dates[from]).
		Order("trade_date ASC").Find(&benchRows).Error
	benchOf := make(map[string]float64, len(benchRows))
	for _, b := range benchRows {
		benchOf[b.TradeDate] = b.Close
	}
	g, curve := simulateGrid(e, from, to, step, basePct, s.Cfg.FeeBps/10000, benchOf)

	// 把"初始资金 = 1"换算成预算
	cash, shares, unit := g.cash*budget, g.shares*budget, g.unit*budget
	last := e.Cl[to]
	nav := cash + shares*last
	plan := &GridPlan{
		Code: etc, AnchorDate: e.Dates[from], AnchorPrice: e.Open[from], BasePrice: g.base,
		StepPct: step, BasePct: basePct, UnitAmount: unit,
		PositionPct:   shares * last / nav,
		Nav:           nav,
		NextBuyPrice:  g.base * (1 - step),
		NextSellPrice: g.base * (1 + step),
		Buys:          g.buys, Sells: g.sells,
		Curve: curve,
	}
	baseShares := float64(roundLot(budget * basePct / e.Open[from]))
	for k := 1; k <= gridLevels; k++ {
		bp := g.base * math.Pow(1-step, float64(k))
		bs := float64(roundLot(unit / bp))
		sp := g.base * math.Pow(1+step, float64(k))
		ss := float64(roundLot(unit / sp))
		if ss > float64(roundLot(baseShares/gridLevels)) {
			ss = float64(roundLot(baseShares / gridLevels))
		}
		plan.Levels = append(plan.Levels, GridLevel{Side: "sell", Price: sp, Shares: int64(ss), Amount: ss * sp})
		plan.Levels = append(plan.Levels, GridLevel{Side: "buy", Price: bp, Shares: int64(bs), Amount: bs * bp})
	}
	// 同窗口买入持有对照
	hold := make([]EquityPoint, 0, len(curve))
	for i, pt := range curve {
		hold = append(hold, EquityPoint{Date: pt.Date, Strategy: e.Cl[from+i] / e.Open[from], Benchmark: pt.Benchmark})
	}
	plan.Benchmark = hold
	return plan, nil
}

// gridBacktest 网格策略回测：区间首日开盘建仓，之后每天最多触发一格；基准为同窗口买入持有该 ETF。
func (s *Server) gridBacktest(ctx context.Context, def *EtfStrategyDef, p BacktestParams) (*BacktestResult, *etfTarget) {
	if p.FeeBps <= 0 {
		p.FeeBps = s.Cfg.FeeBps
	}
	params := s.etfParamsFor(ctx, def)
	code := params.str("code", "510300")
	step, basePct := params.num("step_pct", 0.05), params.num("base_pct", 0.5)
	end := p.EndDate
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}
	start := p.StartDate
	if start == "" {
		start = dateMinusDays(end, 365)
	}
	series, err := s.loadEtfSeries(ctx, []string{code}, start, end)
	if err != nil || series[code] == nil || len(series[code].Dates) < 30 {
		return &BacktestResult{OK: false, Message: "ETF 行情不足（先在「运行状态」页同步指数与 ETF）"}, nil
	}
	e := series[code]
	// 对照 = 同窗口买入持有该 ETF（把买入持有净值放进 Benchmark 列）
	curve := make([]EquityPoint, 0, len(e.Dates))
	g := newGridState(e.Open[0], basePct, step, (1-basePct)/gridLevels)
	for i := range e.Dates {
		if i > 0 {
			g.stepDay(e.Open[i], e.High[i], e.Low[i], p.FeeBps/10000)
		}
		curve = append(curve, EquityPoint{
			Date: e.Dates[i], Strategy: g.cash + g.shares*e.Cl[i], Benchmark: e.Cl[i] / e.Open[0],
		})
	}
	res := btStats(curve, s.Cfg.RFAnnual)
	res.Message = "基准为同窗口买入持有该 ETF"
	plan, err := s.GridPlanNow(ctx, def.Code, defaultGridBudget, 0)
	if err != nil {
		return &res, nil
	}
	t := plan.target()
	return &res, &t
}
