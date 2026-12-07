package strategy

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

// ---- 合成数据工具 ----

// mkSeries 造一只股票的序列：closes 为前复权收盘，其余字段缺省由收盘推导；
// 可依次传入 opens、highs、lows、vols 覆盖。
func mkSeries(code, industry string, closes []float64, extra ...[]float64) *StockSeries {
	var opens, highs, lows, vols []float64
	for i, e := range extra {
		switch i {
		case 0:
			opens = e
		case 1:
			highs = e
		case 2:
			lows = e
		case 3:
			vols = e
		}
	}
	n := len(closes)
	dates := make([]string, n) // 最后一天必须是打分日（testScoreCtx 用 2026-06-30）：决策日当天没行情的股票不进股票池
	for i := range dates {
		dates[i] = time.Date(2026, 6, 30-(n-1-i), 0, 0, 0, 0, time.Local).Format("2006-01-02")
	}
	if opens == nil {
		opens = closes
	}
	if highs == nil {
		highs = closes
	}
	if lows == nil {
		lows = closes
	}
	if vols == nil {
		vols = make([]float64, n)
		for i := range vols {
			vols[i] = 1e6
		}
	}
	amount := make([]float64, n)
	for i := range amount {
		amount[i] = 5e7 // 20 日日均成交额 5000 万，稳过池过滤
	}
	return &StockSeries{
		Stock: database.Stock{Code: code, Name: code, Industry: industry, Exchange: "SZ", ListDate: "2010-01-01"},
		Dates: dates, Closes: closes, Opens: opens, Highs: highs, Lows: lows, Vols: vols, Amount: amount,
	}
}

// flatCloses n 天平稳收盘（每天涨 pct），用于控制波动率与动量。
func trendCloses(n int, start, pct float64) []float64 {
	out := make([]float64, n)
	out[0] = start
	for i := 1; i < n; i++ {
		out[i] = out[i-1] * (1 + pct)
	}
	return out
}

// zigzag 交替涨跌的序列（高波动）。
func zigzagCloses(n int, start, amp float64) []float64 {
	out := make([]float64, n)
	out[0] = start
	for i := 1; i < n; i++ {
		if i%2 == 1 {
			out[i] = out[i-1] * (1 + amp)
		} else {
			out[i] = out[i-1] * (1 - amp)
		}
	}
	return out
}

func testCfg() config.Strategy {
	return config.Strategy{MinListDays: 365, MinAvgAmount: 3e7, DefaultTopN: 10, IndustryCap: 3, FeeBps: 5}
}

// 新建一个不依赖数据库的打分上下文（因子表只用到内存里的序列）。
func testScoreCtx(t *testing.T, series map[string]*StockSeries, reports map[string][]Report,
	basics map[string]database.StockBasic) *scoreCtx {
	t.Helper()
	s := &Server{Cfg: testCfg()}
	return s.newScoreCtx(series, reports, "2026-06-30", basics, nil)
}

func codesOf(cs []Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Code
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- 注册表 ----

func TestRegistryCodesUniqueAndComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range stockStrategies {
		if seen[d.Code] {
			t.Fatalf("选股策略代码重复: %s", d.Code)
		}
		seen[d.Code] = true
		if d.score == nil || d.Rebalance == "" || d.Metrics == nil || d.Primary == "" {
			t.Fatalf("%s 定义不完整", d.Code)
		}
		found := false
		for _, m := range d.Metrics {
			found = found || m.Key == d.Primary
		}
		if !found {
			t.Fatalf("%s 的 Primary %s 不在 Metrics 里", d.Code, d.Primary)
		}
	}
	for _, d := range etfStrategies {
		if seen[d.Code] {
			t.Fatalf("ETF 策略代码重复: %s", d.Code)
		}
		seen[d.Code] = true
		if d.kind == "" || d.Category == "" {
			t.Fatalf("%s 定义不完整", d.Code)
		}
	}
	if StockStrategyByCode("div_lowvol") == nil || EtfStrategyByCode("etf_erba") == nil {
		t.Fatal("注册表应能按代码查到策略")
	}
}

// ---- 决策日 ----

func TestRebalanceDates(t *testing.T) {
	// 2026-09-28(一) ~ 2026-10-12(一)，国庆休市：09-30 是周最后一个交易日，也是月最后一个交易日
	dates := []string{"2026-09-28", "2026-09-29", "2026-09-30", "2026-10-08", "2026-10-09", "2026-10-12"}
	if got := rebalanceDates(dates, RebalanceWeekly); !eq(got, []string{"2026-09-30", "2026-10-09", "2026-10-12"}) {
		t.Fatalf("周决策日 = %v", got)
	}
	if got := rebalanceDates(dates, RebalanceMonthly); !eq(got, []string{"2026-09-30", "2026-10-12"}) {
		t.Fatalf("月决策日 = %v", got)
	}
}

