package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

func TestSolveLin(t *testing.T) {
	// 2x2：x + y = 1, 2x + 4y = 3 → x = 0.5, y = 0.5
	x := solveLin([][]float64{{1, 1}, {2, 4}}, []float64{1, 3})
	if x == nil || !almostEqualF(x[0], 0.5) || !almostEqualF(x[1], 0.5) {
		t.Fatalf("solveLin = %v, want [0.5 0.5]", x)
	}
	// 奇异矩阵返回 nil
	if solveLin([][]float64{{1, 1}, {1, 1}}, []float64{1, 1}) != nil {
		t.Fatalf("singular matrix should return nil")
	}
}

func TestMaxSharpeAnalyticTwoAssets(t *testing.T) {
	// μ 相同、对角协方差 → tangency = 最小方差组合 w ∝ 1/σ²
	// σ² = (0.001, 0.004) → w = (0.8, 0.2)
	mu := []float64{0.01, 0.01}
	sig := [][]float64{{0.001, 0}, {0, 0.004}}
	w := maxSharpeWeights(mu, sig, 0, 0.9)
	if math.Abs(w[0]-0.8) > 1e-3 || math.Abs(w[1]-0.2) > 1e-3 {
		t.Fatalf("tangency w = %v, want [0.8 0.2]", w)
	}
}

func TestMaxSharpeDistinctMu(t *testing.T) {
	// μ = (0.02, 0.01)、等方差 → tangency w ∝ μ → (2/3, 1/3)
	mu := []float64{0.02, 0.01}
	sig := [][]float64{{0.001, 0}, {0, 0.001}}
	w := maxSharpeWeights(mu, sig, 0, 0.9)
	if math.Abs(w[0]-2.0/3.0) > 1e-3 {
		t.Fatalf("w = %v, want w1 ≈ 2/3", w)
	}
}

func TestMaxSharpeCapBoundary(t *testing.T) {
	// 低波动资产最优权重 0.8，cap=0.6 → 被压到边界 (0.6, 0.4)
	mu := []float64{0.01, 0.01}
	sig := [][]float64{{0.001, 0}, {0, 0.004}}
	w := maxSharpeWeights(mu, sig, 0, 0.6)
	if math.Abs(w[0]-0.6) > 1e-6 || math.Abs(w[1]-0.4) > 1e-6 {
		t.Fatalf("capped w = %v, want [0.6 0.4]", w)
	}
}

func TestMaxSharpeWeightsConstraints(t *testing.T) {
	// 随机 5 资产：权重和 = 1、非负、cap 生效、Sharpe ≥ 等权
	mu := []float64{0.004, -0.001, 0.006, 0.002, 0.001}
	sig := [][]float64{
		{0.002, 0.0004, 0.0002, 0.0001, 0.0003},
		{0.0004, 0.0015, 0.0003, 0.0002, 0.0001},
		{0.0002, 0.0003, 0.0025, 0.0004, 0.0002},
		{0.0001, 0.0002, 0.0004, 0.0012, 0.0003},
		{0.0003, 0.0001, 0.0002, 0.0003, 0.0018},
	}
	w := maxSharpeWeights(mu, sig, 0.015, 0.4)
	sum := 0.0
	for _, v := range w {
		if v < -1e-12 || v > 0.4+1e-9 {
			t.Fatalf("weight %v out of [0, 0.4]", v)
		}
		sum += v
	}
	if math.Abs(sum-1) > 1e-9 {
		t.Fatalf("sum(w) = %v, want 1", sum)
	}
	if sharpeOf(w, mu, sig, 0.015) < sharpeOf(equalWeights(5), mu, sig, 0.015)-1e-12 {
		t.Fatalf("optimized sharpe should >= equal weight")
	}
}

func TestProjectCapSimplex(t *testing.T) {
	w := []float64{0.9, 0.9, -0.5}
	projectCapSimplex(w, 0.4)
	if math.Abs(w[0]+w[1]+w[2]-1) > 1e-9 {
		t.Fatalf("sum = %v, want 1", w[0]+w[1]+w[2])
	}
	for _, v := range w {
		if v < -1e-12 || v > 0.4+1e-9 {
			t.Fatalf("projected %v out of bounds", w)
		}
	}
	// cap 不可行（n=3, cap=0.3）→ 退化为等权
	w2 := []float64{1, 0, 0}
	projectCapSimplex(w2, 0.3)
	for _, v := range w2 {
		if math.Abs(v-1.0/3.0) > 1e-6 {
			t.Fatalf("infeasible cap should fall back to equal weight, got %v", w2)
		}
	}
}

