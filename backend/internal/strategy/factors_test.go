package strategy

import (
	"math"
	"testing"
	"time"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

func TestEPSCTTM(t *testing.T) {
	reports := []Report{
		{Period: "2025-09-30", Announce: "2025-10-28", EPS: 3.0}, // 三季报累计
		{Period: "2025-06-30", Announce: "2025-08-20", EPS: 2.0}, // 半年报累计
		{Period: "2025-03-31", Announce: "2025-04-25", EPS: 0.9},
		{Period: "2024-12-31", Announce: "2025-03-30", EPS: 3.5}, // 2024 年报
		{Period: "2024-09-30", Announce: "2024-10-26", EPS: 2.6},
		{Period: "2024-06-30", Announce: "2024-08-18", EPS: 1.8},
		{Period: "2024-03-31", Announce: "2024-04-24", EPS: 0.8},
	}
	// asOf 在三季报公告后：TTM = 2024年报 + 2025Q3 - 2024Q3 = 3.5 + 3.0 - 2.6 = 3.9
	if got := epsTTM(reports, "2025-11-01"); !almostEqualF(got, 3.9) {
		t.Fatalf("TTM(Q3 known) = %v, want 3.9", got)
	}
	// asOf 只到半年报：TTM = 3.5 + 2.0 - 1.8 = 3.7
	if got := epsTTM(reports, "2025-09-01"); !almostEqualF(got, 3.7) {
		t.Fatalf("TTM(H1 known) = %v, want 3.7", got)
	}
	// 最新可知为年报：直接取
	annualOnly := []Report{
		{Period: "2024-12-31", Announce: "2025-03-30", EPS: 3.5},
	}
	if got := epsTTM(annualOnly, "2025-06-01"); !almostEqualF(got, 3.5) {
		t.Fatalf("TTM(annual) = %v, want 3.5", got)
	}
	// 缺去年同期：NaN
	partial := []Report{
		{Period: "2025-06-30", Announce: "2025-08-20", EPS: 2.0},
		{Period: "2024-12-31", Announce: "2025-03-30", EPS: 3.5},
	}
	if got := epsTTM(partial, "2025-09-01"); !math.IsNaN(got) {
		t.Fatalf("TTM(missing same period) should be NaN, got %v", got)
	}
	// 前视偏差防护：asOf 早于全部公告日 → NaN
	if got := epsTTM(reports, "2024-01-01"); !math.IsNaN(got) {
		t.Fatalf("TTM(before announce) should be NaN, got %v", got)
	}
	// asOf 早于去年年报公告（2025-03-30）：最新可知是 2024Q3（公告 2024-10-26）
	// TTM = 2023年报(缺失) + 2024Q3 - 2023Q3(缺失) → NaN
	if got := epsTTM(reports, "2025-01-01"); !math.IsNaN(got) {
		t.Fatalf("TTM(incomplete) should be NaN, got %v", got)
	}
}

func TestLatestReportAnnounceAlign(t *testing.T) {
	reports := []Report{
		{Period: "2025-06-30", Announce: "2025-08-20", EPS: 2.0},
		{Period: "2025-03-31", Announce: "2025-04-25", EPS: 0.9},
	}
	// asOf 在 8/20 之前只能看到一季报
	rep, ok := latestReport(reports, "2025-05-01")
	if !ok || rep.Period != "2025-03-31" {
		t.Fatalf("latestReport = %+v ok=%v", rep, ok)
	}
	rep, ok = latestReport(reports, "2025-08-20")
	if !ok || rep.Period != "2025-06-30" {
		t.Fatalf("latestReport on announce day = %+v ok=%v", rep, ok)
	}
}

func TestPctRanks(t *testing.T) {
	vals := map[string]float64{"a": 1, "b": 2, "c": 3, "d": 4}
	r := pctRanks(vals)
	for k, want := range map[string]float64{"a": 0, "b": 1.0 / 3, "c": 2.0 / 3, "d": 1} {
		if !almostEqualF(r[k], want) {
			t.Fatalf("pct[%s]=%v want %v", k, r[k], want)
		}
	}
	// 并列取平均秩：两个 2 的分位应同为 (1+2)/2/3 = 0.5
	vals = map[string]float64{"a": 1, "b": 2, "c": 2, "d": 4}
	r = pctRanks(vals)
	if !almostEqualF(r["b"], 0.5) || !almostEqualF(r["c"], 0.5) {
		t.Fatalf("tie ranks: %v", r)
	}
	// NaN 不参与排名但保留 NaN
	vals = map[string]float64{"a": 1, "b": math.NaN(), "c": 3}
	r = pctRanks(vals)
	if !math.IsNaN(r["b"]) || !almostEqualF(r["a"], 0) || !almostEqualF(r["c"], 1) {
		t.Fatalf("nan handling: %v", r)
	}
}

func almostEqualF(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestScoreMultiFactorSelection(t *testing.T) {
	s := &Server{Cfg: config.Strategy{MinListDays: 365, MinAvgAmount: 0, IncludeSTAR: true, IncludeBSE: true}}

	// 构造 6 只股票、两个行业（每个 3 只，满足行业内分位的最小样本）
	mk := func(code, name, ind string, closes []float64) *StockSeries {
		dates := make([]string, len(closes)) // 最后一天 = 打分日
		for i := range dates {
			dates[i] = time.Date(2025, 12, 31-(len(dates)-1-i), 0, 0, 0, 0, time.Local).Format("2006-01-02")
		}
		ss := &StockSeries{Dates: dates, Closes: append([]float64{}, closes...),
			Amount: make([]float64, len(closes))}
		ss.Stock = database.Stock{Code: code, Name: name, Industry: ind, Exchange: "SH", ListDate: "2010-01-01"}
		return ss
	}
	up := make([]float64, 130)
	down := make([]float64, 130)
	for i := range up {
		up[i] = 100 * (1 + 0.002*float64(i))
		down[i] = 100 * (1 - 0.001*float64(i))
	}
	series := map[string]*StockSeries{
		"A1": mk("A1", "甲一", "白酒", up),
		"A2": mk("A2", "甲二", "白酒", up), // 与 A1 完全同价 → 并列
		"A3": mk("A3", "甲三", "白酒", down),
		"B1": mk("B1", "乙一", "银行", up),
		"B2": mk("B2", "乙二", "银行", down),
		"B3": mk("B3", "乙三", "银行", down),
	}
	reports := map[string][]Report{}
	for code := range series {
		reports[code] = []Report{
			{Period: "2025-06-30", Announce: "2025-08-20", EPS: 1.0, BPS: 10, ROE: 15, RevYoY: 10, ProfYoY: 10, GMargin: 30},
			{Period: "2024-12-31", Announce: "2025-03-30", EPS: 2.0},
			{Period: "2024-06-30", Announce: "2024-08-18", EPS: 1.0},
		}
	}
	params := MFParams{TopN: 4, IndustryCap: 2, Weights: map[string]float64{
		"momentum_20": 0.2, "momentum_60": 0.2, "value": 0.2, "quality": 0.1, "growth": 0.15, "low_vol": 0.15,
	}}
	selected := s.ScoreMultiFactor(series, reports, "2025-12-31", params)
	if len(selected) == 0 {
		t.Fatal("no candidates selected")
	}
	if len(selected) > params.TopN {
		t.Fatalf("too many selected: %d", len(selected))
	}
	// 行业限额：白酒最多 2 只
	counts := map[string]int{}
	for _, c := range selected {
		counts[c.Industry]++
	}
	if counts["白酒"] > 2 || counts["银行"] > 2 {
		t.Fatalf("industry cap violated: %v", counts)
	}
	// 动量上涨股应排名靠前（A1/B1 领先）
	if selected[0].Code != "A1" && selected[0].Code != "A2" && selected[0].Code != "B1" {
		t.Fatalf("top pick should be an uptrend stock, got %s", selected[0].Code)
	}
	for _, c := range selected {
		if c.Score < 0 || c.Score > 1 {
			t.Fatalf("score out of range: %s %v", c.Code, c.Score)
		}
	}
}

func TestPassPoolFilter(t *testing.T) {
	s := &Server{Cfg: config.Strategy{MinListDays: 365, MinAvgAmount: 50, IncludeSTAR: false, IncludeBSE: false}}
	base := func() *StockSeries {
		closes := make([]float64, 130)
		amounts := make([]float64, 130)
		for i := range closes {
			closes[i] = 10
			amounts[i] = 100
		}
		dates := make([]string, 130)
		for i := range dates {
			dates[i] = time.Date(2025, 12, 31-(len(dates)-1-i), 0, 0, 0, 0, time.Local).Format("2006-01-02")
		}
		return &StockSeries{Closes: closes, Amount: amounts, Dates: dates}
	}

	ss := base()
	ss.Stock = database.Stock{Code: "600001", Exchange: "SH", ListDate: "2010-01-01"}
	if !s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("normal stock should pass")
	}

	ss = base()
	ss.Stock = database.Stock{Code: "600002", Exchange: "SH", ListDate: "2010-01-01", IsST: true}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("ST should fail")
	}

	ss = base()
	ss.Stock = database.Stock{Code: "688001", Exchange: "SH", ListDate: "2010-01-01"}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("STAR should fail when excluded")
	}

	ss = base()
	ss.Stock = database.Stock{Code: "830001", Exchange: "BJ", ListDate: "2010-01-01"}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("BSE should fail when excluded")
	}

	ss = base()
	ss.Stock = database.Stock{Code: "600003", Exchange: "SH", ListDate: "2025-06-01"}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("recent listing should fail")
	}

	ss = base()
	ss.Stock = database.Stock{Code: "600004", Exchange: "SH", ListDate: "2010-01-01"}
	for i := range ss.Amount {
		ss.Amount[i] = 10 // 低成交额
	}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("low amount should fail")
	}

	ss = base()
	ss.Closes = ss.Closes[:50]
	ss.Amount = ss.Amount[:50]
	ss.Stock = database.Stock{Code: "600005", Exchange: "SH", ListDate: "2010-01-01"}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("insufficient history should fail")
	}

	// 退市整理期的股票：标志位没打上，名字里带"退"也要剔除
	for _, name := range []string{"国华退", "退市国化"} {
		ss = base()
		ss.Stock = database.Stock{Code: "600006", Exchange: "SH", ListDate: "2010-01-01", Name: name}
		if s.passPoolFilter(ss, "2025-12-31") {
			t.Fatalf("%s 在退市整理期，不应进股票池", name)
		}
	}

	// 决策日当天没有行情（停牌、已退市）：序列停在几个月前，"最后 20 根 K 线"还是那时的，不能留在池子里
	ss = base()
	ss.Dates = ss.Dates[:100] // 最后一天是 2025-10-22
	ss.Closes, ss.Amount = ss.Closes[:100], ss.Amount[:100]
	ss.Stock = database.Stock{Code: "600007", Exchange: "SH", ListDate: "2010-01-01"}
	if s.passPoolFilter(ss, "2025-12-31") {
		t.Fatal("决策日当天没有行情的股票不应进股票池")
	}
}
