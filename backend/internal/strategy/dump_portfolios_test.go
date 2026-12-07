package strategy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 导出回测里各执行日的目标持仓与引擎的净值，供独立复核脚本（Python 直接读日线、另写一遍撮合）比对。
// 平时跳过；设置 STOCKER_DUMP_DIR 后运行：
//
//	STOCKER_TEST_DATABASE_URL=... STOCKER_DUMP_DIR=/tmp/x go test ./internal/strategy/ -run TestDumpPortfolios -count=1
//
// 只选不依赖每日指标的策略（它们的截面在逐日入库，名单会变）。选股逻辑不在复核范围内——名单直接取引擎的。
func TestDumpPortfolios(t *testing.T) {
	dir := os.Getenv("STOCKER_DUMP_DIR")
	if dir == "" {
		t.Skip("设置 STOCKER_DUMP_DIR 才导出")
	}
	cases := []struct{ code, start, end string }{
		{"vol_breakout", "2024-01-01", "2024-12-31"},
		{"vol_breakout", "2026-09-30", "2026-12-02"},
		{"ma_bull", "2025-01-01", "2025-12-31"},
		{"momentum_6m", "2022-01-01", "2022-12-31"},
		{"low_vol", "2023-12-01", "2026-12-04"},
		{"oversold", "2021-12-01", "2026-12-04"},
		{"multi_factor", "2023-12-01", "2026-12-04"},
	}
	for _, c := range cases {
		s, cleanup := openTestTx(t)
		var portfolios, ranked map[string][]string
		backtestDumpPortfolios = func(p, r map[string][]string) { portfolios, ranked = p, r }
		res, err := s.RunBacktestNow(context.Background(), BacktestParams{StrategyCode: c.code, StartDate: c.start, EndDate: c.end})
		backtestDumpPortfolios = nil
		if err != nil || !res.OK {
			cleanup()
			t.Fatalf("%s %s~%s: %v %+v", c.code, c.start, c.end, err, res)
		}
		curve := make([][2]float64, 0, len(res.Curve))
		dates := make([]string, 0, len(res.Curve))
		for _, p := range res.Curve {
			dates = append(dates, p.Date)
			curve = append(curve, [2]float64{p.Strategy, p.Benchmark})
		}
		out := map[string]any{
			"strategy": c.code, "start": c.start, "end": c.end, "fee": s.Cfg.FeeBps / 10000,
			"portfolios": portfolios, "ranked": ranked, "dates": dates, "curve": curve,
			"total_return": res.TotalReturn, "max_drawdown": res.MaxDrawdown,
			"blocked_buys": res.BlockedBuys, "deferred_sells": res.DeferredSells,
		}
		b, _ := json.Marshal(out)
		if err := os.WriteFile(filepath.Join(dir, c.code+"_"+c.start+"_"+c.end+".json"), b, 0o644); err != nil {
			cleanup()
			t.Fatal(err)
		}
		t.Logf("%s %s~%s：收益 %.4f%%，买不进 %d、延迟卖出 %d，执行日 %d 个", c.code, c.start, c.end,
			res.TotalReturn, res.BlockedBuys, res.DeferredSells, len(portfolios))
		cleanup()
	}
}

// TestMLBacktestDump 跑一次机器学习回测，把结果摘要写到 STOCKER_DUMP_DIR。网关对回测接口有 10 分钟超时
// （前端同样），五年窗口的梯度提升树可能超时，这时用它来跑。设置 STOCKER_ML_RUN="算法:起始:截止" 后运行：
//
//	STOCKER_TEST_DATABASE_URL=... STOCKER_DUMP_DIR=/tmp/x STOCKER_ML_RUN=gbdt:2021-12-01:2026-12-04 \
//	  go test ./internal/strategy/ -run TestMLBacktestDump -count=1 -v -timeout 2h
func TestMLBacktestDump(t *testing.T) {
	spec, dir := os.Getenv("STOCKER_ML_RUN"), os.Getenv("STOCKER_DUMP_DIR")
	if spec == "" || dir == "" {
		t.Skip("设置 STOCKER_ML_RUN 与 STOCKER_DUMP_DIR 才运行")
	}
	parts := strings.SplitN(spec, ":", 3)
	if len(parts) != 3 {
		t.Fatalf("STOCKER_ML_RUN 应为 算法:起始:截止，实际 %q", spec)
	}
	s, cleanup := openTestTx(t)
	defer cleanup()
	t0 := time.Now()
	res, err := s.RunBacktestNow(context.Background(), BacktestParams{StrategyCode: parts[0], StartDate: parts[1], EndDate: parts[2]})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{
		"strategy": parts[0], "start": parts[1], "end": parts[2], "ok": res.OK, "message": res.Message,
		"total_return": res.TotalReturn, "annual_return": res.AnnualReturn, "max_drawdown": res.MaxDrawdown,
		"win_rate": res.WinRate, "benchmark_return": res.BenchmarkReturn, "sharpe": res.Sharpe,
		"random_returns": res.RandomReturns, "random_candidates": res.RandomCandidates,
		"blocked_buys": res.BlockedBuys, "deferred_sells": res.DeferredSells, "elapsed": time.Since(t0).Seconds(),
	}
	b, _ := json.Marshal(out)
	name := "ml_" + parts[0] + "_" + parts[1] + "_" + parts[2] + ".json"
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s~%s：ok=%v 收益 %.4f%% 回撤 %.1f%%，用时 %.0fs", parts[0], parts[1], parts[2], res.OK, res.TotalReturn, res.MaxDrawdown, time.Since(t0).Seconds())
}
