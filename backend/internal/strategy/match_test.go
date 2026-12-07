package strategy

import (
	"math"
	"testing"
)

// 回测撮合的可成交性与计费口径（simulateStock）。这里全用合成的日线：复权因子为 1，前复权价就是不复权价。

// matchStock 造一只回测用的股票：opens / closes 是不复权的开盘、收盘价；has[i] 为 false 的日子没有 K 线（停牌）。
// pre 为空时昨收取前一根的收盘价；pre[i] > 0 时用它（除权日的参考价）。
func matchStock(code string, dates []string, opens, closes []float64, has []bool, pre []float64) *btStock {
	st := &btStock{code: code, idxOf: map[string]int{}}
	for i := range dates {
		if !has[i] {
			continue
		}
		st.dates = append(st.dates, dates[i])
		st.opens = append(st.opens, opens[i])
		st.closes = append(st.closes, closes[i])
		st.adj = append(st.adj, 1)
		st.amount = append(st.amount, 1)
		if i < len(pre) {
			st.pre = append(st.pre, pre[i])
		} else {
			st.pre = append(st.pre, 0)
		}
		st.idxOf[dates[i]] = len(st.dates) - 1
	}
	return st
}

func flatBench(dates []string) map[string]float64 {
	m := make(map[string]float64, len(dates))
	for _, d := range dates {
		m[d] = 1
	}
	return m
}

// 费率只按实际成交的金额算：两次调仓名单相同的，第二次不产生任何交易；
// 名单换掉一只时，只有卖出的那只和买入的那只交费，继续持有的不动（也不再被拉回等权）。
//
// 以前每次调仓都是整个组合先卖再买回：周度调仓一年多扣约 5%，继续持有的仓位每次都被重新拉成等权。
func TestSimulateStockFeesOnTurnover(t *testing.T) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04"}
	all := []bool{true, true, true, true, true}
	stocks := map[string]*btStock{
		"A": matchStock("600001", dates, []float64{100, 100, 100, 110, 110}, []float64{100, 100, 105, 110, 121}, all, nil),
		"B": matchStock("600002", dates, []float64{50, 50, 50, 55, 55}, []float64{50, 50, 52, 55, 55}, all, nil),
		"C": matchStock("600003", dates, []float64{20, 20, 20, 22, 22}, []float64{20, 20, 21, 22, 22}, all, nil),
	}
	const fee = 0.001
	pf := map[string][]string{
		dates[1]: {"A", "B"},
		dates[2]: {"A", "B"}, // 名单没变：不交易
		dates[3]: {"A", "C"}, // 卖 B、买 C；A 继续持有
	}
	sim := simulateStock(dates, pf, stocks, flatBench(dates), fee)

	// d1 各买一半：qA = 0.5 × (1 − fee) / 100，qB = 0.5 × (1 − fee) / 50
	qA := 0.5 * (1 - fee) / 100
	qB := 0.5 * (1 - fee) / 50
	// d2：没有任何交易，净值 = 按当日收盘估值
	if got := sim.curve[2].Strategy; math.Abs(got-(qA*105+qB*52)) > 1e-12 {
		t.Fatalf("名单不变的一次调仓不应产生交易：d2 净值应为 %v，实际 %v", qA*105+qB*52, got)
	}
	// d3：B 按开盘价 55 卖出（扣卖出费率），现金全部买 C（扣买入费率）；A 不动
	cash := qB * 55 * (1 - fee)
	qC := cash * (1 - fee) / 22
	want := qA*121 + qC*22
	if got := sim.curve[4].Strategy; math.Abs(got-want) > 1e-12 {
		t.Fatalf("费率应只落在卖 B、买 C 这两笔上：期末净值应为 %v，实际 %v", want, got)
	}
	if sim.blockedBuys != 0 || sim.deferredSells != 0 {
		t.Fatalf("这个场景里没有买不进或卖不出的: %+d / %+d", sim.blockedBuys, sim.deferredSells)
	}

	// 继续持有的 A 份额一直没变（没有被拉回等权）：期末 A 的市值 = d1 买入的份额 × d4 的收盘价
	if math.Abs(sim.curve[3].Strategy-(qA*110+qC*22)) > 1e-12 {
		t.Fatalf("A 的份额在后续调仓里不应改变（d3 净值应为 %v），实际 %v", qA*110+qC*22, sim.curve[3].Strategy)
	}
}

