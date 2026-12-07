package strategy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"stocker/backend/pkg/database"
)

// targetOn 某个交易日收盘时在持的目标：按执行日顺序回放目标变化记录，取执行日不晚于 date 的最后一条；
// 还没建仓时为 nil。只看持仓标的（Weights），不看说明文字。
func targetOn(switches []EtfSwitch, date string) map[string]float64 {
	var cur *etfTarget
	for i := range switches {
		if switches[i].Date <= date {
			cur = &switches[i].Target
		}
	}
	if cur == nil {
		return nil
	}
	return cur.Weights
}

func sameWeights(a, b map[string]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for c, w := range a {
		if w != b[c] {
			return false
		}
	}
	return true
}

// 「每 N 个交易日检查一次」的 ETF 策略（三标的轮动）：检查日按交易日历固定，与回测区间的起点无关。
//   - 回测：换个起始日，检查日不变——两个区间重叠的部分，过了各自的建仓日之后持仓完全一致
//     （以前从区间第一天数起：同一区间换个起始日结果就不同，页面上的数字取决于从哪天开始回测）；
//   - 结果里带 N 个相位的收益，第 1 个与本回测相同；每日 / 每周检查的策略没有；
//   - 实时信号：今天不是检查日时沿用上一次检查的结果（否则照着每天的信号操作就成了每天轮动），
//     并说明下次检查日。
//
// 用开发库里的 ETF 行情与交易日历；未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestEtfEveryCheckAnchored(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	def := EtfStrategyByCode("etf_erba_tri")
	const every = 5
	run := func(d *EtfStrategyDef, start, end string) (*BacktestResult, []EtfSwitch) {
		t.Helper()
		res, sw, _, err := s.etfBacktestFull(ctx, d, BacktestParams{StartDate: start, EndDate: end, FeeBps: s.Cfg.FeeBps})
		if err != nil || !res.OK {
			t.Fatalf("%s %s ~ %s: %v %+v", d.Code, start, end, err, res)
		}
		return res, sw
	}
	var latest string
	s.DB.Model(&database.EtfBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&latest)
	if latest < "2026-12-04" {
		t.Skipf("ETF 行情只到 %s，本测试按截至 2026-12-04 的开发库写的", latest)
	}
	open := func(start, end string) (dates []string) {
		s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date >= ? AND date <= ?", start, end).
			Order("date").Pluck("date", &dates)
		return dates
	}

	// ---- 1. 检查日与回测起点无关 ----
	const end = "2026-12-04"
	_, swA := run(def, "2026-10-20", end) // 34 个交易日（回测要求至少 30 个）
	_, swB := run(def, "2026-10-23", end) // 晚 3 个交易日开始
	datesB := open("2026-10-23", end)
	base, err := s.tradingDayIndex(ctx, datesB[0])
	if err != nil {
		t.Fatal(err)
	}
	first := -1 // B 的第一个（按日历固定的）检查日的下标；区间第一天的那次不算
	for i := 1; i < len(datesB); i++ {
		if etfEveryDue(base, i, every, 0) {
			first = i
			break
		}
	}
	if first < 0 || first+1 >= len(datesB) {
		t.Skip("区间太短，B 里没有按日历固定的检查日")
	}
	for _, d := range datesB[first+1:] { // 检查日的下一个交易日开盘执行，从那天起两个区间的持仓应当一致
		if a, b := targetOn(swA, d), targetOn(swB, d); !sameWeights(a, b) {
			t.Fatalf("%s 起两个区间应同一天检查、同一持仓：A=%v B=%v", d, a, b)
		}
	}

	// ---- 2. 相位收益 ----
	year, _ := run(def, "2025-12-06", "2026-12-06")
	if len(year.PhaseReturns) != every || year.PhaseReturns[0] != year.TotalReturn {
		t.Fatalf("应带 %d 个相位的收益且第 1 个与本回测相同: %v（本回测 %v）", every, year.PhaseReturns, year.TotalReturn)
	}
	seen := map[float64]bool{}
	for _, r := range year.PhaseReturns {
		seen[r] = true
	}
	if len(seen) < 2 {
		t.Fatalf("5 个相位的结果不应全部相同: %v", year.PhaseReturns)
	}
	for _, code := range []string{"etf_erba", "etf_sector_rot"} { // 每日 / 每周检查：没有相位可言
		if res, _ := run(EtfStrategyByCode(code), "2026-10-20", end); res.PhaseReturns != nil {
			t.Fatalf("%s 不是按交易日序号检查的策略，不应带相位收益: %v", code, res.PhaseReturns)
		}
	}

	// ---- 3. 检查日程 ----
	idx := func(date string) int {
		n, err := s.tradingDayIndex(ctx, date)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// check 回测眼里某一天是不是检查日：直接用回测的函数（日历序号即区间下标，base = 0）。
	// 日程必须与它一致——两处各写一遍取余的时候，实时信号曾经比回测晚一天检查。
	check := func(date string) bool { return etfEveryDue(0, idx(date), every, 0) }
	var days []string // 最近 400 个交易日（升序，最后一个是最新行情日）
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date <= ?", latest).
		Order("date DESC").Limit(400).Pluck("date", &days)
	if len(days) < 30 {
		t.Skip("交易日历太短")
	}
	for i, j := 0, len(days)-1; i < j; i, j = i+1, j-1 {
		days[i], days[j] = days[j], days[i]
	}
	// 按回测的定义逐日推出"最近一次检查"与"下次检查"（暴力：前后各找最近的一个检查日），日程必须与之逐日一致。
	// 只检查下次检查日也落在已知日期里的那些天（离最新行情日不足 N 个交易日的，下次检查日要看日历延伸到多远）。
	for k := every; k+every < len(days); k++ {
		d := days[k]
		expLast, expNext := "", ""
		for j := k; j >= 0 && expLast == ""; j-- {
			if check(days[j]) {
				expLast = days[j]
			}
		}
		for j := k + 1; j < len(days) && expNext == ""; j++ {
			if check(days[j]) {
				expNext = days[j]
			}
		}
		last, next, isToday, err := s.etfCheckSchedule(ctx, d, every)
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if last != expLast || next != expNext || isToday != check(d) {
			t.Fatalf("%s（序号 %d）: 日程给出 last=%q next=%q isToday=%v，按回测的检查日应为 last=%q next=%q isToday=%v",
				d, idx(d), last, next, isToday, expLast, expNext, check(d))
		}
	}
	last, next, isToday, err := s.etfCheckSchedule(ctx, latest, every)
	if err != nil {
		t.Fatal(err)
	}
	if isToday != check(latest) || isToday != (last == latest) {
		t.Fatalf("最新行情日 %s: isToday=%v，回测认为是不是检查日 = %v（last=%q）", latest, isToday, check(latest), last)
	}

	// ---- 4. 实时信号沿用最近一次检查的结果 ----
	sig, date, err := s.EtfSignalNow(ctx, def.Code)
	if err != nil {
		t.Fatal(err)
	}
	if date != latest {
		t.Fatalf("信号日期应为最新行情日 %s，实际 %s", latest, date)
	}
	asOf := last
	if isToday {
		asOf = latest
	}
	params := s.etfParamsFor(ctx, def)
	series, err := s.loadEtfSeries(ctx, params.poolCodes(def), dateMinusDays(latest, 460), latest)
	if err != nil {
		t.Fatal(err)
	}
	want := etfSignal(def, &etfEval{series: series, date: asOf, p: params})
	if !sameWeights(sig.Weights, want.Weights) || sig.Kind != want.Kind {
		t.Fatalf("实时信号应等于 %s 收盘检查的结果: 得到 %+v，期望 %+v", asOf, sig, want)
	}
	if wantNote := etfCheckNote(last, next, isToday); len(sig.Note) < len(wantNote) || sig.Note[len(sig.Note)-len(wantNote):] != wantNote {
		t.Fatalf("信号说明应交代检查日程:\n 得到 %q\n 应含 %q", sig.Note, wantNote)
	}
}

