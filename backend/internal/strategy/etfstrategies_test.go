package strategy

import (
	"context"
	"math"
	"testing"

	"stocker/backend/pkg/etfs"
)

// mkEtf 造一只 ETF 的序列（开高低收相同，按每天 pct 变化）。
func mkEtf(code string, n int, start, pct float64) *EtfSeries {
	e := &EtfSeries{Code: code, idx: map[string]int{}}
	price := start
	for i := 0; i < n; i++ {
		d := "D" + string(rune('0'+i/10)) + string(rune('0'+i%10)) // D00..D99
		e.idx[d] = i
		e.Dates = append(e.Dates, d)
		e.Open = append(e.Open, price)
		e.High = append(e.High, price)
		e.Low = append(e.Low, price)
		e.Cl = append(e.Cl, price)
		price *= 1 + pct
	}
	return e
}

func lastDate(e *EtfSeries) string { return e.Dates[len(e.Dates)-1] }

func TestEtfSignalErba(t *testing.T) {
	ev := &etfEval{p: etfParams{}, series: map[string]*EtfSeries{
		"510300": mkEtf("510300", 60, 4, 0.002),  // 上涨
		"510500": mkEtf("510500", 60, 6, -0.002), // 下跌
	}}
	ev.date = lastDate(ev.series["510300"])
	sig := etfSignal(EtfStrategyByCode("etf_erba"), ev)
	if sig.Kind != "asset" || sig.Weights["510300"] != 1 {
		t.Fatalf("谁强持谁：应持有沪深300ETF，实际 %+v", sig)
	}
	ev.series["510500"] = mkEtf("510500", 60, 6, 0.004)
	sig = etfSignal(EtfStrategyByCode("etf_erba"), ev)
	if sig.Weights["510500"] != 1 {
		t.Fatalf("中证500 更强时应换持： %+v", sig)
	}
	ev.series["510300"] = mkEtf("510300", 60, 4, -0.001)
	ev.series["510500"] = mkEtf("510500", 60, 6, -0.001)
	sig = etfSignal(EtfStrategyByCode("etf_erba"), ev)
	if sig.Kind != "fallback" || sig.Weights["511010"] != 1 {
		t.Fatalf("双跌应改持国债ETF： %+v", sig)
	}
	// 行情不足：空仓而不是报错
	ev.series["510300"] = mkEtf("510300", 5, 4, 0.01)
	sig = etfSignal(EtfStrategyByCode("etf_erba"), ev)
	if sig.Kind != "cash" || len(sig.Weights) != 0 {
		t.Fatalf("行情不足应空仓： %+v", sig)
	}
}

func TestEtfSignalMATimingAndAbsMom(t *testing.T) {
	defMA, defAbs := EtfStrategyByCode("etf_ma_timing"), EtfStrategyByCode("etf_abs_mom")
	pMA := parseEtfParams(defMA, nil)
	ma := etfSignal(defMA, &etfEval{p: pMA, series: map[string]*EtfSeries{"510300": mkEtf("510300", 100, 4, 0.001)}, date: "D99"})
	if ma.Weights["510300"] != 1 {
		t.Fatalf("单边上涨应持有： %+v", ma)
	}
	down := mkEtf("510300", 100, 4, -0.001)
	if ma = etfSignal(defMA, &etfEval{p: pMA, series: map[string]*EtfSeries{"510300": down}, date: "D99"}); ma.Kind != "cash" {
		t.Fatalf("单边下跌应空仓： %+v", ma)
	}
	// 先涨 200 天再跌 40 天：12 个月动量（跳过最近一月）为正
	upThenDown := mkEtf("510300", 240, 4, 0.002)
	for i := 200; i < 240; i++ {
		upThenDown.Cl[i] = upThenDown.Cl[199] * math.Pow(0.999, float64(i-199))
	}
	sig := etfSignal(defAbs, &etfEval{p: etfParams{}, series: map[string]*EtfSeries{"510300": upThenDown}, date: "D39"})
	_ = sig // 日期只到 D239，这里改用下标验证
	ev := &etfEval{p: parseEtfParams(defAbs, nil), series: map[string]*EtfSeries{"510300": upThenDown}}
	ev.date = upThenDown.Dates[239]
	if m := ev.retSkip("510300", 230, 20); m <= 0 {
		t.Fatalf("12 个月动量应为正: %v", m)
	}
	if sig = etfSignal(defAbs, ev); sig.Weights["510300"] != 1 {
		t.Fatalf("绝对动量为正应持有： %+v", sig)
	}
}