func TestEstimateMuCov(t *testing.T) {
	// 两资产、60 周；独立计算样本均值/方差/协方差对照
	T := 60
	r1 := make([]float64, T)
	r2 := make([]float64, T)
	for t := 0; t < T; t++ {
		r1[t] = 0.01 + 0.002*float64(t%7-3) + 0.0001*float64(t)
		r2[t] = -0.004 + 0.001*float64(t%5-2)
	}
	wr := &weeklyReturns{weeks: make([]string, T), rets: [][]float64{r1, r2}}
	for t := range wr.weeks {
		wr.weeks[t] = "x"
	}
	mean := func(r []float64) float64 {
		s := 0.0
		for _, v := range r {
			s += v
		}
		return s / float64(len(r))
	}
	m1, m2 := mean(r1), mean(r2)
	wr.means = []float64{m1, m2}

	mu, sig, short := estimateMuCov(wr)
	if short[0] || short[1] {
		t.Fatalf("60 weeks should not be short sample")
	}
	grand := (m1 + m2) / 2
	wantMu0 := (1-optMuShrink)*m1 + optMuShrink*grand
	if math.Abs(mu[0]-wantMu0) > 1e-12 {
		t.Fatalf("mu[0] = %v, want %v", mu[0], wantMu0)
	}
	// 对角 = 样本方差；非对角 = 0.8 × 样本协方差
	var v1, v2, cov float64
	for t := 0; t < T; t++ {
		v1 += (r1[t] - m1) * (r1[t] - m1)
		v2 += (r2[t] - m2) * (r2[t] - m2)
		cov += (r1[t] - m1) * (r2[t] - m2)
	}
	v1 /= float64(T - 1)
	v2 /= float64(T - 1)
	cov /= float64(T - 1)
	if math.Abs(sig[0][0]-v1) > 1e-12 || math.Abs(sig[1][1]-v2) > 1e-12 {
		t.Fatalf("diag = %v, want (%v, %v)", sig, v1, v2)
	}
	if math.Abs(sig[0][1]-(1-optCovDiagShrink)*cov) > 1e-12 {
		t.Fatalf("off-diag = %v, want %v", sig[0][1], (1-optCovDiagShrink)*cov)
	}
}

func TestEstimateMuCovShortSampleZeroCorr(t *testing.T) {
	// 资产1只有10周观测（<52）→ 与资产2零相关
	T := 60
	r1 := make([]float64, T)
	r2 := make([]float64, T)
	for t := 0; t < T; t++ {
		r1[t] = math.NaN()
		if t >= 50 {
			r1[t] = 0.01 * float64(t%3-1)
		}
		r2[t] = 0.002 * float64(t%4-2)
	}
	wr := &weeklyReturns{weeks: make([]string, T), rets: [][]float64{r1, r2}}
	for t := range wr.weeks {
		wr.weeks[t] = "x"
	}
	wr.means = []float64{0.001, 0.002}
	_, sig, short := estimateMuCov(wr)
	if !short[0] || short[1] {
		t.Fatalf("short flags wrong: %v", short)
	}
	if sig[0][1] != 0 {
		t.Fatalf("short-sample correlation should be 0, got %v", sig[0][1])
	}
}

func TestWinsorizeNaN(t *testing.T) {
	r := make([]float64, 150)
	for i := range r {
		r[i] = float64(i-75) * 0.001 // -0.075..0.074
	}
	r[10] = 5.0  // 极端值
	r[20] = -5.0 // 极端值
	r[30] = math.NaN()
	out := winsorizeNaN(r, 0.01, 0.99)
	if !math.IsNaN(out[30]) {
		t.Fatalf("NaN should be preserved")
	}
	if out[10] >= 1 || out[20] <= -1 {
		t.Fatalf("extremes not clipped: %v %v", out[10], out[20])
	}
	if out[50] != r[50] {
		t.Fatalf("middle values should be unchanged")
	}
}

func TestFillSuspendedWeeks(t *testing.T) {
	m := map[string]float64{"2026-W05": 10.0}
	fillSuspendedWeeks(m, "2026-W05", "2026-W08")
	if m["2026-W06"] != 10.0 || m["2026-W07"] != 10.0 {
		t.Fatalf("suspended weeks should be forward-filled: %v", m)
	}
	if _, ok := m["2026-W08"]; ok {
		t.Fatalf("toWeek itself should not be filled")
	}
	// 跨年：2025-W52 → 2026-W02，中间只有 2026-W01
	m2 := map[string]float64{"2025-W52": 5.0}
	fillSuspendedWeeks(m2, "2025-W52", "2026-W02")
	if m2["2026-W01"] != 5.0 {
		t.Fatalf("cross-year fill failed: %v", m2)
	}
}

