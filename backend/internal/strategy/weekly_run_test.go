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
	putCal(t, s, monday, "2033-01-10", weekdays(monday, "2033-01-10"))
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
	if r := run(); r.RunId != 0 || r.Week != week || !strings.Contains(r.Message, friday) {
		t.Fatalf("周一手动运行应提示等周五收盘：%+v", r)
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
	if r := run(); r.RunId != 0 || !strings.Contains(r.Message, "尚未到齐") {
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
	if r := run(); r.RunId != 0 || r.Message == "" {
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
	if r := lookup(""); r.Week != week || r.DecisionDate != friday || len(r.Recommendations) != 10 {
		t.Fatalf("周五最新一期：%+v", r)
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
	if r := run(); r.RunId != 0 || r.Week != "2033-W02" || !strings.Contains(r.Message, "2033-01-14") {
		t.Fatalf("新一周手动运行：%+v", r)
	}
	if r := lookup(""); r.Week != week || r.DecisionDate != friday || len(r.Recommendations) != 10 {
		t.Fatalf("等待期间应继续显示上周正式名单：%+v", r)
	}
}
