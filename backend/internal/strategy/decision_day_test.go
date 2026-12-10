package strategy

import (
	"context"
	"testing"
	"time"

	"stocker/backend/pkg/database"
)

// putCal 往（事务里的）交易日历写入一段日期：open 里的开市，其余休市。
func putCal(t *testing.T, s *Server, from, to string, open map[string]bool) {
	t.Helper()
	d0, _ := time.ParseInLocation("2006-01-02", from, time.Local)
	d1, _ := time.ParseInLocation("2006-01-02", to, time.Local)
	var rows []database.TradeCalendar
	for d := d0; !d.After(d1); d = d.AddDate(0, 0, 1) {
		ds := d.Format("2006-01-02")
		rows = append(rows, database.TradeCalendar{Date: ds, IsOpen: open[ds]})
	}
	if err := s.DB.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
}

// weekdays between from and to (inclusive) → set
func weekdays(from, to string) map[string]bool {
	out := map[string]bool{}
	d0, _ := time.ParseInLocation("2006-01-02", from, time.Local)
	d1, _ := time.ParseInLocation("2006-01-02", to, time.Local)
	for d := d0; !d.After(d1); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd >= time.Monday && wd <= time.Friday {
			out[d.Format("2006-01-02")] = true
		}
	}
	return out
}

// "是不是本周 / 本月最后一个交易日"：日历延伸到未来时按休市安排判断；日历停在当天时，
// 只有"后面只剩周末"才能确定（没配 token 同步不到未来的安排）。
// 用 2033 年 1 月的合成日历测（真实日历到不了那么远）：1 月 3 日是周一，31 日也是周一。
func TestLastTradeDayChecks(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	check := func(date string, wantWeek, wantMonth bool, why string) {
		t.Helper()
		if gotW, gotM := s.IsLastTradeDayOfWeek(ctx, date), s.IsLastTradeDayOfMonth(ctx, date); gotW != wantWeek || gotM != wantMonth {
			t.Fatalf("%s（%s）：周末=%v 月末=%v，期望 周=%v 月=%v", date, why, gotW, gotM, wantWeek, wantMonth)
		}
	}

	// 1) 日历停在周五 1-07：本周只剩周末 → 是本周最后一个交易日；1 月后面还有工作日 → 不是月末
	open := weekdays("2033-01-01", "2033-01-07")
	putCal(t, s, "2033-01-01", "2033-01-07", open)
	check("2033-01-07", true, false, "日历停在周五")
	check("2033-01-14", true, false, "整周日历尚未覆盖，按工作日推断周五")
	check("2033-01-10", false, false, "整周日历尚未覆盖，不能把周一当作周末")

	// 2) 日历停在周三 1-05：周四、周五是否休市无从得知 → 都不能算最后一个交易日
	check("2033-01-05", false, false, "日历停在周三")

	// 3) 向后延伸：1-13（周四）、1-14（周五）休市，其余工作日开市，到 2 月 3 日
	open = weekdays("2033-01-08", "2033-02-03")
	delete(open, "2033-01-13")
	delete(open, "2033-01-14")
	putCal(t, s, "2033-01-08", "2033-02-03", open)
	check("2033-01-14", false, false, "日历明确周五休市")
	check("2033-01-12", true, false, "周三，之后周四周五休市：是本周最后一天，但不是月末")
	check("2033-01-07", true, false, "周五：本周最后一天")
	check("2033-01-05", false, false, "周三，周四周五开市")
	check("2033-01-31", false, true, "周一是本月最后一天，但 2 月 1~3 日还开市，不是本周最后一天")
	check("2033-02-03", false, false, "周四，日历到此为止：周五是否休市无从得知，只能按不是处理")
	check("2033-01-28", true, false, "周五：是本周最后一天，但下周一 31 日还开市，不是月末")
	check("2033-01-03", false, false, "周一")
}

// 用开发库里的真实日历核对几个节假日前后的决策日（日历向后延伸到 2027 年之后才会运行，否则跳过）：
// 判断逻辑的正确性靠上面的合成日历测试，这里确认真实数据下结论符合常识。
func TestLastTradeDayOnRealCalendar(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	var maxDate string
	s.DB.Model(&database.TradeCalendar{}).Select("COALESCE(MAX(date), '')").Scan(&maxDate)
	if maxDate < "2027-01-10" {
		t.Skipf("交易日历只到 %s（还没向后延伸——配了 TUSHARE_TOKEN 后执行一次「同步指数」）", maxDate)
	}
	cases := []struct {
		date                string
		wantWeek, wantMonth bool
		why                 string
	}{
		{"2026-09-30", true, true, "国庆节前最后一个交易日（周三）"},
		{"2026-09-29", false, false, "第二天还开市"},
		{"2026-10-09", true, false, "周五"},
		{"2026-10-30", true, true, "10 月最后一个交易日（周五，31 日是周六）"},
		{"2026-11-30", false, true, "11 月最后一个交易日是周一，12 月 1~4 日还开市"},
		{"2026-12-04", true, false, "周五，12 月还开市"},
		{"2026-12-31", true, true, "年末：元旦 1~3 日休市"},
	}
	for _, c := range cases {
		var open int64
		s.DB.Model(&database.TradeCalendar{}).Where("date = ? AND is_open", c.date).Count(&open)
		if open != 1 {
			t.Fatalf("%s 不是交易日，测试数据有误", c.date)
		}
		if gotW, gotM := s.IsLastTradeDayOfWeek(ctx, c.date), s.IsLastTradeDayOfMonth(ctx, c.date); gotW != c.wantWeek || gotM != c.wantMonth {
			t.Errorf("%s（%s）：周末=%v 月末=%v，期望 周=%v 月=%v", c.date, c.why, gotW, gotM, c.wantWeek, c.wantMonth)
		}
	}
}
