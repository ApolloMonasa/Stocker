package strategy

import (
	"math"
	"sort"

	"stocker/backend/pkg/database"
)

// RawFactors 单只股票的原始因子值（截面时点）。
type RawFactors struct {
	M20, M60  float64 // 20/60 日动量
	PE, PB    float64 // 由 eps_ttm / bps 推导
	ROE, GM   float64
	Rev, Prof float64
	Vol       float64 // 60 日日收益波动
	AvgAmount float64 // 20 日日均成交额
	Rev20     float64 // 短期反转：-20 日涨幅（越高越超跌）
	IdioVol   float64 // 60 日特质波动：对沪深300 回归残差 std
	TurnTrend float64 // 量能趋势：20 日日均额 / 60 日日均额 - 1
}

// 因子组的底层指标选择（value=pe+pb 低更好；quality=roe+gm；growth=rev+prof）。
type groupPick struct {
	higherBetter bool
	pick         func(f RawFactors) float64
}

var groupPicks = map[string][]groupPick{
	"momentum_20": {{true, func(f RawFactors) float64 { return f.M20 }}},
	"momentum_60": {{true, func(f RawFactors) float64 { return f.M60 }}},
	"value":       {{false, func(f RawFactors) float64 { return f.PE }}, {false, func(f RawFactors) float64 { return f.PB }}},
	"quality":     {{true, func(f RawFactors) float64 { return f.ROE }}, {true, func(f RawFactors) float64 { return f.GM }}},
	"growth":      {{true, func(f RawFactors) float64 { return f.Rev }}, {true, func(f RawFactors) float64 { return f.Prof }}},
	"low_vol":     {{false, func(f RawFactors) float64 { return f.Vol }}},
	"reversal":    {{true, func(f RawFactors) float64 { return f.Rev20 }}},
	"idio_vol":    {{false, func(f RawFactors) float64 { return f.IdioVol }}},
	"turnover":    {{true, func(f RawFactors) float64 { return f.TurnTrend }}},
}

// FactorFields 截面因子表：等权策略与 ML 特征共用。
type FactorFields struct {
	Pool map[string]*StockSeries // 通过池过滤的股票
	Raw  map[string]RawFactors
	// Ind: code -> 组 -> 行业内分位（行业<5 只时回退全市场分位）
	Ind map[string]map[string]float64
	// Mkt: code -> 组 -> 全市场分位
	Mkt map[string]map[string]float64
	// MktAmount: code -> 成交额全市场分位（ML 特征）
	MktAmount map[string]float64
	// MktIdioVol / MktTurnTrend: 特质波动（高=波动大）/ 量能趋势（高=放量）全市场分位（ML 特征）
	MktIdioVol   map[string]float64
	MktTurnTrend map[string]float64
}

// FactorOptions 截面因子表的可选行为（策略参数驱动）。
type FactorOptions struct {
	// Neutralize 因子中性化模式：NeutralizeNone（默认，行为兼容）或
	// NeutralizeStyleIndustry（原始值截面回归剥离规模代理与行业后取残差，再做分位）。
	Neutralize string
}