// 开盘涨停买不进：主板 10%、创业板 / 科创板 20%、主板 ST 5%，涨跌停价按昨收（除权参考价）四舍五入到分。
// 买不进的那只放弃，它那份资金空置到下次调仓；下次调仓时没封板就照常买到。
//
// 以前按开盘价照买——追涨类策略选出来的股票里，开盘涨停的那部分恰恰是后来最强的，回测因此系统性偏高。
func TestSimulateStockLimitUpBuyBlocked(t *testing.T) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04"}
	all := []bool{true, true, true, true, true}
	// 每只股票 昨收 10 元，执行日 d1 的开盘价见下；d2 起回落到 10.5、收盘 10.8
	mk := func(code string, open1 float64, isST bool, pre []float64) *btStock {
		st := matchStock(code, dates, []float64{10, open1, 10.5, 10.5, 10.5}, []float64{10, open1, 10.8, 10.8, 10.8}, all, pre)
		st.isST = isST
		return st
	}
	cases := []struct {
		code   string
		open   float64
		isST   bool
		pre    []float64
		buyOK  bool
		reason string
	}{
		{"600001", 11.00, false, nil, false, "主板开盘 11.00 = 涨停价：买不进"},
		{"600001", 11.01, false, nil, false, "数据里偶有超过涨停价的开盘价（复权口径的尾差）：同样买不进"},
		{"000001", 10.99, false, nil, true, "差一分钱到涨停价：买得到"},
		{"300001", 11.50, false, nil, true, "创业板 20%：开盘 +15% 没到涨停价"},
		{"300001", 12.00, false, nil, false, "创业板开盘 12.00 = 涨停价：买不进"},
		{"688001", 11.99, false, nil, true, "科创板 20%：差一分钱买得到"},
		{"688001", 12.00, false, nil, false, "科创板开盘 12.00：买不进"},
		{"600002", 10.50, true, nil, false, "主板 ST 幅度 5%：开盘 10.50 = 涨停价"},
		{"600003", 9.95, false, []float64{0, 9.00, 0, 0, 0}, false, "除权日昨收是参考价 9.00：涨停价 9.90，开盘 9.95 买不进（按前收盘 10 算只有 −0.5%）"},
		{"600004", 10.00, false, []float64{0, 9.50, 0, 0, 0}, true, "除权日参考价 9.50、涨停价 10.45：开盘 10.00 买得到"},
	}
	for _, c := range cases {
		st := mk(c.code, c.open, c.isST, c.pre)
		stocks := map[string]*btStock{c.code: st}
		// 只在 d1 调仓一次
		sim := simulateStock(dates, map[string][]string{dates[1]: {c.code}}, stocks, flatBench(dates), 0)
		if c.buyOK {
			if sim.blockedBuys != 0 || math.Abs(sim.curve[4].Strategy-10.8/c.open) > 1e-12 {
				t.Errorf("%s %s：应买到，期末净值 %v，实际 blocked=%d 净值 %v", c.code, c.reason, 10.8/c.open, sim.blockedBuys, sim.curve[4].Strategy)
			}
			continue
		}
		if sim.blockedBuys != 1 || sim.curve[4].Strategy != 1 {
			t.Errorf("%s %s：应买不进、资金空置（净值 1），实际 blocked=%d 净值 %v", c.code, c.reason, sim.blockedBuys, sim.curve[4].Strategy)
		}
	}

	// 买不进的那只只影响它自己那份资金：两只各占一半，一只封板买不进，另一半现金空置，另一只照常买到
	blk := mk("600001", 11.00, false, nil)
	ok := mk("600002", 10.00, false, nil)
	sim := simulateStock(dates, map[string][]string{dates[1]: {"600001", "600002"}},
		map[string]*btStock{"600001": blk, "600002": ok}, flatBench(dates), 0)
	if sim.blockedBuys != 1 {
		t.Fatalf("应有一笔买不进: %d", sim.blockedBuys)
	}
	if want := 0.5 + 0.5*10.8/10.0; math.Abs(sim.curve[4].Strategy-want) > 1e-12 {
		t.Fatalf("买不进的一份资金应空置（净值 %v），实际 %v", want, sim.curve[4].Strategy)
	}

	// 下次调仓（d2）没封板：照常买到，按 d2 的开盘价成交
	sim = simulateStock(dates, map[string][]string{dates[1]: {"600001"}, dates[2]: {"600001"}},
		map[string]*btStock{"600001": blk}, flatBench(dates), 0)
	if sim.blockedBuys != 1 || math.Abs(sim.curve[4].Strategy-10.8/10.5) > 1e-12 {
		t.Fatalf("d1 买不进、d2 应按开盘价 10.5 买到: blocked=%d 净值 %v", sim.blockedBuys, sim.curve[4].Strategy)
	}
}