// ---- 选股策略 ----

func TestScoreLowVolPicksLowestVolatility(t *testing.T) {
	series := map[string]*StockSeries{
		"A": mkSeries("A", "银行", trendCloses(200, 10, 0.0005)),
		"B": mkSeries("B", "银行", zigzagCloses(200, 10, 0.03)),
	}
	got := scoreLowVol(testScoreCtx(t, series, nil, nil), 2)
	if !eq(codesOf(got), []string{"A", "B"}) {
		t.Fatalf("低波动应先选波动更低的 A: %v", codesOf(got))
	}
	if got[0].Factors["vol60"] >= got[1].Factors["vol60"] {
		t.Fatalf("vol60 应递增: %v %v", got[0].Factors["vol60"], got[1].Factors["vol60"])
	}
	if got[0].Factors["rank"] != 1 || got[0].Score <= got[1].Score {
		t.Fatalf("第一名 rank=1 且分位最高: %+v", got[0].Factors)
	}
}

func TestScoreLowValFiltersPEWindow(t *testing.T) {
	// 收盘 10 元；EPS TTM 分别为 1（PE 10）、0.4（PE 25，超出 0~20）、-1（亏损）
	series := map[string]*StockSeries{
		"CHEAP": mkSeries("CHEAP", "家电", trendCloses(200, 10, 0)),
		"EXP":   mkSeries("EXP", "家电", trendCloses(200, 10, 0)),
		"LOSS":  mkSeries("LOSS", "家电", trendCloses(200, 10, 0)),
	}
	reports := map[string][]Report{
		"CHEAP": {{Period: "2025-12-31", Announce: "2026-03-01", EPS: 1, BPS: 5, ROE: 20}},
		"EXP":   {{Period: "2025-12-31", Announce: "2026-03-01", EPS: 0.4, BPS: 5, ROE: 8}},
		"LOSS":  {{Period: "2025-12-31", Announce: "2026-03-01", EPS: -1, BPS: 5, ROE: -20}},
	}
	got := scoreLowVal(testScoreCtx(t, series, reports, nil), 10)
	if !eq(codesOf(got), []string{"CHEAP"}) {
		t.Fatalf("只有 PE 在 (0,20] 的应入选: %v", codesOf(got))
	}
}

func TestScoreGrowthAndGrowthValue(t *testing.T) {
	series := map[string]*StockSeries{
		"G1": mkSeries("G1", "机械", trendCloses(200, 10, 0)),
		"G2": mkSeries("G2", "机械", trendCloses(200, 10, 0)),
		"G3": mkSeries("G3", "机械", trendCloses(200, 10, 0)),
	}
	rep := func(eps, roe, rev, prof float64) []Report {
		return []Report{{Period: "2025-12-31", Announce: "2026-03-01", EPS: eps, BPS: 5, ROE: roe, RevYoY: rev, ProfYoY: prof}}
	}
	reports := map[string][]Report{
		"G1": rep(1, 25, 10, 50),   // 高增长 + 低估值 + 高 ROE
		"G2": rep(0.2, 10, 10, 80), // 高增长但 PE 50
		"G3": rep(1, 5, 10, 35),    // 高增长 + 低估值，ROE 低
	}
	// 高增长按流通市值从大到小：G2 > G1 > G3；没有每日指标（流通市值）时选不出任何股票
	basics := map[string]database.StockBasic{
		"G1": {StockCode: "G1", CircMV: 3e10}, "G2": {StockCode: "G2", CircMV: 4e10}, "G3": {StockCode: "G3", CircMV: 1e10},
	}
	if got := scoreHighGrowth(testScoreCtx(t, series, reports, basics), 10); !eq(codesOf(got), []string{"G2", "G1", "G3"}) {
		t.Fatalf("高增长应按流通市值从大到小: %v", codesOf(got))
	}
	if got := scoreHighGrowth(testScoreCtx(t, series, reports, nil), 10); len(got) != 0 {
		t.Fatalf("缺少每日指标时不应有候选: %v", codesOf(got))
	}
	if got := scoreGrowthValue(testScoreCtx(t, series, reports, nil), 10); !eq(codesOf(got), []string{"G1", "G3"}) {
		t.Fatalf("高增长 + 低估值应为 G1、G3（按 ROE）: %v", codesOf(got))
	}
	if got := scoreHighROE(testScoreCtx(t, series, reports, nil), 10); got[0].Code != "G1" {
		t.Fatalf("ROE 最高应为 G1: %v", codesOf(got))
	}
}