func TestEtfSignalMomentumRotation(t *testing.T) {
	def := EtfStrategyByCode("etf_mom_rot")
	up := mkEtf("513100", 60, 1, 0.003)
	// 动量为正但收盘跌破 10 日均线：不入选
	belowMA := mkEtf("159915", 60, 1, 0.002)
	for i := 50; i < 60; i++ {
		belowMA.Cl[i] = belowMA.Cl[49] * 0.98
	}
	_ = belowMA
	ev := &etfEval{p: parseEtfParams(def, nil), series: map[string]*EtfSeries{"513100": up, "159915": belowMA}, date: "D59"}
	sig := etfSignal(def, ev)
	if len(sig.Weights) != 1 || sig.Weights["513100"] != 1 {
		t.Fatalf("应只选出动量为正且在均线上的纳指ETF： %+v", sig)
	}
	ev.series["513100"] = mkEtf("513100", 60, 1, -0.003)
	if sig = etfSignal(def, ev); sig.Kind != "cash" {
		t.Fatalf("全部动量为负应空仓： %+v", sig)
	}
}

func TestEtfSignalRSRS(t *testing.T) {
	def := EtfStrategyByCode("etf_rsrs")
	// 带噪声的上涨趋势（涨 1.2% / 跌 0.2% 交替）：斜率为正、RSI 约 86 不触发超买归零
	noisy := mkEtf("518880", 60, 3, 0)
	for i := 1; i < 60; i++ {
		if i%2 == 1 {
			noisy.Cl[i] = noisy.Cl[i-1] * 1.012
		} else {
			noisy.Cl[i] = noisy.Cl[i-1] * 0.998
		}
	}
	ev := &etfEval{p: parseEtfParams(def, nil), series: map[string]*EtfSeries{"518880": noisy}, date: "D59"}
	sig := etfSignal(def, ev)
	if sig.Weights["518880"] != 1 || sig.Metrics["rsrs_518880"] <= 0 {
		t.Fatalf("黄金ETF 评分为正应被选中： %+v（metrics %v）", sig, sig.Metrics)
	}
	// 一根直线式拉升：RSI = 100，视为过热不计分 → 空仓
	ev.series["518880"] = mkEtf("518880", 60, 3, 0.005)
	if sig = etfSignal(def, ev); sig.Kind != "cash" {
		t.Fatalf("直线拉升 RSI 超买应不计分： %+v（metrics %v）", sig, sig.Metrics)
	}
	// 一路下跌：评分为负 → 空仓
	ev.series["518880"] = mkEtf("518880", 60, 3, -0.005)
	if sig = etfSignal(def, ev); sig.Kind != "cash" {
		t.Fatalf("下跌趋势评分为负应空仓： %+v", sig)
	}
}

func TestEtfSignalSectorRotation(t *testing.T) {
	def := EtfStrategyByCode("etf_sector_rot")
	ev := &etfEval{p: etfParams{}, series: map[string]*EtfSeries{
		"512800": mkEtf("512800", 60, 1, 0.004), "512480": mkEtf("512480", 60, 1, 0.001),
	}, date: "D59"}
	if sig := etfSignal(def, ev); sig.Weights["512800"] != 1 {
		t.Fatalf("应选 20 日动量最强的银行ETF： %+v", sig)
	}
	ev.series["512800"] = mkEtf("512800", 60, 1, -0.004)
	ev.series["512480"] = mkEtf("512480", 60, 1, -0.001)
	if sig := etfSignal(def, ev); sig.Kind != "cash" {
		t.Fatalf("行业全部下跌应空仓： %+v", sig)
	}
}

