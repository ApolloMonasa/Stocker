package strategy

import (
	"context"
	"testing"
	"time"

	"stocker/backend/pkg/database"
)

// 同一条推荐先只有买入日，再补足 5、20 个交易日；中间除权后，各期收益仍按同一口径计算。
func TestTrackRecommendationsRefresh(t *testing.T) {
	s, rollback := openTestTx(t)
	defer rollback()
	exec := func(sql string) {
		t.Helper()
		if err := s.DB.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"recommendations", "daily_bars"} {
		exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM " + table + " WITH NO DATA")
	}
	putCal(t, s, "2033-01-31", "2033-03-02", weekdays("2033-01-31", "2033-03-02"))
	s.Now = func() time.Time { return time.Date(2033, 3, 2, 18, 0, 0, 0, shanghai) }
	if err := s.EnsureStrategies(context.Background()); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO strategy_runs (strategy_id,week,status,detail)
        SELECT id,'2033-W05','success','{"data_date":"2033-01-31"}' FROM strategies WHERE code='div_lowvol'`)
	exec(`INSERT INTO recommendations (id, run_id, strategy_id, stock_code, week, buy_price)
        SELECT 1,id,strategy_id,'sample',week,99 FROM strategy_runs
        WHERE week='2033-W05' AND detail->>'data_date'='2033-01-31' LIMIT 1`)
	exec("INSERT INTO daily_bars (stock_code, trade_date, open, close, adj_factor) VALUES ('sample','2033-02-01', 8, 8, 1)")
	check := func(wantUpdates int, price, toDate float64, week, month *float64) {
		t.Helper()
		n, err := s.TrackRecommendationsNow(context.Background())
		if err != nil || n != wantUpdates {
			t.Fatalf("更新 %d 条，期望 %d：%v", n, wantUpdates, err)
		}
		var r database.Recommendation
		if err := s.DB.First(&r, 1).Error; err != nil {
			t.Fatal(err)
		}
		equal := func(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
		if r.BuyPrice != price || !equal(r.RetToDate, &toDate) || !equal(r.Ret1W, week) || !equal(r.Ret1M, month) {
			t.Fatalf("收益或买入基准不符：%+v", r)
		}
	}
	check(1, 8, 0, nil, nil)
	exec("INSERT INTO daily_bars (stock_code, trade_date, open, close, adj_factor) VALUES ('sample','2033-02-08', 4, 5, 2)")
	week, month := 25.0, 50.0
	check(1, 4, 25, &week, nil)
	exec("INSERT INTO daily_bars (stock_code, trade_date, open, close, adj_factor) VALUES ('sample','2033-03-01', 5, 6, 2)")
	check(1, 4, 50, &week, &month)
	exec("INSERT INTO daily_bars (stock_code, trade_date, open, close, adj_factor) VALUES ('sample','2033-03-02', 6, 7, 2)")
	check(1, 4, 75, &week, &month)
	check(0, 4, 75, &week, &month)
	exec("DELETE FROM daily_bars WHERE trade_date = '2033-02-01'")
	if _, err := s.TrackRecommendationsNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	var rec database.Recommendation
	if err := s.DB.First(&rec, 1).Error; err != nil || rec.BuyPrice != 0 || rec.RetToDate != nil || rec.Ret1W != nil || rec.Ret1M != nil {
		t.Fatalf("缺少正确开盘价时仍保留了旧收益：%+v, %v", rec, err)
	}
}
