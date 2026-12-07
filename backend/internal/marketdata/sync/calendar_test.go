package sync

import (
	"context"
	"testing"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// basicsFake 的交易日历：按 calendar 返回。
func (f *basicsFake) TradeCalendar(context.Context, string, string) ([]adapter.CalendarDay, error) {
	return f.calendar, nil
}

// 交易日历向后延伸：只新增日历里没有的日期，不改写已有的；没配 token（数据源不支持）时静默返回；
// 延伸到位后不再调用。日历里没有某一天时 IsTradeDay 按工作日算。
func TestExtendTradeCalendar(t *testing.T) {
	r, fake, _ := newBasicsRunner(t)
	ctx := context.Background()

	// 1) 数据源不支持（没配 TUSHARE_TOKEN）
	bare := &Runner{DB: r.DB, Src: adapter.Source(nil), Cfg: r.Cfg, Log: r.Log}
	if n, err := bare.extendTradeCalendar(ctx); n != 0 || err != nil {
		t.Fatalf("数据源不支持时应静默返回: %d %v", n, err)
	}

	// 2) 让日历停在 2026-12-04（之后是周末，下周一 12-07 开市）：之后已有的日期在事务里先清掉，结束时回滚
	r.DB.Where("date > ?", "2026-12-04").Delete(&database.TradeCalendar{})
	fake.calendar = []adapter.CalendarDay{
		{Date: "2026-12-04", Open: false}, // 已有的日期：不应被改写
		{Date: "2026-12-05", Open: false},
		{Date: "2026-12-06", Open: false},
		{Date: "2026-12-07", Open: true},
		{Date: "2026-12-08", Open: true},
	}
	n, err := r.extendTradeCalendar(ctx)
	if err != nil || n != 4 {
		t.Fatalf("应新增 4 天（12-05 ~ 12-08）: %d %v", n, err)
	}
	var d04 database.TradeCalendar
	r.DB.Where("date = ?", "2026-12-04").First(&d04)
	if !d04.IsOpen {
		t.Fatal("已有的日期（12-04 是交易日）不应被改写成休市")
	}
	var rows []database.TradeCalendar
	r.DB.Where("date > ?", "2026-12-04").Order("date").Find(&rows)
	if len(rows) != 4 || rows[0].IsOpen || rows[2].IsOpen != true {
		t.Fatalf("新增的日期与开休市标志不对: %+v", rows)
	}

	// 3) IsTradeDay：有记录按记录；没有记录按工作日
	if r.IsTradeDay(ctx, "2026-12-07") != true || r.IsTradeDay(ctx, "2026-12-05") != false {
		t.Fatal("日历里有记录的日期应按记录判断")
	}
	if r.IsTradeDay(ctx, "2033-06-01") != true { // 周二
		t.Fatal("日历里没有的工作日应按交易日算——否则交易日 17:00 的增量同步永远不会执行")
	}
	if r.IsTradeDay(ctx, "2033-06-04") != false { // 周六
		t.Fatal("日历里没有的周末应按休市算")
	}

	// 4) 还没延伸到明年年底：再调一次，从最后一个日期之后开始取
	fake.calendar = nil
	if n, err := r.extendTradeCalendar(ctx); n != 0 || err != nil {
		t.Fatalf("数据源没有更多日期时应返回 0: %d %v", n, err)
	}
}