// 卖不出：调仓日开盘跌停（或停牌）的持仓卖不掉，留在持仓里按最近收盘价估值，之后每个交易日开盘再试，
// 卖掉的钱空置到下次调仓；其间它又进了目标名单的，留着不卖。
//
// 以前停牌的持仓只是原样保留到下一次调仓，开盘跌停则照卖——退市整理期连续跌停的股票被按跌停价"卖掉"了。
func TestSimulateStockLimitDownSellDeferred(t *testing.T) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04"}
	all := []bool{true, true, true, true, true}
	a := matchStock("600001", dates, []float64{100, 100, 100, 100, 100}, []float64{100, 100, 100, 100, 100}, all, nil)
	// B：d1 买入后，d2 开盘跌停（昨收 50 → 跌停价 45.00），收盘回到 46；d3 开盘 47 可以卖
	b := matchStock("600002", dates, []float64{50, 50, 45, 47, 47}, []float64{50, 50, 46, 47, 47}, all, nil)
	sim := simulateStock(dates, map[string][]string{dates[1]: {"600001", "600002"}, dates[2]: {"600001"}},
		map[string]*btStock{"600001": a, "600002": b}, flatBench(dates), 0)

	qB := 0.5 / 50
	if sim.deferredSells != 1 {
		t.Fatalf("d2 跌停开盘卖不出，应记一笔延迟卖出: %d", sim.deferredSells)
	}
	// d2 收盘：B 还在持仓里，按当日收盘价 46 估值（不是 0，也不是按跌停价卖掉）
	if got := sim.curve[2].Strategy; math.Abs(got-(0.5+qB*46)) > 1e-12 {
		t.Fatalf("跌停日 B 应仍按收盘价 46 估值（净值 %v），实际 %v", 0.5+qB*46, got)
	}
	// d3 开盘 47 卖出，钱空置：净值 = A 的 0.5 + 卖 B 得到的现金
	if got := sim.curve[3].Strategy; math.Abs(got-(0.5+qB*47)) > 1e-12 {
		t.Fatalf("d3 开盘应以 47 卖出 B（净值 %v），实际 %v", 0.5+qB*47, got)
	}
	if sim.curve[4].Strategy != sim.curve[3].Strategy {
		t.Fatalf("卖掉之后现金不再变化: %v → %v", sim.curve[3].Strategy, sim.curve[4].Strategy)
	}

	// 停牌：d2、d3 没有 K 线，卖不出；d4 复牌，按 d4 的开盘价卖掉
	susp := matchStock("600003", dates, []float64{50, 50, 0, 0, 44}, []float64{50, 50, 0, 0, 44}, []bool{true, true, false, false, true}, nil)
	sim = simulateStock(dates, map[string][]string{dates[1]: {"600001", "600003"}, dates[2]: {"600001"}},
		map[string]*btStock{"600001": a, "600003": susp}, flatBench(dates), 0)
	if sim.deferredSells != 1 {
		t.Fatalf("停牌卖不出应记一笔: %d", sim.deferredSells)
	}
	if math.Abs(sim.curve[2].Strategy-1) > 1e-12 || math.Abs(sim.curve[3].Strategy-1) > 1e-12 {
		t.Fatalf("停牌期间 B 按停牌前收盘价 50 估值，净值应仍是 1: %v %v", sim.curve[2].Strategy, sim.curve[3].Strategy)
	}
	if want := 0.5 + 0.01*44; math.Abs(sim.curve[4].Strategy-want) > 1e-12 {
		t.Fatalf("复牌日应按开盘价 44 卖出（净值 %v），实际 %v", want, sim.curve[4].Strategy)
	}

	// 没卖掉的股票又进了目标名单：留着不卖（也不重新买），之后的调仓再按名单处理
	sim = simulateStock(dates, map[string][]string{dates[1]: {"600001", "600002"}, dates[2]: {"600001"}, dates[3]: {"600001", "600002"}, dates[4]: {"600001"}},
		map[string]*btStock{"600001": a, "600002": b}, flatBench(dates), 0)
	// d3：B 开盘 47 本可以卖掉，但新名单里有它：不卖，按当日收盘 47 估值；d4 开盘 47 卖掉
	if got := sim.curve[3].Strategy; math.Abs(got-(0.5+qB*47)) > 1e-12 {
		t.Fatalf("d3 B 又进了名单，应继续持有（净值 %v），实际 %v", 0.5+qB*47, got)
	}
	if sim.deferredSells != 1 || sim.blockedBuys != 0 {
		t.Fatalf("B 又进名单不应再记延迟卖出，也不应重新买入: %+d / %+d", sim.deferredSells, sim.blockedBuys)
	}
	// d4：B 不在新名单里，按开盘价 47 卖掉，钱空置到区间结束
	if got := sim.curve[4].Strategy; math.Abs(got-(0.5+qB*47)) > 1e-12 {
		t.Fatalf("d4 卖出 B（开盘价 47）后的净值应为 %v，实际 %v", 0.5+qB*47, got)
	}
}

