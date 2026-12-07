package database

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"stocker/backend/pkg/quota"
)

// BasicsAPI 每日指标接口在记账里用的名字（Tushare daily_basic）。
const BasicsAPI = "daily_basic"

// BasicsGate 现在能否调用每日指标接口：先看被限频后记下的退避期限（api_backoffs），
// 再按最近 24 小时的调用（api_calls）算额度与间隔。能调用时 wait ≤ 0；不能时返回还要等多久与原因。
// market-data 的同步任务据此放行，strategy 服务据此在页面上展示"下次可调用时间"，两边同一份逻辑。
// reserve 为需要留给别的用途的次数（比如为最新交易日的截面留一次）。
func BasicsGate(ctx context.Context, db *gorm.DB, now time.Time, lim quota.Limits, reserve int) (time.Duration, string, error) {
	var bo ApiBackoff
	err := db.WithContext(ctx).Where("api_name = ?", BasicsAPI).First(&bo).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, "", err
	}
	if err == nil && bo.Until.After(now) {
		return bo.Until.Sub(now), bo.Reason, nil
	}
	calls, err := BasicsCalls(ctx, db, now)
	if err != nil {
		return 0, "", err
	}
	wait, reason := quota.NextAllowed(now, calls, lim, reserve)
	return wait, reason, nil
}

// BasicsCalls 最近 24 小时内每日指标接口每次调用的时间（升序；被拒的调用也算）。
func BasicsCalls(ctx context.Context, db *gorm.DB, now time.Time) ([]time.Time, error) {
	var ts []time.Time
	err := db.WithContext(ctx).Model(&ApiCall{}).
		Where("api_name = ? AND called_at > ?", BasicsAPI, now.Add(-quota.Window)).
		Order("called_at ASC").Pluck("called_at", &ts).Error
	return ts, err
}

// 每日指标（stock_basics）的覆盖进度。strategy 服务在页面上展示"补到哪了"用，
// market-data 的同步任务也按同一口径挑日期。

// DecisionDates 决策日（每周、每月的最后一个交易日）从新到旧，只保留 ≥ beg 的日期。
// 红利类策略按月末、其余社区策略按周末取当时的股息率 / 市值，补齐这些日期即可回测。
func DecisionDates(openDatesDesc []string, beg string) []string {
	type key struct {
		y int
		n int
	}
	out := make([]string, 0, len(openDatesDesc)/5)
	seenWeek, seenMonth := map[key]bool{}, map[key]bool{}
	for _, d := range openDatesDesc {
		if len(d) != 10 || d < beg {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02", d, time.Local)
		if err != nil {
			continue
		}
		y, w := t.ISOWeek()
		wk, mo := key{y, w}, key{t.Year(), int(t.Month())}
		if !seenWeek[wk] {
			seenWeek[wk] = true
			out = append(out, d)
			seenMonth[mo] = true
		}
		if !seenMonth[mo] {
			seenMonth[mo] = true
			out = append(out, d)
		}
	}
	return out
}

// BasicsProgress 每日指标的覆盖进度。
type BasicsProgress struct {
	Latest     string // 最新一个已有截面的交易日
	Snapshots  int    // 已有截面（行数 > 0）的日期数；接口没有数据、记成"已完整、0 行"的日期不算
	Candidates int    // 决策日总数（beg 至今天）
	Have       int    // 其中已有截面的个数
}

// LoadBasicsProgress 统计每日指标补到了哪一步；beg 为决策日下限，空 = 库里最早的日线日期。
// 只看今天及以前的交易日：交易日历可能延伸到明年年底（供周度 / 月度策略判断之后还有没有交易日），
// 把未来的日期也算进来的话，决策日总数会凭空多出几十个。
func LoadBasicsProgress(ctx context.Context, db *gorm.DB, beg string, now time.Time) (BasicsProgress, error) {
	var p BasicsProgress
	var all, done []string
	if err := db.WithContext(ctx).Model(&TradeCalendar{}).
		Where("is_open = true AND date <= ?", now.Format("2006-01-02")).Order("date DESC").Pluck("date", &all).Error; err != nil {
		return p, err
	}
	if beg == "" { // 交易日历能追溯到 1990 年，个股行情晚得多：以最早的日线为下限
		if err := db.WithContext(ctx).Model(&DailyBar{}).
			Select("COALESCE(MIN(trade_date), '')").Scan(&beg).Error; err != nil {
			return p, err
		}
	}
	if err := db.WithContext(ctx).Model(&StockBasicDay{}).
		Where("complete = true AND rows > 0").Order("trade_date DESC").Pluck("trade_date", &done).Error; err != nil {
		return p, err
	}
	if len(done) > 0 {
		p.Latest = done[0]
	}
	p.Snapshots = len(done)
	has := make(map[string]bool, len(done))
	for _, d := range done {
		has[d] = true
	}
	for _, d := range DecisionDates(all, beg) {
		p.Candidates++
		if has[d] {
			p.Have++
		}
	}
	return p, nil
}