// runEtfBacktest 跑一次 ETF 回测（要求成功），返回统计与持仓变化记录。
func runEtfBacktest(t *testing.T, s *Server, def *EtfStrategyDef, start, end string) (*BacktestResult, []EtfSwitch) {
	t.Helper()
	res, sw, _, err := s.etfBacktestFull(context.Background(), def, BacktestParams{StartDate: start, EndDate: end, FeeBps: s.Cfg.FeeBps})
	if err != nil || !res.OK {
		t.Fatalf("%s %s ~ %s: %v %+v", def.Code, start, end, err, res)
	}
	return res, sw
}

// 「每周最后一个交易日检查一次」的 ETF 策略（行业 ETF 动量轮动）：实时信号与回测是同一个策略。
//   - 回测里两次检查之间一直拿着上一次检查的结果，实时信号在周中也必须沿用上一周检查的结果
//     （以前每天都按"今天收盘"重新排名：周一到周四页面上显示的是今天的第一名，实际拿着的是上周五选的那只）；
//   - 检查日程（最近一次 / 下次检查日、今天是不是检查日）与按交易日历直接推出来的逐日一致。
//
// 用开发库里的 ETF 行情与交易日历；未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestEtfWeeklySignalFollowsChecks(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	def := EtfStrategyByCode("etf_sector_rot")
	if def == nil || def.Rebalance != RebalanceWeekly {
		t.Fatal("行业 ETF 动量轮动应为每周检查的策略")
	}
	var latest string
	s.DB.Model(&database.EtfBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&latest)
	if latest < "2026-12-04" {
		t.Skipf("ETF 行情只到 %s，本测试按截至 2026-12-04 的开发库写的", latest)
	}
	params := s.etfParamsFor(ctx, def)
	openBetween := func(start, end string) (dates []string) {
		s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date >= ? AND date <= ?", start, end).
			Order("date").Pluck("date", &dates)
		return dates
	}

	// ---- 1. 回测：两次检查之间，每一天拿着的都是最近一次检查日收盘的信号 ----
	const start = "2026-06-01"
	_, sw := runEtfBacktest(t, s, def, start, latest)
	dates := openBetween(start, latest)
	series, err := s.loadEtfSeries(ctx, params.poolCodes(def), dateMinusDays(start, 460), latest)
	if err != nil {
		t.Fatal(err)
	}
	lastCheck := dates[0] // 区间第一天收盘出一次信号，下一交易日开盘执行
	for i, d := range dates {
		if i == 0 {
			continue // 第一天收盘才出信号，还没有持仓
		}
		if isLastOfWeekDay(dates, i-1) {
			lastCheck = dates[i-1]
		}
		want := etfSignal(def, &etfEval{series: series, date: lastCheck, p: params})
		if a := targetOn(sw, d); !sameWeights(a, want.Weights) {
			t.Fatalf("%s 应拿着 %s 收盘检查的结果 %v，实际 %v", d, lastCheck, want.Weights, a)
		}
	}

	// ---- 2. 检查日程：与按交易日历直接推出来的逐日对照 ----
	var cal []string // 日历里全部开市日（升序，含未来）
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true").Order("date").Pluck("date", &cal)
	var calLast string
	s.DB.Model(&database.TradeCalendar{}).Select("COALESCE(MAX(date), '')").Scan(&calLast)
	isoWeek := func(d string) string {
		tt, _ := time.ParseInLocation("2006-01-02", d, time.Local)
		y, w := tt.ISOWeek()
		return fmt.Sprintf("%d-W%02d", y, w)
	}
	// 周末交易日：日历里它的下一个开市日换周了（最后一个开市日之后有没有，要看日历覆没覆盖到那周的周日）
	weekEnder := func(i int) bool {
		d := cal[i]
		tt, _ := time.ParseInLocation("2006-01-02", d, time.Local)
		sunday := tt.AddDate(0, 0, 7-int(tt.Weekday())).Format("2006-01-02") // 本周最后一天（不含当天）
		if i+1 < len(cal) {
			return isoWeek(cal[i+1]) != isoWeek(d)
		}
		if calLast >= sunday {
			return true // 日历覆盖到周日、之后没有别的开市日
		}
		// 日历没覆盖到：本周余下的日子里只剩周末才算周末交易日（与 noMoreOpenDays 的工作日推断一致）
		for x := tt.AddDate(0, 0, 1); x.Format("2006-01-02") <= sunday; x = x.AddDate(0, 0, 1) {
			if wd := x.Weekday(); wd >= time.Monday && wd <= time.Friday {
				return false
			}
		}
		return true
	}
	enders := make([]bool, len(cal))
	for i := range cal {
		enders[i] = weekEnder(i)
	}
	lo := len(cal) - 400
	if lo < 0 {
		lo = 0
	}
	for i := lo; i < len(cal); i++ {
		d := cal[i]
		if d > latest {
			break // 只对行情到过的日子检查（它们之前的日历是完整的）
		}
		expLast, expNext := "", ""
		for j := i; j >= 0 && expLast == ""; j-- {
			if enders[j] {
				expLast = cal[j]
			}
		}
		for j := i + 1; j < len(cal) && expNext == ""; j++ {
			if enders[j] {
				expNext = cal[j]
			}
		}
		last, next, isToday, err := s.etfWeeklySchedule(ctx, d)
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if last != expLast || next != expNext || isToday != enders[i] {
			t.Fatalf("%s（%s）: 日程给出 last=%q next=%q isToday=%v，按日历应为 last=%q next=%q isToday=%v",
				d, isoWeek(d), last, next, isToday, expLast, expNext, enders[i])
		}
	}

	// ---- 3. 实时信号 = 最近一次检查日收盘的结果，并交代检查日程 ----
	checkLive := func(latest string) { // 以 latest 为最新行情日（事务里删掉它之后的 ETF 行情来模拟周中）
		sig, date, err := s.EtfSignalNow(ctx, def.Code)
		if err != nil {
			t.Fatal(err)
		}
		last, next, isToday, err := s.etfWeeklySchedule(ctx, latest)
		if err != nil {
			t.Fatal(err)
		}
		if date != latest {
			t.Fatalf("信号日期应为最新行情日 %s，实际 %s", latest, date)
		}
		asOf := last
		if isToday {
			asOf = latest
		}
		want := etfSignal(def, &etfEval{series: series, date: asOf, p: params})
		if !sameWeights(sig.Weights, want.Weights) || sig.Kind != want.Kind {
			t.Fatalf("最新行情日 %s 的实时信号应等于 %s 收盘检查的结果: 得到 %+v，期望 %+v", latest, asOf, sig, want)
		}
		if note := etfCheckNote(last, next, isToday); !strings.HasSuffix(sig.Note, note) {
			t.Fatalf("信号说明应交代检查日程:\n 得到 %q\n 应以 %q 结尾", sig.Note, note)
		}
	}
	checkLive(latest)
	// 周中：删掉某个周三之后的 ETF 行情（事务里，测试结束回滚），最新行情日落在周三——不是检查日，沿用上周五的结果。
	// 挑一个"周三重新排名的话第一名会变"的周三：排名没变的那些周，沿用与不沿用结果相同，测不出问题。
	var wed, wedPrev string
	for i := len(dates) - 1; i >= 0 && wed == ""; i-- {
		d := dates[i]
		tt, _ := time.ParseInLocation("2006-01-02", d, time.Local)
		if tt.Weekday() != time.Wednesday {
			continue
		}
		var prev []string
		mon := tt.AddDate(0, 0, -2).Format("2006-01-02")
		s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date < ?", mon).Order("date DESC").Limit(1).Pluck("date", &prev)
		if len(prev) != 1 {
			continue
		}
		a := etfSignal(def, &etfEval{series: series, date: d, p: params}).Weights
		b := etfSignal(def, &etfEval{series: series, date: prev[0], p: params}).Weights
		if !sameWeights(a, b) {
			wed, wedPrev = d, prev[0]
		}
	}
	if wed == "" {
		t.Skip("行情里找不到排名在周中发生变化的周三")
	}
	if err := s.DB.Where("trade_date > ?", wed).Delete(&database.EtfBar{}).Error; err != nil {
		t.Fatal(err)
	}
	last, next, isToday, err := s.etfWeeklySchedule(ctx, wed)
	if err != nil || isToday {
		t.Fatalf("周三 %s 不应是检查日: %v %v", wed, isToday, err)
	}
	// 上周五 = 本周一之前最后一个开市日；下周五 = 本周日之前最后一个开市日（日历覆盖到时）
	wt, _ := time.ParseInLocation("2006-01-02", wed, time.Local)
	mon := wt.AddDate(0, 0, -2).Format("2006-01-02") // 本周一
	sun := wt.AddDate(0, 0, 4).Format("2006-01-02")  // 本周日
	var prevFri, comingFri []string
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date < ?", mon).Order("date DESC").Limit(1).Pluck("date", &prevFri)
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date > ? AND date <= ?", wed, sun).Order("date DESC").Limit(1).Pluck("date", &comingFri)
	if len(prevFri) != 1 || last != prevFri[0] || last != wedPrev {
		t.Fatalf("周中的最近一次检查应是上周的最后一个交易日 %v，实际 %q", prevFri, last)
	}
	if len(comingFri) == 1 && next != comingFri[0] {
		t.Fatalf("周中的下次检查应是本周的最后一个交易日 %s，实际 %q", comingFri[0], next)
	}
	checkLive(wed)
}
