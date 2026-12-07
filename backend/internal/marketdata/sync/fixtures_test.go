package sync

import (
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"stocker/backend/pkg/database"
)

// ---- 空库上的最小数据 ----
//
// 这一组连库测试最初是照着开发库写的：读真实的交易日历、日线与股票列表，换一个空库（CI、新装的机器）就跑不起来。
// newBasicsRunner 在库里没有这些数据时补一份最小的合成数据，全部写在测试的事务里、结束时回滚；
// 开发库里已有真实数据时什么都不写，用例的行为与以前一致。
//
// 夹具的形态照着开发库来：
//   - 交易日历从 fixtureCalBeg 到 fixtureCalEnd，工作日开市、周末休市，比行情更靠后——配了 token 后「同步指数」
//     会把日历延伸到明年年底，好几个用例靠这一点验证"最新交易日不越过行情、不取未来的日期"；
//   - 一只股票在每个开市日有一根日线，到 fixtureBarsEnd（周五）为止：历史补数以最早的日线为下限，
//     有几个用例拿行情到的最后一天当作"今天"的参照；
//   - fixtureStocks 只股票：财务指标同步挨个股票调用数据源，连续失败够 20 只才会熔断。
const (
	fixtureCalBeg  = "2026-01-05" // 周一
	fixtureCalEnd  = "2027-06-30"
	fixtureBarsBeg = "2026-05-04" // 周一
	fixtureBarsEnd = "2026-12-04" // 周五
	fixtureStocks  = 30
	fixtureCode    = "600000"
)

// openWeekdays beg 到 end 之间的工作日（含两端），升序。
func openWeekdays(beg, end string) []string {
	t, err := time.ParseInLocation("2006-01-02", beg, time.Local)
	if err != nil {
		panic(err)
	}
	stop, err := time.ParseInLocation("2006-01-02", end, time.Local)
	if err != nil {
		panic(err)
	}
	var out []string
	for !t.After(stop) {
		if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday {
			out = append(out, t.Format("2006-01-02"))
		}
		t = t.AddDate(0, 0, 1)
	}
	return out
}

// seedIfEmpty 库里没有交易日历 / 日线 / 股票时补上夹具（三样各自判断）。
func seedIfEmpty(t *testing.T, db *gorm.DB) {
	t.Helper()
	var n int64
	db.Model(&database.TradeCalendar{}).Count(&n)
	if n == 0 {
		cal := make([]database.TradeCalendar, 0, 400)
		for _, d := range openWeekdays(fixtureCalBeg, fixtureCalEnd) {
			cal = append(cal, database.TradeCalendar{Date: d, IsOpen: true})
		}
		if err := db.CreateInBatches(cal, 500).Error; err != nil {
			t.Fatal(err)
		}
	}
	db.Model(&database.DailyBar{}).Count(&n)
	if n == 0 {
		bars := make([]database.DailyBar, 0, 200)
		for _, d := range openWeekdays(fixtureBarsBeg, fixtureBarsEnd) {
			bars = append(bars, database.DailyBar{StockCode: fixtureCode, TradeDate: d, Open: 10, High: 10, Low: 10, Close: 10, Volume: 1e6, Amount: 1e7, AdjFactor: 1, PreClose: 10})
		}
		if err := db.CreateInBatches(bars, 500).Error; err != nil {
			t.Fatal(err)
		}
	}
	db.Model(&database.Stock{}).Count(&n)
	if n == 0 {
		stocks := make([]database.Stock, 0, fixtureStocks)
		for i := 0; i < fixtureStocks; i++ {
			code := fmt.Sprintf("%06d", 600000+i)
			stocks = append(stocks, database.Stock{Code: code, Name: "夹具股票" + code, Exchange: "SH", ListDate: "2000-01-01"})
		}
		if err := db.CreateInBatches(stocks, 500).Error; err != nil {
			t.Fatal(err)
		}
	}
}