func TestEtfParamsPoolAndWeights(t *testing.T) {
	def := EtfStrategyByCode("etf_mom_rot")
	p := parseEtfParams(def, []byte(`{"lookback": 20}`))
	if len(p.codes("pool")) != 5 || p.num("lookback", 13) != 20 {
		t.Fatalf("默认参数应被覆盖、其余保留: %v", p)
	}
	if pool := p.poolCodes(def); len(pool) != 5 {
		t.Fatalf("动量轮动涉及 5 只 ETF: %v", pool)
	}
	allw := EtfStrategyByCode("etf_all_weather")
	if pool := parseEtfParams(allw, nil).poolCodes(allw); len(pool) != 4 {
		t.Fatalf("全天候涉及 4 只 ETF: %v", pool)
	}
	// 注册表里的标的池必须在 ETF 标的池目录里，否则同步不到行情
	for _, d := range etfStrategies {
		for _, c := range parseEtfParams(&d, nil).poolCodes(&d) {
			if _, ok := etfs.Get(c); !ok {
				t.Fatalf("%s 引用了不在标的池目录里的 ETF %s", d.Code, c)
			}
		}
	}
	w := normalizeWeights(map[string]float64{"A": 3, "B": 1})
	if math.Abs(w["A"]-0.75) > 1e-12 || math.Abs(w["B"]-0.25) > 1e-12 {
		t.Fatalf("权重应归一化: %v", w)
	}
}

func TestEtfSimExecutesAtOpenWithFee(t *testing.T) {
	e := &EtfSeries{Code: "X", idx: map[string]int{}}
	for i, p := range []float64{10, 10, 12} {
		d := []string{"D0", "D1", "D2"}[i]
		e.idx[d] = i
		e.Dates = append(e.Dates, d)
		e.Open = append(e.Open, p)
		e.Cl = append(e.Cl, p)
	}
	sm := &etfSim{series: map[string]*EtfSeries{"X": e}, fee: 0.001, shares: map[string]float64{}, cash: 1}
	target := etfTarget{Kind: "asset", Weights: single("X")}
	if !sm.tradable(&target, "D1") {
		t.Fatal("D1 有 K 线，应可交易")
	}
	sm.execute(&target, "D1")
	// 1 元资金按开盘价 10 元买入，手续费 0.1%：成交额 = 1/(1+0.001)，买入后现金为 0
	if math.Abs(sm.shares["X"]-(1/1.001)/10) > 1e-12 || math.Abs(sm.cash) > 1e-12 {
		t.Fatalf("买入份额 / 现金不对: %v %v", sm.shares, sm.cash)
	}
	if v := sm.value("D2", false); math.Abs(v-(1/1.001)/10*12) > 1e-9 {
		t.Fatalf("D2 收盘市值不对: %v", v)
	}
	// 目标改成空仓：D2 开盘全部卖出
	cashT := etfTarget{Kind: "cash", Weights: map[string]float64{}}
	sm.execute(&cashT, "D2")
	if sm.shares["X"] != 0 || math.Abs(sm.cash-(1/1.001)/10*12*0.999) > 1e-9 {
		t.Fatalf("清仓后应全是现金（扣卖出费）: %v %v", sm.shares, sm.cash)
	}
}

func TestSimulateGridBuysDipsSellsRallies(t *testing.T) {
	// 20 元建仓 → 跳空到 18.8 触发买入一格（按开盘价 18.8 成交）→ 20.5 触发卖出一格 → 回到 20 元
	prices := []float64{20, 18.8, 20.5, 20, 20}
	e := &EtfSeries{Code: "G", idx: map[string]int{}}
	for i, p := range prices {
		e.Dates = append(e.Dates, "D"+string(rune('0'+i)))
		e.Open = append(e.Open, p)
		e.High = append(e.High, p)
		e.Low = append(e.Low, p)
		e.Cl = append(e.Cl, p)
	}
	g, curve := simulateGrid(e, 0, len(prices)-1, 0.05, 0.5, 0, nil)
	if g.buys != 1 || g.sells != 1 {
		t.Fatalf("应各触发一次买入与卖出: 买 %d 卖 %d（base=%v）", g.buys, g.sells, g.base)
	}
	if math.Abs(g.base-20*0.95*1.05) > 1e-9 {
		t.Fatalf("档位基准应先下移 5%% 再上移 5%%: %v", g.base)
	}
	// 收盘价回到起点：买入持有不赚不赔，网格多做了一格低买高卖，净值应高于 1
	if last := curve[len(curve)-1].Strategy; last <= 1.0 {
		t.Fatalf("网格净值 %v 应高于买入持有的 1.0", last)
	}
}