func TestISOWeekOf(t *testing.T) {
	if got := isoWeekOf("2026-01-05"); got != "2026-W02" {
		t.Fatalf("isoWeekOf(2026-01-05) = %v, want 2026-W02", got)
	}
}

func TestBenchRetsFromCloses(t *testing.T) {
	rets := benchRetsFromCloses(map[string]float64{
		"2026-01-05": 10, "2026-01-06": 10.5, "2026-01-07": 10.0,
	})
	if v, ok := rets["2026-01-06"]; !ok || !almostEqualF(v, 0.05) {
		t.Fatalf("rets[01-06] = %v, want 0.05", rets)
	}
	if v, ok := rets["2026-01-07"]; !ok || !almostEqualF(v, 10.0/10.5-1) {
		t.Fatalf("rets[01-07] = %v", rets)
	}
	if _, ok := rets["2026-01-05"]; ok {
		t.Fatalf("first date should have no return")
	}
}

func TestIdioVol(t *testing.T) {
	// 构造 60 天：股票收益 = 2×基准收益 + 0.01（完全线性）→ 残差为 0
	T := 60
	dates := make([]string, T)
	stockRets := make([]float64, T)
	bench := map[string]float64{}
	for i := 0; i < T; i++ {
		d := fmt.Sprintf("2026-%02d-%02d", 1+i/28, 1+i%28)
		dates[i] = d
		br := 0.001*float64(i%5) - 0.002
		bench[d] = br
		stockRets[i] = 2*br + 0.01
	}
	if v := idioVol(dates, stockRets, bench, 60); math.IsNaN(v) || math.Abs(v) > 1e-10 {
		t.Fatalf("linear residual should be ~0, got %v", v)
	}
	// 加噪声后残差 std ≈ 噪声 std（0.01）
	for i := 0; i < T; i += 2 {
		stockRets[i] += 0.01
		stockRets[i+1] -= 0.01
	}
	if v := idioVol(dates, stockRets, bench, 60); math.IsNaN(v) || math.Abs(v-0.01) > 5e-3 {
		t.Fatalf("residual std should ≈ 0.01, got %v", v)
	}
	// bench 为 nil / 样本不足 → NaN
	if v := idioVol(dates, stockRets, nil, 60); !math.IsNaN(v) {
		t.Fatalf("nil bench should be NaN")
	}
	if v := idioVol(dates[:10], stockRets[:10], bench, 60); !math.IsNaN(v) {
		t.Fatalf("insufficient pairs should be NaN")
	}
}

func TestParseMLHyper(t *testing.T) {
	// 默认值
	h := parseMLHyper(nil)
	if h.Epochs != 80 || h.NTrees != 300 || h.RetrainEvery != 13 {
		t.Fatalf("defaults wrong: %+v", h)
	}
	// 从 jsonb 读取
	h = parseMLHyper(json.RawMessage(`{"epochs":120,"lr":0.2,"n_trees":150,"retrain_every":4}`))
	if h.Epochs != 120 || !almostEqualF(h.LR, 0.2) || h.NTrees != 150 || h.RetrainEvery != 4 {
		t.Fatalf("parsed wrong: %+v", h)
	}
	// 非法值回退默认
	h = parseMLHyper(json.RawMessage(`{"epochs":-5,"subsample":3.0}`))
	if h.Epochs != 80 || !almostEqualF(h.Subsample, 0.8) {
		t.Fatalf("invalid should fall back: %+v", h)
	}
}

func TestOptimizeKeepsWholeLotShares(t *testing.T) {
	s, rollback := openTestTx(t)
	defer rollback()
	if err := s.DB.Exec(`CREATE TEMP TABLE daily_bars AS SELECT * FROM daily_bars WITH NO DATA`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec(`INSERT INTO daily_bars (stock_code, trade_date, close, adj_factor)
		SELECT code, to_char(current_date - n * 7, 'YYYY-MM-DD'), 3.22, 1
		FROM (VALUES ('600001'), ('600002')) stocks(code) CROSS JOIN generate_series(0, 60) n`).Error; err != nil {
		t.Fatal(err)
	}
	// 每只分得 1650 元，按 3.22 元只能买 500 股。金额除回单价会截断为 499 股。
	res, err := s.OptimizePortfolioNow(context.Background(), OptimizeParams{Codes: []string{"600001", "600002"}, Budget: 3300, MaxWeight: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Assets) != 2 || res.CashLeft != 80 {
		t.Fatalf("分配金额不符：%+v", res)
	}
	for _, asset := range res.Assets {
		if asset.Shares != 500 || asset.Amount != 1610 || asset.Amount != float64(asset.Shares)*asset.Price {
			t.Fatalf("整手股数和金额不符：%+v", asset)
		}
	}
}