// computeFactorFields 计算某决策日的截面因子表（口径与等权策略一致）。
// benchRet：沪深300 日收益（date -> ret），用于特质波动率；可为 nil（该因子记 NaN）。
func (s *Server) computeFactorFields(series map[string]*StockSeries, reports map[string][]Report, dataDate string, benchRet map[string]float64, opts FactorOptions) *FactorFields {
	pool := make(map[string]*StockSeries)
	for code, ss := range series {
		if s.passPoolFilter(ss, dataDate) {
			pool[code] = ss
		}
	}

	raw := make(map[string]RawFactors, len(pool))
	for code, ss := range pool {
		close_ := ss.Closes[len(ss.Closes)-1]
		rep, ok := latestReport(reports[code], dataDate)
		if !ok {
			continue
		}
		ttm := epsTTM(reports[code], dataDate)
		pe, pb := math.NaN(), math.NaN()
		if ttm > 0 && close_ > 0 {
			pe = close_ / ttm
		}
		if rep.BPS > 0 && close_ > 0 {
			pb = close_ / rep.BPS
		}
		rets := make([]float64, len(ss.Closes))
		for i := 1; i < len(ss.Closes); i++ {
			if ss.Closes[i-1] != 0 {
				rets[i] = ss.Closes[i]/ss.Closes[i-1] - 1
			} else {
				rets[i] = math.NaN()
			}
		}
		n := len(ss.Amount)
		avgAmt, avgAmt60 := math.NaN(), math.NaN()
		if n >= 20 {
			sum := 0.0
			for _, a := range ss.Amount[n-20:] {
				sum += a
			}
			avgAmt = sum / 20
		}
		if n >= 60 {
			sum := 0.0
			for _, a := range ss.Amount[n-60:] {
				sum += a
			}
			avgAmt60 = sum / 60
		}
		turnTrend := math.NaN()
		if avgAmt60 > 0 {
			turnTrend = avgAmt/avgAmt60 - 1
		}
		raw[code] = RawFactors{
			M20: retOver(ss.Closes, 20), M60: retOver(ss.Closes, 60),
			PE: pe, PB: pb, ROE: rep.ROE, GM: rep.GMargin,
			Rev: rep.RevYoY, Prof: rep.ProfYoY,
			Vol: stdLast(rets, 60), AvgAmount: avgAmt,
			Rev20:     -retOver(ss.Closes, 20),
			IdioVol:   idioVol(ss.Dates, rets, benchRet, 60),
			TurnTrend: turnTrend,
		}
	}

	byIndustry := groupCodes(pool)

	fields := &FactorFields{Pool: pool, Raw: raw,
		Ind: make(map[string]map[string]float64, len(raw)),
		Mkt: make(map[string]map[string]float64, len(raw)),
	}
	for c := range raw {
		fields.Ind[c] = make(map[string]float64, len(groupPicks)+1)
		fields.Mkt[c] = make(map[string]float64, len(groupPicks))
	}

	// 因子中性化（可选）：对每个底层指标在全截面做一次回归取残差，
	// 之后的全市场/行业内分位均基于残差值——回归必须用全截面，行业子集内
	// 重新回归会使哑变量退化，故子集只做值过滤（见 subsetVals）。
	nz := buildStyleNeutralizer(opts.Neutralize, pool, raw)

	for group, picks := range groupPicks {
		// 每个底层指标：全截面原始值 →（可选）中性化残差
		pickVals := make([]map[string]float64, len(picks))
		for i, p := range picks {
			pickVals[i] = nz.apply(mapPick(raw, p.pick))
		}
		// 全市场分位：组内多指标取分位均值
		var mktVals map[string]float64
		if len(picks) == 1 {
			mktVals = groupScore(pickVals[0], picks[0].higherBetter)
		} else {
			rs := make([]map[string]float64, len(picks))
			for i, p := range picks {
				rs[i] = groupScore(pickVals[i], p.higherBetter)
			}
			mktVals = avgRanks(rs)
		}
		// 行业内分位（小行业回退全市场）
		for _, indCodes := range byIndustry {
			if len(indCodes) < 5 {
				for _, c := range indCodes {
					if _, ok := raw[c]; ok {
						fields.Mkt[c][group] = mktVals[c]
						fields.Ind[c][group] = mktVals[c]
					}
				}
				continue
			}
			var indVals map[string]float64
			if len(picks) == 1 {
				indVals = groupScore(subsetVals(pickVals[0], indCodes), picks[0].higherBetter)
			} else {
				rs := make([]map[string]float64, len(picks))
				for i, p := range picks {
					rs[i] = groupScore(subsetVals(pickVals[i], indCodes), p.higherBetter)
				}
				indVals = avgRanks(rs)
			}
			for _, c := range indCodes {
				if _, ok := raw[c]; ok {
					fields.Mkt[c][group] = mktVals[c]
					fields.Ind[c][group] = indVals[c]
				}
			}
		}
	}

	// 成交额 / 特质波动 / 量能趋势全市场分位（ML 特征）
	fields.MktAmount = groupScore(mapPick(raw, func(f RawFactors) float64 { return f.AvgAmount }), true)
	fields.MktIdioVol = groupScore(mapPick(raw, func(f RawFactors) float64 { return f.IdioVol }), true)
	fields.MktTurnTrend = groupScore(mapPick(raw, func(f RawFactors) float64 { return f.TurnTrend }), true)
	return fields
}

