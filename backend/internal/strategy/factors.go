// Package strategy 的因子计算：多因子打分、池过滤与选股。
// 口径见 docs/data-conventions.md：前复权价、公告日对齐、行业内分位标准化。
package strategy

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"stocker/backend/pkg/database"
)

// factorGroups 因子组：组内多指标取分位均值，组间按权重合成。
var factorGroups = []string{"momentum_20", "momentum_60", "value", "quality", "growth", "low_vol", "reversal"}

// StockSeries 一只股票的加载后序列（前复权）。
type StockSeries struct {
	Stock  database.Stock
	Dates  []string
	Closes []float64 // 前复权
	Amount []float64 // 元（原始）
	// 以下仅 loadSeriesOHLCV 填充（技术面策略需要，其余路径为空）
	Opens   []float64 // 前复权
	Highs   []float64 // 前复权
	Lows    []float64 // 前复权
	Vols    []float64 // 成交量（股，原始）
	factors []float64 // 原始复权因子（加载过程临时使用，flush 后置 nil）
}

// Report 按公告日对齐使用的财务报告（累计口径）。
type Report struct {
	Period   string // YYYY-MM-DD（报告期）
	Announce string
	EPS      float64
	BPS      float64
	ROE      float64
	RevYoY   float64
	ProfYoY  float64
	GMargin  float64
}

// epsTTM 滚动四季 EPS。东财 BASIC_EPS 为累计值：
// 年报直接取值；季报 = 上年年报 + 本期 - 去年同期。缺失返回 NaN。
// asOf 之前公告的报告才可用（防前视偏差）。
func epsTTM(reports []Report, asOf string) float64 {
	var known []Report
	for _, r := range reports {
		if r.Period != "" && r.Announce != "" && r.Announce <= asOf {
			known = append(known, r)
		}
	}
	if len(known) == 0 {
		return math.NaN()
	}
	sort.Slice(known, func(i, j int) bool { return known[i].Period > known[j].Period })
	latest := known[0]

	find := func(period string) (Report, bool) {
		for _, r := range known {
			if r.Period == period {
				return r, true
			}
		}
		return Report{}, false
	}

	if strings.HasSuffix(latest.Period, "12-31") {
		return latest.EPS
	}
	pa, okA := find(yearMinusOne(latest.Period) + "-12-31")
	sp, okS := find(yearMinusOne(latest.Period) + latest.Period[4:])
	if !okA || !okS {
		return math.NaN()
	}
	return pa.EPS + latest.EPS - sp.EPS
}

func yearMinusOne(period string) string {
	y, _ := strconv.Atoi(period[:4])
	return strconv.Itoa(y - 1)
}

// latestReport 最新可知报告（公告日 <= asOf）。
func latestReport(reports []Report, asOf string) (Report, bool) {
	var best Report
	found := false
	for _, r := range reports {
		if r.Period == "" || r.Announce == "" || r.Announce > asOf {
			continue
		}
		if !found || r.Period > best.Period {
			best, found = r, true
		}
	}
	return best, found
}

// pctRanks 截面分位（0~1，并列取平均秩；值越大分位越高）。
func pctRanks(vals map[string]float64) map[string]float64 {
	type item struct {
		key string
		val float64
	}
	items := make([]item, 0, len(vals))
	for k, v := range vals {
		if !math.IsNaN(v) {
			items = append(items, item{k, v})
		}
	}
	out := make(map[string]float64, len(vals))
	if len(items) < 2 {
		for k, v := range vals {
			if math.IsNaN(v) {
				out[k] = math.NaN()
			} else {
				out[k] = 0.5
			}
		}
		return out
	}
	sort.Slice(items, func(i, j int) bool { return items[i].val < items[j].val })
	n := len(items)
	i := 0
	for i < n {
		j := i
		for j+1 < n && items[j+1].val == items[i].val {
			j++
		}
		avgRank := float64(i+j) / 2 // 0-based 平均秩
		for k := i; k <= j; k++ {
			out[items[k].key] = avgRank / float64(n-1)
		}
		i = j + 1
	}
	for k, v := range vals {
		if math.IsNaN(v) {
			out[k] = math.NaN()
		}
	}
	return out
}

// groupScore 一组原始值 → 分位（direction=false 时值越小越好，反转分位）。
func groupScore(vals map[string]float64, higherBetter bool) map[string]float64 {
	ranks := pctRanks(vals)
	if higherBetter {
		return ranks
	}
	for k, v := range ranks {
		if !math.IsNaN(v) {
			ranks[k] = 1 - v
		}
	}
	return ranks
}

// mean 样本均值（忽略 NaN；全 NaN 返回 NaN）。
func mean(xs []float64) float64 {
	sum, n := 0.0, 0
	for _, x := range xs {
		if !math.IsNaN(x) {
			sum += x
			n++
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return sum / float64(n)
}

func stdLast(xs []float64, n int) float64 {
	if len(xs) < n+1 || n < 2 {
		return math.NaN()
	}
	tail := xs[len(xs)-n:]
	m := mean(tail)
	if math.IsNaN(m) {
		return math.NaN()
	}
	ss, c := 0.0, 0
	for _, x := range tail {
		if !math.IsNaN(x) {
			ss += (x - m) * (x - m)
			c++
		}
	}
	if c < 2 {
		return math.NaN()
	}
	return math.Sqrt(ss / float64(c-1))
}

func retOver(closes []float64, n int) float64 {
	if len(closes) < n+1 {
		return math.NaN()
	}
	prev := closes[len(closes)-1-n]
	if prev == 0 {
		return math.NaN()
	}
	return closes[len(closes)-1]/prev - 1
}