func TestWeeklyWinRate(t *testing.T) {
	mk := func(d string, v float64) EquityPoint { return EquityPoint{Date: d, Strategy: v} }
	curve := []EquityPoint{
		mk("2026-10-08", 1.0), mk("2026-10-09", 1.01), // W41: 涨
		mk("2026-10-12", 0.99), mk("2026-10-16", 1.005), // W42: 涨（1.005 > 1.01? 否 → 跌）
		mk("2026-10-19", 0.98), mk("2026-10-23", 0.97), // W43: 跌
	}
	if w := weeklyWinRate(curve); math.Abs(w-1.0/3) > 1e-9 {
		t.Fatalf("三周里一周上涨，周胜率应为 1/3: %v", w)
	}
}

func TestEtfSignalTriRotationAndCadence(t *testing.T) {
	def := EtfStrategyByCode("etf_erba_tri")
	p := parseEtfParams(def, nil)
	if len(p.codes("pool")) != 3 || p.num("every", 0) != 5 {
		t.Fatalf("三标的轮动的默认参数不对: %v", p)
	}
	up := mkEtf("518880", 60, 5, 0.004)
	ev := &etfEval{p: p, series: map[string]*EtfSeries{
		"510050": mkEtf("510050", 60, 3, 0.001), "159949": mkEtf("159949", 60, 2, -0.002), "518880": up,
	}, date: "D59"}
	if sig := etfSignal(def, ev); sig.Weights["518880"] != 1 {
		t.Fatalf("应选近 20 日涨幅最大的黄金ETF: %+v", sig)
	}
	ev.series["510050"] = mkEtf("510050", 60, 3, -0.001)
	ev.series["518880"] = mkEtf("518880", 60, 5, -0.003)
	if sig := etfSignal(def, ev); sig.Kind != "cash" {
		t.Fatalf("三只都下跌应空仓: %+v", sig)
	}
	// 每 5 个交易日检查一次：检查日由交易日历序号决定（序号 ≡ 4 mod 5），与回测区间从哪天开始无关。
	// 区间第一个交易日的序号为 0 时，下标 4、9 是检查日；换成从序号 3 开始，检查日落在下标 1、6、11——
	// 两边对应的是同一批日历序号（4、9、14），同一天在哪个区间里回测都是检查日。
	for _, c := range []struct {
		base, shift int
		want        map[int]bool
	}{
		{0, 0, map[int]bool{4: true, 9: true}},
		{3, 0, map[int]bool{1: true, 6: true, 11: true}},
		{3, 1, map[int]bool{0: true, 5: true, 10: true}}, // 相位对照：整体平移 1 个交易日
		{3, 5, map[int]bool{1: true, 6: true, 11: true}}, // 平移一个整周期 = 没平移
	} {
		for i := 0; i < 12; i++ {
			if got := etfEveryDue(c.base, i, 5, c.shift); got != c.want[i] {
				t.Fatalf("base=%d shift=%d 下标 %d: 检查日 = %v，期望 %v", c.base, c.shift, i, got, c.want[i])
			}
		}
	}
	if etfEveryDue(3, 4, 0, 0) {
		t.Fatal("every = 0 表示不按交易日序号检查")
	}
}

