package strategy

import (
	"context"
	"math"
	"testing"

	"stocker/backend/pkg/database"
)

// 持仓在当天没有 K 线（停牌，或者日历上是交易日、行情还没到）时按最近一根 K 线的收盘价估值，不能按 0 算。
// 合成两只股票：A 天天有行情，B 在 d2 停牌一天。d1 开盘各买一半，d2 的净值里 B 仍按 d1 的收盘价 50 算。
func TestSimulateStockValuesSuspendedAtLastClose(t *testing.T) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03"}
	mk := func(code string, has map[int]bool, closes map[int]float64) *btStock {
		st := &btStock{code: code, idxOf: map[string]int{}}
		for i, d := range dates {
			if !has[i] {
				continue
			}
			st.dates = append(st.dates, d)
			st.closes = append(st.closes, closes[i])
			st.opens = append(st.opens, closes[i])
			st.amount = append(st.amount, 1)
			st.adj = append(st.adj, 1)
			st.idxOf[d] = len(st.dates) - 1
		}
		return st
	}
	all := map[int]bool{0: true, 1: true, 2: true, 3: true}
	a := mk("A", all, map[int]float64{0: 100, 1: 100, 2: 110, 3: 110})
	b := mk("B", map[int]bool{0: true, 1: true, 3: true}, map[int]float64{0: 50, 1: 50, 3: 55}) // d2 停牌
	stocks := map[string]*btStock{"A": a, "B": b}
	bench := map[string]float64{dates[0]: 1, dates[1]: 1, dates[2]: 1, dates[3]: 1}
	sim := simulateStock(dates, map[string][]string{dates[1]: {"A", "B"}}, stocks, bench, 0)

	nav := func(i int) float64 { return sim.curve[i].Strategy }
	if math.Abs(nav(2)-1.05) > 1e-12 { // 0.5 × 110/100 + 0.5 × 50/50
		t.Fatalf("停牌日净值应把 B 按停牌前收盘价估值（1.05），实际 %v", nav(2))
	}
	if math.Abs(nav(3)-1.10) > 1e-12 { // 复牌后按复牌收盘价：0.55 + 0.5 × 55/50
		t.Fatalf("复牌日净值应为 1.10，实际 %v", nav(3))
	}
	if sim.maxDD > 1e-12 {
		t.Fatalf("这条净值一路向上，不应有回撤: %v", sim.maxDD)
	}
	// 整个市场都没有行情的一天：净值沿用前一日
	noData := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-04"}
	none := map[string]*btStock{"A": mk("A", map[int]bool{0: true, 1: true}, map[int]float64{0: 100, 1: 100})}
	// 指数在最后一天也没有行情：基准净值同样沿用前一日（否则"沪深300 同期"会显示成 0%）
	benchNoLast := map[string]float64{noData[0]: 4000, noData[1]: 4000, noData[2]: 4040}
	sim = simulateStock(noData, map[string][]string{noData[1]: {"A"}}, none, benchNoLast, 0)
	if got := sim.curve[len(sim.curve)-1]; got.Strategy != 1 || got.Date != noData[3] {
		t.Fatalf("没有行情的那天净值应沿用前一日（1），实际 %+v", got)
	}
	if math.Abs(sim.curve[3].Benchmark-1.01) > 1e-12 || math.Abs(sim.curve[2].Benchmark-1.01) > 1e-12 {
		t.Fatalf("基准净值在指数没有行情的一天应沿用前一日（1.01）: %+v %+v", sim.curve[2], sim.curve[3])
	}
	if final := sim.curve[3]; final.Benchmark <= 0 || final.Strategy <= 0 {
		t.Fatalf("最后一天的净值与基准都不应是 0: %+v", final)
	}
}

// 回测截止日落在一个"日历上是交易日、行情还没到"的日子（「策略回测」页默认"至今"，交易日 0 点到收盘后同步完成之前
// 都是这种情形）：结果必须与截至最新行情日完全相同。以前最后一天的净值被算成 0，收益 −100%、净值曲线缺值，
// 页面整页崩溃。
//
// 用开发库的真实行情（事务里改），未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestBacktestEndsOnDayWithoutBars(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	var last string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&last)
	if last < "2026-12-04" {
		t.Skipf("行情只到 %s，本测试按截至 2026-12-04 的开发库写的", last)
	}
	var after string // last 之后日历里的下一个开市日
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date > ?", last).Order("date").Limit(1).Pluck("date", &after)
	if after == "" {
		t.Skip("日历没有延伸到行情之后的日期（配了 TUSHARE_TOKEN 后执行一次「同步指数」）")
	}
	run := func(end string) *BacktestResult {
		res, err := s.RunBacktestNow(ctx, BacktestParams{StartDate: "2025-12-05", EndDate: end, FeeBps: s.Cfg.FeeBps, StrategyCode: "low_vol"})
		if err != nil || !res.OK {
			t.Fatalf("low_vol 截至 %s: %v %+v", end, err, res)
		}
		return res
	}
	a, b := run(last), run(after)
	if b.TotalReturn != a.TotalReturn || b.MaxDrawdown != a.MaxDrawdown || len(b.Curve) != len(a.Curve)+1 {
		t.Fatalf("截止日是没有行情的 %s 时结果应与截至 %s 相同: %v/%v 回撤 %v/%v 曲线点 %d/%d",
			after, last, a.TotalReturn, b.TotalReturn, a.MaxDrawdown, b.MaxDrawdown, len(a.Curve), len(b.Curve))
	}
	if fin := b.Curve[len(b.Curve)-1]; fin.Strategy <= 0 || math.IsNaN(fin.Strategy) {
		t.Fatalf("最后一天的净值不应是 0: %+v", fin)
	}
	if b.BenchmarkReturn != a.BenchmarkReturn {
		t.Fatalf("截止日是没有行情的一天时，沪深300 同期也应与截至 %s 相同: %v / %v", last, a.BenchmarkReturn, b.BenchmarkReturn)
	}
}
