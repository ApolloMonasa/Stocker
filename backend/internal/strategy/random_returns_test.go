package strategy

import (
	"context"
	"math"
	"reflect"
	"testing"

	"stocker/backend/pkg/database"
)

// 「换一批股票」的随机对照：每个执行日从全部候选里随机抽取与实际持仓同样只数，重复多次的区间收益。
// 只筛不排的策略（满足条件的有几百只、只买 10 只）单次回测的数字主要反映挑中了哪几只，这个区间把这件事摆出来。

func TestPickWithIndustryCap(t *testing.T) {
	// 同分按代码升序排序之后：前 3 只里行业甲最多 2 只
	ranked := []string{"a1", "a2", "a3", "b1", "c1"}
	indOf := map[string]string{"a1": "甲", "a2": "甲", "a3": "甲", "b1": "乙", "c1": "丙"}
	got := pickWithIndustryCap(ranked, func(c string) string { return indOf[c] }, 3, 2)
	if want := []string{"a1", "a2", "b1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("行业限额: %v，期望 %v", got, want)
	}
	// 不足 topN 就有多少取多少
	if got := pickWithIndustryCap(ranked, func(c string) string { return indOf[c] }, 10, 2); len(got) != 4 {
		t.Fatalf("有多少取多少: %v", got)
	}
}

// 合成两只股票：执行日开盘都是 100，区间末 X 收 110、Y 收 90。只买 1 只时，任何一次随机对照的收益只能是 +10% 或 -10%。
func randomTestFixtures() ([]string, map[string]*btStock, map[string]float64) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02"}
	mk := func(code string, last float64) *btStock {
		st := &btStock{code: code, dates: dates, closes: []float64{100, 100, last},
			opens: []float64{100, 100, last}, amount: []float64{1, 1, 1}, adj: []float64{1, 1, 1}}
		st.idxOf = map[string]int{dates[0]: 0, dates[1]: 1, dates[2]: 2}
		return st
	}
	stocks := map[string]*btStock{"X": mk("X", 110), "Y": mk("Y", 90)}
	bench := map[string]float64{dates[0]: 1, dates[1]: 1, dates[2]: 1}
	return dates, stocks, bench
}

func TestRandomPortfolioReturns(t *testing.T) {
	dates, stocks, bench := randomTestFixtures()
	// 候选不多于持仓数：没有"换一批"可言
	if got, _ := randomPortfolioReturns(dates, map[string][]string{dates[1]: {"X"}},
		map[string][]string{dates[1]: {"X"}}, stocks, bench, 0); got != nil {
		t.Fatalf("没有可换的候选时不应返回随机对照: %v", got)
	}
	portfolios := map[string][]string{dates[1]: {"X"}}
	ranked := map[string][]string{dates[1]: {"X", "Y"}}
	got, avg := randomPortfolioReturns(dates, portfolios, ranked, stocks, bench, 0)
	if len(got) != randomRuns {
		t.Fatalf("应有 %d 次随机对照: %v", randomRuns, got)
	}
	for i, r := range got {
		if math.Abs(r-10) > 1e-9 && math.Abs(r+10) > 1e-9 {
			t.Fatalf("只买 1 只（X 或 Y）时收益只能是 +10%% 或 -10%%，第 %d 次是 %v", i, r)
		}
		if i > 0 && got[i-1] > r {
			t.Fatalf("应按收益升序: %v", got)
		}
	}
	if got[0] == got[len(got)-1] {
		t.Fatalf("30 次里 X、Y 都该出现过: %v", got)
	}
	if avg != 2 {
		t.Fatalf("候选平均数应为 2（X、Y）: %d", avg)
	}
	// 种子固定：两次结果相同
	again, _ := randomPortfolioReturns(dates, portfolios, ranked, stocks, bench, 0)
	if !reflect.DeepEqual(got, again) {
		t.Fatalf("随机对照应可复现: %v / %v", got, again)
	}
}

// 真实行情上的随机对照：均线多头排列（满足条件的股票很多、只买 10 只——注册表里专门提醒过"取哪 10 只影响大"）。
//   - 有 30 个值、升序，且两次回测完全相同（随机数种子固定）；
//   - ETF 策略不做这个对照；
//   - 机器学习策略同样带随机对照（它的全部候选来自模型打分）。
//
// 未设置 STOCKER_TEST_DATABASE_URL 时跳过；-short 时跳过较慢的机器学习部分。
func TestBacktestRandomReturns(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	var latest string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&latest)
	if latest < "2026-12-04" {
		t.Skipf("行情只到 %s，本测试按截至 2026-12-04 的开发库写的", latest)
	}
	run := func(code, start, end string) *BacktestResult {
		res, err := s.RunBacktestNow(ctx, BacktestParams{StartDate: start, EndDate: end, FeeBps: s.Cfg.FeeBps, StrategyCode: code})
		if err != nil || !res.OK {
			t.Fatalf("%s: %v %+v", code, err, res)
		}
		return res
	}
	const start, end = "2026-10-26", "2026-12-04"
	a := run("ma_bull", start, end)
	b := run("ma_bull", start, end)
	if len(a.RandomReturns) != randomRuns || !reflect.DeepEqual(a.RandomReturns, b.RandomReturns) || a.TotalReturn != b.TotalReturn {
		t.Fatalf("均线多头排列应带 %d 个可复现的随机对照: %v / %v", randomRuns, a.RandomReturns, b.RandomReturns)
	}
	for i := 1; i < len(a.RandomReturns); i++ {
		if a.RandomReturns[i-1] > a.RandomReturns[i] {
			t.Fatalf("随机对照应升序: %v", a.RandomReturns)
		}
	}
	lo, hi := a.RandomReturns[0], a.RandomReturns[len(a.RandomReturns)-1]
	if hi-lo < 5 {
		t.Fatalf("候选几百只、只买 10 只的策略，换一批股票的收益差别应当很大，实际区间只有 %.1f ~ %.1f", lo, hi)
	}
	if a.RandomCandidates < 50 {
		t.Fatalf("均线多头排列满足条件的股票应有几百只，候选平均数 %d", a.RandomCandidates)
	}
	if res := run("etf_erba", start, end); res.RandomReturns != nil {
		t.Fatalf("ETF 策略不应带随机对照: %v", res.RandomReturns)
	}
	if testing.Short() {
		t.Skip("-short：跳过较慢的机器学习回测")
	}
	m := run("logreg", start, end)
	if len(m.RandomReturns) != randomRuns {
		t.Fatalf("机器学习策略也应带随机对照: %v", m.RandomReturns)
	}
}