// ETF 份额拆分在不复权价上是"腰斩"：换算成前复权价后，拆分前后的收益才是真实的。
func TestEtfSeriesAdjustForward(t *testing.T) {
	// 不复权收盘：第 3 天 1 拆 2；因子在拆分日翻倍
	mk := func(adj []float64) *EtfSeries {
		return &EtfSeries{Dates: []string{"d1", "d2", "d3", "d4"}, Open: []float64{2, 2.05, 1.06, 1.08},
			High: []float64{2.1, 2.1, 1.1, 1.2}, Low: []float64{1.9, 2.0, 1.0, 1.05},
			Cl: []float64{2.0, 2.1, 1.05, 1.1}, adj: adj}
	}
	e := mk([]float64{1, 1, 2, 2})
	e.adjustForward()
	// 最新一天的因子为 2：前复权价 = 原始价 ÷ 2（拆分前）、原始价（拆分后）
	for i, want := range []float64{1.0, 1.05, 1.05, 1.1} {
		if math.Abs(e.Cl[i]-want) > 1e-12 {
			t.Fatalf("第 %d 天前复权收盘应为 %v，实际 %v", i+1, want, e.Cl[i])
		}
	}
	if r := e.Cl[3]/e.Cl[1] - 1; math.Abs(r-1.1/1.05+1) > 1e-12 { // 拆分前后两天的真实收益
		t.Fatalf("跨拆分日的收益应为 +4.76%%: %v", r)
	}
	if math.Abs(e.Open[0]-1.0) > 1e-12 || math.Abs(e.High[0]-1.05) > 1e-12 || math.Abs(e.Low[0]-0.95) > 1e-12 {
		t.Fatalf("开高低也要一并换算: %v %v %v", e.Open, e.High, e.Low)
	}
	// 最后一天的因子还未知（当天的后复权价还没出）：沿用上一个已知因子，结果相同
	e = mk([]float64{1, 1, 2, 0})
	e.adjustForward()
	if math.Abs(e.Cl[3]-1.1) > 1e-12 || math.Abs(e.Cl[2]-1.05) > 1e-12 {
		t.Fatalf("因子未知的行应沿用上一个已知因子: %v", e.Cl)
	}
	// 因子全都未知：不调整
	e = mk(nil)
	e.adjustForward()
	if e.Cl[2] != 1.05 {
		t.Fatalf("没有因子时不应调整: %v", e.Cl)
	}
}

// ETF 回测同样看可成交性（tradable）：要买入的 ETF 开盘封在涨停上买不进、要卖出的开盘跌停卖不出，
// 整次换仓顺延到下一交易日开盘。幅度按品种：跟踪创业板 / 科创板指数的 ETF 是 20%，其余 10%。
func TestEtfSimDefersWhenOpenAtLimit(t *testing.T) {
	mk := func(code string, opens, closes []float64) *EtfSeries {
		e := &EtfSeries{Code: code, idx: map[string]int{}}
		for i := range opens {
			d := "D" + string(rune('0'+i))
			e.idx[d] = i
			e.Dates = append(e.Dates, d)
			e.Open = append(e.Open, opens[i])
			e.Cl = append(e.Cl, closes[i])
		}
		return e
	}
	flat := func(p float64, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = p
		}
		return out
	}
	buyOK := func(code string, opens []float64) bool { // 执行日 D1 开盘买入能不能成交
		e := mk(code, opens, flat(10, len(opens)))
		sm := &etfSim{series: map[string]*EtfSeries{code: e}, shares: map[string]float64{}, cash: 1}
		return sm.tradable(&etfTarget{Kind: "asset", Weights: single(code)}, "D1")
	}
	cases := []struct {
		code string
		open float64
		ok   bool
		note string
	}{
		{"510300", 11.00, false, "沪深300ETF 开盘 11.00 = 涨停价（10%）：买不进"},
		{"510300", 10.99, true, "差一分钱到涨停价：买得到"},
		{"510300", 9.00, true, "开盘跌停时买入没有障碍"},
		{"159915", 11.20, true, "创业板ETF 幅度 20%：开盘 +12% 没到涨停价"},
		{"159915", 12.00, false, "创业板ETF 开盘 12.00 = 涨停价：买不进"},
		{"512480", 11.00, false, "行业 ETF（半导体）幅度 10%"},
	}
	for _, c := range cases {
		if got := buyOK(c.code, []float64{10, c.open, 10.5, 10.5}); got != c.ok {
			t.Errorf("%s %s：tradable 应为 %v，实际 %v", c.code, c.note, c.ok, got)
		}
	}

	// 卖出：持仓的 ETF 执行日开盘跌停，卖不出，换仓顺延；次日开盘脱离跌停价就能卖
	e := mk("510050", []float64{10, 10, 9.00, 9.20, 9.20}, []float64{10, 10, 9.10, 9.10, 9.10})
	sm := &etfSim{series: map[string]*EtfSeries{"510050": e}, shares: map[string]float64{"510050": 0.1}, cash: 0}
	cashT := etfTarget{Kind: "cash", Weights: map[string]float64{}}
	if sm.tradable(&cashT, "D2") {
		t.Fatal("开盘跌停（9.00 = 跌停价）卖不出，应顺延")
	}
	if !sm.tradable(&cashT, "D3") {
		t.Fatal("D3 开盘 9.20 不在跌停价上，应能卖出")
	}
	// 封在涨停上卖出没有障碍（买盘在排队）
	e2 := mk("510050", []float64{10, 10, 11.00, 11.00}, []float64{10, 10, 11.00, 11.00})
	sm2 := &etfSim{series: map[string]*EtfSeries{"510050": e2}, shares: map[string]float64{"510050": 0.1}, cash: 0}
	if !sm2.tradable(&cashT, "D2") {
		t.Fatal("开盘涨停时卖出应能成交")
	}
	// 目标里还有它、只是要减仓：开盘跌停同样卖不出
	keep := etfTarget{Kind: "asset", Weights: map[string]float64{"510050": 0.5}}
	if sm.tradable(&keep, "D2") {
		t.Fatal("减仓方向开盘跌停，应顺延")
	}
}

