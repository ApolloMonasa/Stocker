package strategy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"stocker/backend/pkg/database"
	pb "stocker/backend/pkg/proto/strategy/v1"
)

// 走手动 RPC、定时任务和首页读取的真实入口；整个场景在同一个可回滚事务里运行。
func TestWeeklyRecommendationPublication(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	if err := s.EnsureStrategies(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec("UPDATE strategies SET enabled = (code = 'low_vol')").Error; err != nil {
		t.Fatal(err)
	}
	var st database.Strategy
	if err := s.DB.Where("code = 'low_vol'").First(&st).Error; err != nil {
		t.Fatal(err)
	}
	const monday, friday, week = "2033-01-03", "2033-01-07", "2033-W01"
	const prevFriday, prevWeek = "2032-12-31", "2032-W53"
	putCal(t, s, "2032-12-26", "2033-01-10", weekdays("2032-12-26", "2033-01-10"))
	for i := range 12 {
		code := fmt.Sprintf("T%05d", i)
		if err := s.DB.Create(&database.Stock{Code: code, Name: code, ListDate: "2020-01-01", Exchange: "SH"}).Error; err != nil {
			t.Fatal(err)
		}
		// 给低波动策略准备满 120 根以上日线，周五先只有半个市场的行情。
		end := friday
		if i >= 6 {
			end = "2033-01-06"
		}
		if err := s.DB.Exec(`
			INSERT INTO daily_bars (stock_code, trade_date, open, high, low, close, amount)
			SELECT ?, to_char(d, 'YYYY-MM-DD'), 10, 11, 9, 10 + sin(extract(doy FROM d)) * ?, 1e9
			FROM generate_series('2032-06-01'::date, ?::date, '1 day') d
			WHERE extract(isodow FROM d) <= 5`, code, float64(i+1)/100, end).Error; err != nil {
			t.Fatal(err)
		}
	}

	setTime := func(day string, hour int) {
		d, err := time.ParseInLocation(time.DateOnly, day, shanghai)
		if err != nil {
			t.Fatal(err)
		}
		s.Now = func() time.Time { return d.Add(time.Duration(hour) * time.Hour).UTC() }
	}
	run := func() *pb.RunStrategyResponse {
		t.Helper()
		r, err := s.RunStrategy(ctx, &pb.RunStrategyRequest{StrategyCode: st.Code})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	schedule := func() []RunResult {
		t.Helper()
		r, err := s.RunDueStrategies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	lookup := func(w string) *pb.GetRecommendationsResponse {
		t.Helper()
		r, err := s.GetRecommendations(ctx, &pb.GetRecommendationsRequest{StrategyCode: st.Code, Week: w})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	setTime(monday, 18)
	if r := schedule(); len(r) != 0 {
		t.Fatalf("周一定时任务不应提前运行或补发：%+v", r)
	}
	// 周一日线完整，仍然不能拿半个市场的上周五或更早的周四补算。
	if err := s.DB.SavePoint("before_partial_friday").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec("DELETE FROM daily_bars WHERE trade_date = ? AND stock_code < 'T00006'", prevFriday).Error; err != nil {
		t.Fatal(err)
	}
	if r := run(); r.RunId != 0 || !strings.Contains(r.Message, prevFriday) || !strings.Contains(r.Message, "尚未到齐") {
		t.Fatalf("缺上周五收盘价时应提示补行情：%+v", r)
	}
	if err := s.DB.RollbackTo("before_partial_friday").Error; err != nil {
		t.Fatal(err)
	}
	prev := run()
	if prev.RunId == 0 || prev.Week != prevWeek || prev.Recommended != 10 || !strings.Contains(prev.Message, prevFriday) {
		t.Fatalf("周一手动运行应补上周五的名单：%+v", prev)
	}
	if r := lookup(""); r.Week != prevWeek || r.WeekRelation != "previous" || r.DecisionDate != prevFriday || r.BuyDate != monday || len(r.Recommendations) != 10 {
		t.Fatalf("上周名单和买入基准日应跨年对齐：%+v", r)
	} else if r.Recommendations[0].RetToDate == nil || r.Recommendations[0].RetWeek != nil {
		t.Fatalf("已过买入日，补算应立即显示至今收益，未到期的周收益留空：%+v", r.Recommendations[0])
	}
	if r := run(); r.RunId != prev.RunId || r.Week != prevWeek || !strings.Contains(r.Message, "上周") {
		t.Fatalf("周中重复运行应复用同一份上周名单：%+v", r)
	}
	for _, table := range []string{"strategy_runs", "recommendations"} {
		var count int64
		if err := s.DB.Table(table).Where("week = ? AND strategy_id = ?", week, st.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("周一手动运行后 %s 有 %d 行，err=%v", table, count, err)
		}
	}

	// 模拟升级前已有的一只周一推荐。历史周次仍可读，本周旧记录应从首页与周次列表收起。
	old := database.StrategyRun{StrategyID: st.ID, Week: week, Status: "success", Detail: []byte(`{"data_date":"2033-01-03","selected":1}`)}
	if err := s.DB.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&database.Recommendation{StrategyID: st.ID, Week: week, RunID: old.ID, StockCode: "OLD"}).Error; err != nil {
		t.Fatal(err)
	}
	if r := lookup(""); r.Week == week {
		t.Fatalf("首页最新一期泄露了周一名单：%+v", r)
	}
	if r := lookup(week); len(r.Recommendations) != 0 {
		t.Fatalf("按周读取到了旧名单：%+v", r)
	}
	perf, err := s.GetPerformanceSummaryNow(ctx, st.Code)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range perf.Weeks {
		if w.Week == week {
			t.Fatalf("周次列表中还有提前生成的 %s", week)
		}
	}

	setTime("2033-01-10", 18)
	if r := lookup(week); len(r.Recommendations) != 0 {
		t.Fatalf("跨周后提前名单再次出现：%+v", r)
	}

	setTime(friday, 18)
	if r := run(); r.RunId != prev.RunId || r.Week != prevWeek || !strings.Contains(r.Message, "尚未到齐") {
		t.Fatalf("周五日线只到一半：%+v", r)
	}
	if r := schedule(); len(r) != 1 || r[0].RunID != 0 || r[0].Skipped == "" {
		t.Fatalf("定时运行应等待日线：%+v", r)
	}
	if err := s.DB.Exec(`INSERT INTO daily_bars (stock_code, trade_date, open, high, low, close, amount)
		SELECT stock_code, ?, open, high, low, close, amount FROM daily_bars
		WHERE trade_date = '2033-01-06' ON CONFLICT DO NOTHING`, friday).Error; err != nil {
		t.Fatal(err)
	}
	setTime(friday, 14)
	if r := run(); r.RunId != prev.RunId || r.Week != prevWeek {
		t.Fatalf("周五收盘前：%+v", r)
	}
	if r := schedule(); len(r) != 0 {
		t.Fatalf("收盘前定时任务提前运行：%+v", r)
	}

	setTime(friday, 18)
	published := schedule()
	if len(published) != 1 || published[0].RunID == 0 || published[0].RunID == old.ID ||
		published[0].Week != week || published[0].DataDate != friday || published[0].Recommended != 10 {
		t.Fatalf("周五定时运行应发布正式名单：%+v", published)
	}
	if r := lookup(""); r.Week != week || r.WeekRelation != "current" || r.DecisionDate != friday || len(r.Recommendations) != 10 {
		t.Fatalf("周五最新一期：%+v", r)
	}
	if r := lookup(prevWeek); r.Week != prevWeek || r.DecisionDate != prevFriday || len(r.Recommendations) != 10 {
		t.Fatalf("本周发布后仍应能查上周：%+v", r)
	}
	n, err := s.weekRecommendCount(ctx, st.ID, week)
	if n != 10 || err != nil {
		t.Fatalf("替换旧名单后有 %d 行，err=%v", n, err)
	}
	if r := run(); r.RunId != published[0].RunID || r.Recommended != 10 {
		t.Fatalf("重复手动运行：%+v", r)
	}
	if r := schedule(); len(r) != 0 {
		t.Fatalf("重复定时运行：%+v", r)
	}

	// 新一周开始、周一行情尚未入库：手动运行不应拿上周五的收盘再跑一次。
	setTime("2033-01-10", 10)
	if r := run(); r.RunId != published[0].RunID || r.Week != week || !strings.Contains(r.Message, friday) {
		t.Fatalf("新一周手动运行：%+v", r)
	}
	if r := lookup(""); r.Week != week || r.DecisionDate != friday || len(r.Recommendations) != 10 {
		t.Fatalf("等待期间应继续显示上周正式名单：%+v", r)
	}

	// 周五休市的短周应使用周四。周五即使有错误入库的日线也不能使用。
	const thursday = "2033-01-13"
	open := weekdays("2033-01-11", "2033-01-17")
	delete(open, "2033-01-14")
	putCal(t, s, "2033-01-11", "2033-01-17", open)
	if err := s.DB.Exec(`INSERT INTO daily_bars (stock_code, trade_date, open, high, low, close, amount)
		SELECT stock_code, day, open, high, low, close, amount FROM daily_bars
		CROSS JOIN (VALUES ('2033-01-13'), ('2033-01-14')) AS d(day)
		WHERE trade_date = ?`, friday).Error; err != nil {
		t.Fatal(err)
	}
	setTime("2033-01-17", 10)
	if r := run(); r.Week != "2033-W02" || r.Recommended != 10 {
		t.Fatalf("上周五休市应补上周四的名单：%+v", r)
	}
	if r := lookup(""); r.DecisionDate != thursday || r.BuyDate != "2033-01-17" {
		t.Fatalf("短周实际日期不符：%+v", r)
	}
	history, err := s.GetPerformanceSummary(ctx, &pb.GetPerformanceSummaryRequest{StrategyCode: st.Code})
	if err != nil || len(history.Weeks) < 3 || history.Weeks[0].DecisionDate != thursday ||
		history.Weeks[1].DecisionDate != friday || history.Weeks[2].DecisionDate != prevFriday {
		t.Fatalf("历史周次应按实际选股日倒序：%+v %v", history, err)
	}
	setTime("2033-01-24", 18)
	if r := lookup(""); r.Week != "2033-W02" || r.WeekRelation != "older" {
		t.Fatalf("更早的历史记录不能显示为上周：%+v", r)
	}
	if r := lookup("2033-W03"); r.Week != "2033-W03" || r.DecisionDate != "" || len(r.Recommendations) != 0 {
		t.Fatalf("明确选择缺少的周次时不应回退：%+v", r)
	}
}

// 历史选择器与历史胜率共用接口。未到期的名单也应该能选，已到期的零收益仍计入胜率分母。
func TestRecommendationHistoryAllPeriods(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	s.Now = func() time.Time { return time.Date(2033, 3, 11, 18, 0, 0, 0, shanghai) }
	putCal(t, s, "2033-01-03", "2033-03-14", weekdays("2033-01-03", "2033-03-14"))
	if err := s.DB.Exec(`
		WITH st AS (
			INSERT INTO strategies (code, name, rebalance) VALUES ('test_history', '历史样本', 'weekly') RETURNING id
		), runs AS (
			INSERT INTO strategy_runs (strategy_id, week, status, detail)
			SELECT st.id, to_char(d, 'IYYY-"W"IW'), 'success', jsonb_build_object('data_date', to_char(d, 'YYYY-MM-DD'))
			FROM st, generate_series('2033-01-07'::date, '2033-03-11'::date, '7 days') d
			RETURNING id, strategy_id, week
		)
		INSERT INTO recommendations (strategy_id, run_id, week, stock_code, ret_1w, ret_1m)
		SELECT strategy_id, id, week, code, CASE WHEN week <> '2033-W10' THEN weekly END,
		       CASE WHEN week = '2033-W01' THEN monthly END
		FROM runs CROSS JOIN (VALUES ('A', 0, -2), ('B', 2, NULL)) r(code, weekly, monthly)`).Error; err != nil {
		t.Fatal(err)
	}
	h, err := s.GetPerformanceSummary(t.Context(), &pb.GetPerformanceSummaryRequest{StrategyCode: "test_history"})
	if err != nil || len(h.Weeks) != 10 {
		t.Fatalf("应保留全部十期：%+v %v", h, err)
	}
	first, last := h.Weeks[9], h.Weeks[0]
	if first.Week != "2033-W01" || first.DecisionDate != "2033-01-07" || first.Tracked != 2 ||
		first.AvgRetMonth != -2 || last.DecisionDate != "2033-03-11" || last.Total != 2 || last.Tracked != 0 ||
		h.OverallWinRateWeek != 0.5 || h.OverallAvgRetWeek != 1 {
		t.Fatalf("历史日期、排序或胜率不符：%+v", h)
	}
}