// 退市后永远卖不掉的持仓（之后一直没有 K 线）只在第一次没卖掉时记一笔，不按调仓次数重复计数。
func TestSimulateStockDeferredSellCountedOnce(t *testing.T) {
	dates := []string{"2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04"}
	// B：d2 之后停牌直到区间结束（退市）；每个交易日都调仓、名单里只有 A
	b := matchStock("600002", dates, []float64{50, 50, 0, 0, 0}, []float64{50, 50, 0, 0, 0}, []bool{true, true, false, false, false}, nil)
	a := matchStock("600001", dates, []float64{100, 100, 100, 100, 100}, []float64{100, 100, 100, 100, 100}, []bool{true, true, true, true, true}, nil)
	pf := map[string][]string{dates[1]: {"600001", "600002"}} // d1 买入 A、B
	for _, d := range dates[2:] {
		pf[d] = []string{"600001"} // 之后每天调仓：B 都该卖出，但一直卖不掉
	}
	sim := simulateStock(dates, pf, map[string]*btStock{"600001": a, "600002": b}, flatBench(dates), 0)
	if sim.deferredSells != 1 {
		t.Fatalf("B 从 d2 起一直卖不掉，应只记 1 笔，实际 %d", sim.deferredSells)
	}
}

// 涨跌停价四舍五入到分：昨收 10.05 × 1.1 = 11.055 → 涨停价 11.06。
func TestAtLimitOpenRoundsToCent(t *testing.T) {
	dates := []string{"2026-12-01", "2026-12-02"}
	mk := func(open float64) *btStock {
		return matchStock("600001", dates, []float64{10.05, open}, []float64{10.05, open}, []bool{true, true}, nil)
	}
	if up, _ := mk(11.05).atLimitOpen(1); up {
		t.Fatal("11.05 低于涨停价 11.06，应能买到")
	}
	if up, _ := mk(11.06).atLimitOpen(1); !up {
		t.Fatal("11.06 = 涨停价，应买不进")
	}
	// 前复权价要还原成不复权价再比较：复权因子 0.5（-anchor 1），前复权的开盘价 5.53 对应不复权 11.06
	st := mk(5.53)
	st.adj = []float64{0.5, 0.5}
	st.closes[0] = 5.025
	st.anchor = 1
	if up, _ := st.atLimitOpen(1); !up {
		t.Fatal("复权后的价格应还原成不复权价再与涨停价比较")
	}
	// 没有昨收、也没有前一根 K 线：无从判断，按能成交处理
	lone := matchStock("600001", dates[:1], []float64{11.06}, []float64{11.06}, []bool{true}, nil)
	if up, down := lone.atLimitOpen(0); up || down {
		t.Fatal("没有昨收时不应判成封板")
	}
}
