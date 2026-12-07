package strategy

import (
	"encoding/json"
	"math"
	"testing"
)

// 全程空仓的策略净值是一条水平线，夏普的分母为 0：统计量是 NaN。
// JSON 序列化不了 NaN——网关写出 200 之后才失败，页面只会拿到一个空响应（双均线择时曾经就是这样）。
func TestBacktestToPBDropsNaN(t *testing.T) {
	res := &BacktestResult{OK: true, TotalReturn: 0, AnnualReturn: math.NaN(), MaxDrawdown: 0,
		WinRate: math.NaN(), BenchmarkReturn: -6.4, Sharpe: math.Inf(-1),
		Curve: []EquityPoint{{Date: "2026-09-30", Strategy: 1, Benchmark: 1}, {Date: "2026-10-08", Strategy: math.NaN(), Benchmark: math.Inf(1)}}}
	out := backtestToPB(res)
	if b, err := json.Marshal(out); err != nil || len(b) == 0 {
		t.Fatalf("回测结果应能序列化成 JSON: %v %q", err, b)
	}
	if !out.Ok || out.AnnualReturn != 0 || out.WinRate != 0 || out.Sharpe != 0 || out.BenchmarkReturn != -6.4 {
		t.Fatalf("NaN / Inf 应归零，其余保持: %+v", out)
	}
	if out.EquityCurve[1].Strategy != 0 || out.EquityCurve[1].Benchmark != 0 {
		t.Fatalf("净值里的 NaN / Inf 也应归零: %+v", out.EquityCurve[1])
	}
}
