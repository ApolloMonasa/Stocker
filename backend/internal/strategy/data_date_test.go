package strategy

import (
	"context"
	"strings"
	"testing"
	"time"

	"stocker/backend/pkg/database"
)

// 推荐生成的数据截止日要看"行情到齐了哪一天"，不能取日历里今天之前的最后一个交易日：
// 配了 token 后日历延伸到明年年底，交易日 0 点到收盘后同步完成之前，"今天"是交易日却没有行情——
// 拿它当截止日，股票池过滤（要求决策日当天有行情）会把整个池子滤空，推荐 0 只
// （2026-12-07 周一 0 点，小市值推荐的连库测试当场抓到）。
//
// 用开发库的真实行情（事务里改），未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestLatestDataDateFollowsBars(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	var last string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&last)
	if last < "2026-12-04" {
		t.Skipf("行情只到 %s，本测试按截至 2026-12-04 的开发库写的", last)
	}
	var n int64
	s.DB.Model(&database.DailyBar{}).Where("trade_date = ?", last).Count(&n)
	// "今天"：last 之后日历里的下一个开市日（今天的行情还没有）
	var today string
	s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date > ?", last).Order("date").Limit(1).Pluck("date", &today)
	if today == "" {
		t.Skip("日历没有延伸到行情之后的日期")
	}
	tt, _ := time.ParseInLocation("2006-01-02", today, time.Local)
	s.Now = func() time.Time { return time.Date(tt.Year(), tt.Month(), tt.Day(), 10, 0, 0, 0, time.Local) }
	if err := s.DB.Where("trade_date > ?", last).Delete(&database.DailyBar{}).Error; err != nil {
		t.Fatal(err)
	}

	got, err := s.latestDataDate(ctx)
	if err != nil || got != last {
		t.Fatalf("今天的行情还没到：截止日应是行情到了的 %s，实际 %q（%v）", last, got, err)
	}
	// 手动运行：截止日仍是 last，照常给出推荐（以前截止日是今天，股票池被滤空，推荐 0 只）
	res, err := s.RunStrategyInternal(ctx, "low_vol")
	if err != nil {
		t.Fatal(err)
	}
	if res.DataDate != last || res.Recommended != 10 {
		t.Fatalf("手动运行应以 %s 为截止日选出 10 只: %+v", last, res)
	}

	// 同步进行到一半：今天先到了一半的股票——不算到齐，截止日不往前走
	half := int(n / 2)
	if err := s.DB.Exec(`INSERT INTO daily_bars (stock_code, trade_date, open, high, low, close, volume, amount, adj_factor, pre_close)
		SELECT stock_code, ?, open, high, low, close, volume, amount, adj_factor, pre_close FROM daily_bars
		WHERE trade_date = ? AND stock_code IN (SELECT code FROM stocks ORDER BY code LIMIT ?)`, today, last, half).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := s.latestDataDate(ctx); err != nil || got != last {
		t.Fatalf("只到了一半（%d / %d）时截止日应仍是 %s，实际 %q（%v）", half, n, last, got, err)
	}
	// 全部到齐：截止日是今天
	if err := s.DB.Exec(`INSERT INTO daily_bars (stock_code, trade_date, open, high, low, close, volume, amount, adj_factor, pre_close)
		SELECT stock_code, ?, open, high, low, close, volume, amount, adj_factor, pre_close FROM daily_bars
		WHERE trade_date = ? ON CONFLICT DO NOTHING`, today, last).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := s.latestDataDate(ctx); err != nil || got != today {
		t.Fatalf("行情到齐后截止日应是 %s，实际 %q（%v）", today, got, err)
	}
}

// 决策日当天的行情还没同步到：定时任务不能悄无声息地什么都不做，要给出提醒。
func TestScheduledRunWarnsWhenBarsNotReady(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	var last string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&last)
	if last < "2026-12-04" {
		t.Skipf("行情只到 %s，本测试按截至 2026-12-04 的开发库写的", last)
	}
	// 最近一个"周末交易日"（周度策略的决策日），把时钟拨到那天 19:00、并抹掉那天及之后的行情
	var day string
	for d := last; day == "" && d >= dateMinusDays(last, 14); {
		if s.IsLastTradeDayOfWeek(ctx, d) {
			day = d
			break
		}
		s.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date < ?", d).Order("date DESC").Limit(1).Pluck("date", &d)
	}
	if day == "" {
		t.Skip("找不到最近的周末交易日")
	}
	dt, _ := time.ParseInLocation("2006-01-02", day, time.Local)
	s.Now = func() time.Time { return time.Date(dt.Year(), dt.Month(), dt.Day(), 19, 0, 0, 0, time.Local) }
	if err := s.DB.Where("trade_date >= ?", day).Delete(&database.DailyBar{}).Error; err != nil {
		t.Fatal(err)
	}
	var prev string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&prev)

	var before int64
	s.DB.Model(&database.StrategyRun{}).Count(&before)
	res, err := s.RunDueStrategies(ctx)
	if err != nil || len(res) != 1 || !strings.Contains(res[0].Skipped, "行情还没同步到今天") || res[0].DataDate != prev {
		t.Fatalf("决策日行情没到时应返回一条提醒（截止日 %s）: %+v %v", prev, res, err)
	}
	var after int64
	s.DB.Model(&database.StrategyRun{}).Count(&after)
	if after != before {
		t.Fatalf("行情没到时不应写运行记录: %d → %d", before, after)
	}
}