// idioVol 60 日特质波动：个股日收益对沪深300 日收益 OLS 回归（r = α + β·r_b + ε）的残差标准差。
// benchRet 为 nil 或重叠样本 < 20 时返回 NaN。
func idioVol(dates []string, rets []float64, benchRet map[string]float64, window int) float64 {
	if benchRet == nil {
		return math.NaN()
	}
	type pair struct{ bench, stock float64 }
	pairs := make([]pair, 0, window)
	for i := len(rets) - 1; i >= 1 && len(pairs) < window; i-- {
		r := rets[i]
		if math.IsNaN(r) {
			continue
		}
		br, ok := benchRet[dates[i]]
		if !ok || math.IsNaN(br) {
			continue
		}
		pairs = append(pairs, pair{bench: br, stock: r})
	}
	if len(pairs) < 20 {
		return math.NaN()
	}
	n := float64(len(pairs))
	var sx, sy, sxx, sxy float64
	for _, p := range pairs {
		sx += p.bench
		sy += p.stock
		sxx += p.bench * p.bench
		sxy += p.bench * p.stock
	}
	den := n*sxx - sx*sx
	if math.Abs(den) < 1e-18 {
		return math.NaN()
	}
	beta := (n*sxy - sx*sy) / den
	alpha := (sy - beta*sx) / n
	var ss float64
	for _, p := range pairs {
		e := p.stock - (alpha + beta*p.bench)
		ss += e * e
	}
	return math.Sqrt(ss / (n - 2))
}

// loadBenchDailyRets 沪深300 日收益（date -> ret）。特质波动率因子使用。DB 不可用时返回 nil（该因子记 NaN）。
func (s *Server) loadBenchDailyRets(beg, end string) map[string]float64 {
	if s.DB == nil {
		return nil
	}
	var bars []database.IndexBar
	if err := s.DB.Where("index_code = ? AND trade_date BETWEEN ? AND ?", adapterIndexCSI300, beg, end).
		Order("trade_date ASC").Find(&bars).Error; err != nil {
		return nil
	}
	closes := make(map[string]float64, len(bars))
	for _, b := range bars {
		closes[b.TradeDate] = b.Close
	}
	return benchRetsFromCloses(closes)
}

// benchRetsFromCloses 收盘 map -> 日收益 map（按日期排序后相邻差分）。
func benchRetsFromCloses(closes map[string]float64) map[string]float64 {
	dates := make([]string, 0, len(closes))
	for d := range closes {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	rets := make(map[string]float64, len(dates))
	for i := 1; i < len(dates); i++ {
		prev, cur := closes[dates[i-1]], closes[dates[i]]
		if prev > 0 {
			rets[dates[i]] = cur/prev - 1
		}
	}
	return rets
}

func mapPick(raw map[string]RawFactors, pick func(RawFactors) float64) map[string]float64 {
	out := make(map[string]float64, len(raw))
	for c, f := range raw {
		out[c] = pick(f)
	}
	return out
}

// subsetVals 从全截面值表中过滤行业子集（与 mapPick(subRaw) 等价，供中性化后复用同一组残差）。
func subsetVals(vals map[string]float64, codes []string) map[string]float64 {
	out := make(map[string]float64, len(codes))
	for _, c := range codes {
		if v, ok := vals[c]; ok {
			out[c] = v
		}
	}
	return out
}

// avgRanks 多指标分位取均值（NaN 跳过，全 NaN 则 NaN）。
func avgRanks(rs []map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(rs[0]))
	for c := range rs[0] {
		sum, n := 0.0, 0
		for _, r := range rs {
			if v, ok := r[c]; ok && !math.IsNaN(v) {
				sum += v
				n++
			}
		}
		if n > 0 {
			out[c] = sum / float64(n)
		} else {
			out[c] = math.NaN()
		}
	}
	return out
}