// 日历比行情长、指数中间缺一天时，卡片和曲线仍以同一段实际行情为准。
func TestEtfBenchmarkUsesAvailableCloses(t *testing.T) {
	s, rollback := openTestTx(t)
	defer rollback()
	for _, table := range []string{"trade_calendar", "etf_bars", "index_bars"} {
		if err := s.DB.Exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM " + table + " WITH NO DATA").Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{
		`INSERT INTO trade_calendar (date, is_open)
		 SELECT to_char(d, 'YYYY-MM-DD'), true FROM generate_series(date '2024-01-01', date '2024-03-01', interval '1 day') d
		 WHERE extract(isodow FROM d) <= 5`,
		`INSERT INTO etf_bars (etf_code, trade_date, open, high, low, close, adj_factor)
		 SELECT '510300', date, 1, 1, 1, 1, 1 FROM trade_calendar WHERE date <= '2024-02-28'`,
		`INSERT INTO index_bars (index_code, trade_date, open, high, low, close, volume)
		 SELECT '000300', date, 100, 100, 80, CASE WHEN date = '2024-01-01' THEN 100 ELSE 80 END, 0
		 FROM trade_calendar WHERE date NOT IN ('2024-02-12','2024-02-28')`,
	} {
		if err := s.DB.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.backtestEtf(context.Background(), BacktestParams{StrategyCode: "etf_erba", StartDate: "2024-01-01", EndDate: "2024-03-01"})
	if err != nil || !res.OK || len(res.Curve) == 0 {
		t.Fatalf("回测失败：%v %+v", err, res)
	}
	// 2 月 28 日指数缺失且之后 ETF 无数据，末点应取最后有共同报价的 2 月 27 日。
	if last := res.Curve[len(res.Curve)-1]; last.Date != "2024-02-27" || math.Abs(res.BenchmarkReturn+20) > 1e-10 {
		t.Fatalf("实际区间或基准收益有误：%+v，收益 %v", last, res.BenchmarkReturn)
	}
	for _, pt := range res.Curve[1:] {
		if pt.Benchmark != 0.8 {
			t.Fatalf("%s 的指数净值为 %v，期望 0.8", pt.Date, pt.Benchmark)
		}
	}
}