func TestScoreMomentumAndOversold(t *testing.T) {
	// 前 126 天上涨、后 21 天下跌 → 半年动量为正，近 20 日为负
	upThenDown := append(trendCloses(180, 10, 0.004), trendCloses(21, 10*math.Pow(1.004, 179), -0.005)...)
	downThenUp := append(trendCloses(180, 10, -0.002), trendCloses(21, 10*math.Pow(0.998, 179), 0.005)...)
	series := map[string]*StockSeries{
		"UPDOWN": mkSeries("UPDOWN", "化工", upThenDown),
		"DOWNUP": mkSeries("DOWNUP", "化工", downThenUp),
	}
	sc := testScoreCtx(t, series, nil, nil)
	if got := scoreMomentum6M(sc, 2); got[0].Code != "UPDOWN" {
		t.Fatalf("6 个月动量应先选 UPDOWN: %v", codesOf(got))
	}
	if got := scoreOversold(sc, 2); got[0].Code != "UPDOWN" {
		t.Fatalf("超跌反弹应先选近 20 日跌幅最大的 UPDOWN: %v", codesOf(got))
	}
}

func TestScoreMABullRequiresStackedAverages(t *testing.T) {
	// 单边上涨：均线多头排列成立
	bull := trendCloses(200, 5, 0.003)
	// 近期快速下跌：MA5 < MA10 < MA20，不成立
	bear := append(trendCloses(150, 5, 0.002), trendCloses(50, 5*math.Pow(1.002, 149), -0.01)...)
	series := map[string]*StockSeries{
		"BULL": mkSeries("BULL", "消费", bull),
		"BEAR": mkSeries("BEAR", "消费", bear),
	}
	got := scoreMABull(testScoreCtx(t, series, nil, nil), 10)
	if !eq(codesOf(got), []string{"BULL"}) {
		t.Fatalf("只有 BULL 满足 MA5>MA10>MA20>MA60: %v", codesOf(got))
	}
	if got[0].Factors["ma_ratio"] <= 0 {
		t.Fatalf("多头排列下 MA5/MA60-1 应为正: %v", got[0].Factors)
	}
}

func TestScoreVolBreakout(t *testing.T) {
	c := trendCloses(200, 10, 0.001)
	h := append([]float64(nil), c...)
	h[199] = c[199] * 1.05 // 当日冲高，创 60 日新高
	v := make([]float64, 200)
	for i := range v {
		v[i] = 1e6
	}
	v[199] = 3e6 // 当日放量，量比 3
	series := map[string]*StockSeries{
		"BO":  mkSeries("BO", "电子", c, nil, h, nil, v),
		"NO":  mkSeries("NO", "电子", c, nil, nil, nil, nil), // 没有新高
		"LOW": mkSeries("LOW", "电子", c, nil, h, nil, nil),  // 新高但没放量
	}
	got := scoreVolBreakout(testScoreCtx(t, series, nil, nil), 10)
	if !eq(codesOf(got), []string{"BO"}) {
		t.Fatalf("只有 BO 同时满足新高 + 放量: %v", codesOf(got))
	}
	if math.Abs(got[0].Factors["vol_ratio"]-3) > 1e-3 {
		t.Fatalf("量比应约为 3: %v", got[0].Factors["vol_ratio"])
	}
}

func TestScoreMACDCross(t *testing.T) {
	// 先涨 100 天、急跌 20 天（DIF 跌到 DEA 之下）、再反弹 5 天：金叉发生在前一根 K 线上
	shape := func(upDays int) []float64 {
		c := trendCloses(100, 20, 0.003)
		c = append(c, trendCloses(20, c[99], -0.015)...)
		return append(c, trendCloses(upDays, c[119], 0.02)...)
	}
	series := map[string]*StockSeries{"CROSS": mkSeries("CROSS", "医药", shape(5))}
	got := scoreMACDCross(testScoreCtx(t, series, nil, nil), 10)
	if len(got) != 1 || got[0].Code != "CROSS" {
		t.Fatalf("应识别出金叉: %v", codesOf(got))
	}
	if ago := got[0].Factors["cross_ago"]; ago < 0 || ago > 2 {
		t.Fatalf("金叉应发生在近 3 根内: %v", ago)
	}
	// 反弹已经持续 8 天：金叉是 4 根之前的旧闻，不再入选
	series = map[string]*StockSeries{"OLD": mkSeries("OLD", "医药", shape(8))}
	if got := scoreMACDCross(testScoreCtx(t, series, nil, nil), 10); len(got) != 0 {
		t.Fatalf("旧金叉不应入选: %v", codesOf(got))
	}
	// 一路下跌：没有金叉
	series = map[string]*StockSeries{"DOWN": mkSeries("DOWN", "医药", trendCloses(200, 20, -0.003))}
	if got := scoreMACDCross(testScoreCtx(t, series, nil, nil), 10); len(got) != 0 {
		t.Fatalf("单边下跌不应出现金叉: %v", codesOf(got))
	}
}

func TestScoreDividendStrategies(t *testing.T) {
	series := map[string]*StockSeries{
		"HIGHVOL": mkSeries("HIGHVOL", "煤炭", zigzagCloses(200, 10, 0.02)),
		"LOWVOL":  mkSeries("LOWVOL", "银行", trendCloses(200, 10, 0.0005)),
	}
	basics := map[string]database.StockBasic{
		"HIGHVOL": {StockCode: "HIGHVOL", DVTtm: 9},
		"LOWVOL":  {StockCode: "LOWVOL", DVTtm: 5},
	}
	sc := testScoreCtx(t, series, nil, basics)
	if got := scoreHighDiv(sc, 10); got[0].Code != "HIGHVOL" || got[0].Factors["dv_ttm"] != 9 {
		t.Fatalf("高股息应先选股息率 9%% 的: %+v", got[0])
	}
	if got := scoreDivLowVol(sc, 10); got[0].Code != "LOWVOL" {
		t.Fatalf("红利低波应在高股息里选波动更低的: %v", codesOf(got))
	}
	// 没有每日指标：高股息选不出任何股票
	if got := scoreHighDiv(testScoreCtx(t, series, nil, nil), 10); len(got) != 0 {
		t.Fatalf("缺少每日指标时不应有候选: %v", codesOf(got))
	}
}

func TestScoreSmallCapUsesCircMV(t *testing.T) {
	series := map[string]*StockSeries{
		"BIG":   mkSeries("BIG", "地产", trendCloses(200, 10, 0)),
		"SMALL": mkSeries("SMALL", "地产", trendCloses(200, 10, 0)),
	}
	basics := map[string]database.StockBasic{
		"BIG":   {StockCode: "BIG", CircMV: 5e10},
		"SMALL": {StockCode: "SMALL", CircMV: 2e9},
	}
	got := scoreSmallCap(testScoreCtx(t, series, nil, basics), 10)
	if !eq(codesOf(got), []string{"SMALL", "BIG"}) || got[0].Factors["circ_mv"] != 20 {
		t.Fatalf("小市值应按流通市值升序，且以亿元展示: %+v", got)
	}
}

// 每日指标截面相对决策日最多旧 10 个自然日：再旧就不拿来选股。
func TestBasicsFresh(t *testing.T) {
	cases := []struct {
		snap, date string
		ok         bool
	}{
		{"2026-12-04", "2026-12-04", true},
		{"2026-11-27", "2026-12-04", true}, // 上周末的截面，隔 7 天
		{"2026-11-24", "2026-12-04", true}, // 整 10 天
		{"2026-11-23", "2026-12-04", false},
		{"2026-12-05", "2026-12-04", false}, // 比决策日还新：不可能出现，也不认
		{"", "2026-12-04", false},
	}
	for _, c := range cases {
		if got := basicsFresh(c.snap, c.date); got != c.ok {
			t.Fatalf("basicsFresh(%s, %s) = %v，期望 %v", c.snap, c.date, got, c.ok)
		}
	}
}

func TestTakeTopStableOnTies(t *testing.T) {
	series := map[string]*StockSeries{
		"B": mkSeries("B", "x", trendCloses(200, 10, 0)),
		"A": mkSeries("A", "x", trendCloses(200, 10, 0)),
		"C": mkSeries("C", "x", trendCloses(200, 10, 0)),
	}
	sc := testScoreCtx(t, series, nil, nil)
	items := []scoredItem{{code: "B", key: 1}, {code: "A", key: 1}, {code: "C", key: 2}}
	if got := codesOf(sc.takeTop(items, 3)); !eq(got, []string{"C", "A", "B"}) {
		t.Fatalf("同分应按代码升序，且高分在前: %v", got)
	}
}

func TestFactorsJSONSerializable(t *testing.T) {
	series := map[string]*StockSeries{"A": mkSeries("A", "银行", trendCloses(200, 10, 0.001))}
	got := scoreLowVol(testScoreCtx(t, series, nil, nil), 1)
	if _, err := json.Marshal(got[0].Factors); err != nil {
		t.Fatalf("因子明细应可序列化: %v", err)
	}
	for k, v := range got[0].Factors {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("因子 %s 不应是 NaN/Inf", k)
		}
	}
}
