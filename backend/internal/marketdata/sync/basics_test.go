package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

// 复权因子链式推导：adj(t) = adj(prev) × close(prev) / pre_close(t)。
func TestNextAdj(t *testing.T) {
	// 没有前值：首个入库交易日锚定为 1
	if adj, ok := nextAdj(adjState{}, false, 10); !ok || adj != 1 {
		t.Fatalf("首日应锚定为 1: %v %v", adj, ok)
	}
	// 无除权：昨收 = 前收盘，因子不变
	if adj, ok := nextAdj(adjState{Close: 10, Adj: 1.5}, true, 10); !ok || adj != 1.5 {
		t.Fatalf("无除权时因子不变: %v", adj)
	}
	// 10 送 10：昨收折半 5，因子翻倍——前复权收益 = 5×3 / (10×1.5) = 1，价格缺口被补平
	adj, ok := nextAdj(adjState{Close: 10, Adj: 1.5}, true, 5)
	if !ok || adj != 3 {
		t.Fatalf("送股后因子应翻倍: %v", adj)
	}
	if r := 5 * adj / (10 * 1.5); r != 1 {
		t.Fatalf("除权日的前复权收益应为 0，实际 %v", r)
	}
	// 每股派 1 元：昨收 9，因子 ×10/9。除权日收盘 9（相对昨收没涨没跌）→ 总收益 0（股价少 1 元、手里多 1 元现金）；
	// 收盘 9.45（相对昨收 +5%）→ 总收益 +5%。前复权价把除权缺口补平，收益只取决于 close/pre_close。
	adj, _ = nextAdj(adjState{Close: 10, Adj: 1}, true, 9)
	if r := 9 * adj / 10; math.Abs(r-1) > 1e-12 {
		t.Fatalf("除权日平盘的总收益应为 0，实际 %v", r)
	}
	if r := 9.45 * adj / 10; math.Abs(r-1.05) > 1e-12 {
		t.Fatalf("除权日相对昨收涨 5%% 时总收益应为 +5%%，实际 %v", r)
	}
	// 昨收缺失：不推导
	if _, ok := nextAdj(adjState{Close: 10, Adj: 1}, true, 0); ok {
		t.Fatal("昨收缺失时不应推导")
	}
}

// 每日指标的历史补数只取决策日（每周、每月的最后一个交易日），从新到旧。
func TestDecisionDatesDesc(t *testing.T) {
	dates := []string{ // 2026-10-09(五) 为一周末日，09-30(三) 为周末日兼月末日
		"2026-10-09", "2026-10-08", "2026-09-30", "2026-09-29", "2026-09-28",
		"2026-09-25", "2026-09-24", "2026-08-31", "2026-08-28",
	}
	got := decisionDatesDesc(dates, "2026-08-01")
	want := []string{"2026-10-09", "2026-09-30", "2026-09-25", "2026-08-31", "2026-08-28"}
	if len(got) != len(want) {
		t.Fatalf("决策日 = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("决策日 = %v，期望 %v", got, want)
		}
	}
	// beg 之前的不补：8 月的两个决策日被排除，只剩 10-09 / 09-30 / 09-25
	if got := decisionDatesDesc(dates, "2026-09-01"); len(got) != 3 {
		t.Fatalf("beg 之前的日期不补: %v", got)
	}
}

// 最新交易日的截面该不该现在取：往日的随时可取，当天的要等 Tushare 发布（17:30 之后）。
func TestBasicsDueNow(t *testing.T) {
	day := func(h, m int) time.Time { return time.Date(2026, 12, 4, h, m, 0, 0, time.Local) }
	if basicsDueNow("2026-12-04", day(17, 29)) {
		t.Fatal("当天 17:29 数据还没发布，不该取")
	}
	if !basicsDueNow("2026-12-04", day(17, 30)) {
		t.Fatal("当天 17:30 起可以取")
	}
	// 往日的（周末、收盘后第二天）随时可取
	if !basicsDueNow("2026-12-04", time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)) {
		t.Fatal("往日的截面随时可取")
	}
}

// ---- 每日指标同步的额度与进度 ----
//
// 连库用假的每日指标源回放整套流程，全部写在事务里、结束时回滚，不留数据。
// 未设置 STOCKER_TEST_DATABASE_URL（PostgreSQL 连接串）时跳过：
//
//	STOCKER_TEST_DATABASE_URL='postgres://stocker:stocker@localhost:5432/stocker?sslmode=disable' \
//	  go test -p 1 ./... -count=1
//
// 要加 -p 1：strategy 包里也有连库测试，两个包并行时会在同一张表上互等锁（事务设了 5 秒锁超时，会直接失败）。

// basicsFake 假的数据源：每日指标按「日期@offset/limit」记下每次调用，err 非空时返回限频报错，每个日期 5 行；
// ETF 的前复权收盘价按 qfq 返回（etf_test.go）。
type basicsFake struct {
	adapter.Source
	calls    []string // "日期@offset/limit"
	err      error
	qfq      map[string]float64    // ETF 前复权收盘价（etf_test.go）
	calendar []adapter.CalendarDay // 交易日历（calendar_test.go）
	empty    map[string]bool       // 对这些日期返回 0 行：数据还没发布，或接口没有这一天的数据
	finErr   error                 // 财务指标每次调用都返回这个错误（financials_test.go）
	finCalls int                   // 财务指标被调用的次数
	finLimit int                   // 最近一次财务指标调用要求的期数
}

// Financials 假的财务指标（financials_test.go）：记下调用次数与期数；finErr 非空时返回错误。
func (f *basicsFake) Financials(_ context.Context, code string, limit int) ([]adapter.FinRow, error) {
	f.finCalls++
	f.finLimit = limit
	if f.finErr != nil {
		return nil, f.finErr
	}
	return []adapter.FinRow{{ReportPeriod: "2026-09-30", AnnounceDate: "2026-10-28", EPS: 1, BPS: 8, ROE: 12}}, nil
}

func (f *basicsFake) BasicsByDate(_ context.Context, date string, offset, limit int) ([]adapter.BasicRow, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s@%d/%d", date, offset, limit))
	if f.err != nil {
		return nil, f.err
	}
	if f.empty[date] {
		return nil, nil
	}
	if offset > 0 { // 断点续取的后续页：没有更多数据
		return nil, nil
	}
	out := make([]adapter.BasicRow, 5)
	for i := range out {
		out[i] = adapter.BasicRow{Code: fmt.Sprintf("%06d", i), DVTtm: float64(i), CircMV: float64(i+1) * 1e9}
	}
	return out, nil
}

const (
	tsLimitHourly = "tushare daily_basic: 抱歉，您访问接口(daily_basic)频率超限(1次/小时)，具体频次详情：https://tushare.pro/document/1?doc_id=108。"
	tsLimitDaily  = "tushare daily_basic: 抱歉，您访问接口(daily_basic)频率超限(5次/天)，具体频次详情：https://tushare.pro/document/1?doc_id=108。"
)

// newBasicsRunner 连开发库，开事务；时钟可拨（*clock）。
func newBasicsRunner(t *testing.T) (*Runner, *basicsFake, *time.Time) {
	t.Helper()
	dsn := os.Getenv("STOCKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("设置 STOCKER_TEST_DATABASE_URL（PostgreSQL 连接串）才运行")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := database.Migrate(context.Background(), log, db); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	// 锁等待最多 5 秒：事务要等到测试函数结束才回滚，万一互相等锁，宁可快点失败也不要挂到测试超时
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	seedIfEmpty(t, tx) // 空库上补一份最小的交易日历 / 日线 / 股票，见 fixtures_test.go
	fake := &basicsFake{}
	clock := time.Now()
	r := &Runner{DB: tx, Src: fake, Cfg: config.LoadMarketData(), Log: log, nowFn: func() time.Time { return clock }}
	return r, fake, &clock
}

// runBasics 跑一次同步并取出它的运行明细（要求成功）。
func runBasics(t *testing.T, r *Runner, maxDates int, beg string) map[string]any {
	t.Helper()
	if err := r.SyncBasics(context.Background(), maxDates, beg); err != nil {
		t.Fatalf("SyncBasics(%d, %q): %v", maxDates, beg, err)
	}
	var run database.SyncRun
	if err := r.DB.Order("id DESC").First(&run).Error; err != nil {
		t.Fatal(err)
	}
	if run.Status != "success" {
		t.Fatalf("运行状态 %s: %s", run.Status, run.Detail)
	}
	var d map[string]any
	if err := json.Unmarshal(run.Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func num(t *testing.T, d map[string]any, k string) float64 {
	t.Helper()
	v, ok := d[k].(float64)
	if !ok {
		t.Fatalf("明细里没有数字字段 %s: %v", k, d)
	}
	return v
}

func has(t *testing.T, d map[string]any, sub string) {
	t.Helper()
	if msg, _ := d["message"].(string); !strings.Contains(msg, sub) {
		t.Fatalf("说明应包含 %q，实际 %q（完整明细 %v）", sub, msg, d)
	}
}

// 清掉最近 backCount 个交易日之内的截面、进度，以及全部账目与退避（都在事务里）。
// 返回交易日（从新到旧），下标 [0, backCount) 即测试用的日期范围。
func clearBasics(t *testing.T, r *Runner, backCount int) []string {
	t.Helper()
	var all []string
	if err := r.DB.Model(&database.TradeCalendar{}).
		Where("is_open = true").Order("date DESC").Pluck("date", &all).Error; err != nil || len(all) < backCount {
		t.Fatalf("交易日历不可用（先同步指数）: %v n=%d", err, len(all))
	}
	for _, m := range []any{&database.StockBasic{}, &database.StockBasicDay{}} {
		if err := r.DB.Where("trade_date >= ?", all[backCount-1]).Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []any{&database.ApiCall{}, &database.ApiBackoff{}} {
		if err := r.DB.Where("api_name = ?", database.BasicsAPI).Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// 页面按钮走 RunAsync 触发：只留一条运行记录并带明细（以前外层一条、内层又一条，页面上每点一次出现两行）；
// 内层是另一种任务时（同步指数里顺带刷新 ETF）仍另建一行。
func TestRunAsyncSingleRecord(t *testing.T) {
	r, _, _ := newBasicsRunner(t)
	all := clearBasics(t, r, 30)
	lt, _ := time.ParseInLocation("2006-01-02", all[0], time.Local)
	r.nowFn = func() time.Time { // 往日的截面随时可取
		return time.Date(lt.Year(), lt.Month(), lt.Day()+2, 10, 0, 0, 0, time.Local)
	}
	// run 等任务真正结束再查库：测试的事务只有一条连接，不能一边轮询一边让后台任务写
	run := func(kind string, fn func(ctx context.Context) (any, error)) int64 {
		t.Helper()
		done := make(chan struct{})
		id, err := r.RunAsync(kind, func(ctx context.Context) (any, error) {
			defer close(done)
			return fn(ctx)
		})
		if err != nil {
			t.Fatal(err)
		}
		<-done
		time.Sleep(100 * time.Millisecond) // 外层 RunAsync 给自己的记录收尾
		return id
	}

	id := run("basics", func(ctx context.Context) (any, error) { return nil, r.SyncBasics(ctx, 0, "") })
	var runs []database.SyncRun
	r.DB.Where("id >= ?", id).Order("id").Find(&runs)
	if len(runs) != 1 || runs[0].ID != id || runs[0].Status != "success" || !strings.Contains(string(runs[0].Detail), "已入库") {
		t.Fatalf("应只有一条带明细的运行记录: %+v", runs)
	}

	id2 := run("indexes", func(ctx context.Context) (any, error) {
		return nil, r.run(ctx, "etf_bars", func(ctx context.Context) (any, error) {
			return map[string]any{"etfs": 1, "rows": 5}, nil
		})
	})
	runs = nil
	r.DB.Where("id >= ?", id2).Order("id").Find(&runs)
	if len(runs) != 2 || runs[0].ID != id2 || runs[0].Kind != "indexes" || runs[1].Kind != "etf_bars" ||
		strings.Contains(string(runs[0].Detail), "rows") || !strings.Contains(string(runs[1].Detail), `"rows": 5`) {
		t.Fatalf("内层另一种任务应另建一行: %+v", runs)
	}
}

// Tushare 对每日指标限 1 次/小时、5 次/天：同步任务按账目放行，额度不够就停下并说明下次可调用时间，
// 被接口限频时退避且不重试，没取完的日期从断点续取，最后把决策日补齐。
func TestSyncBasicsLedger(t *testing.T) {
	r, fake, clock := newBasicsRunner(t)
	all := clearBasics(t, r, 61)
	latest, beg := all[0], all[60] // 约十二周：决策日足够走完整个流程
	want := database.DecisionDates(all, beg)
	if len(want) < 12 || want[0] != latest {
		t.Fatalf("决策日 %v（最新交易日 %s）", want, latest)
	}
	lt, _ := time.ParseInLocation("2006-01-02", latest, time.Local)
	at := func(days, hour int) time.Time {
		return time.Date(lt.Year(), lt.Month(), lt.Day()+days, hour, 0, 0, 0, time.Local)
	}
	advance := func(d time.Duration) { *clock = clock.Add(d) }

	// 当天数据还没发布（最新交易日就是"今天"、未到 17:30）：不白花额度
	*clock = at(0, 10)
	d := runBasics(t, r, 0, "")
	if len(fake.calls) != 0 {
		t.Fatalf("数据未发布时不应调用: %v", fake.calls)
	}
	has(t, d, "17:00 后才发布")
	// 同一时刻补历史：最新截面不在待补列表里，照常补最靠后的缺决策日
	d = runBasics(t, r, 1, beg)
	if num(t, d, "dates_done") != 1 || len(fake.calls) != 1 || fake.calls[0] != want[1]+"@0/6000" {
		t.Fatalf("应只补 %s: %v %v", want[1], d, fake.calls)
	}

	// 两天后：最新截面该取了——一次调用取完一天（offset 0 / limit 6000）
	*clock = at(2, 10)
	d = runBasics(t, r, 0, "")
	if d["date"] != latest || num(t, d, "rows") != 5 || len(fake.calls) != 2 || fake.calls[1] != latest+"@0/6000" {
		t.Fatalf("最新截面: %v %v", d, fake.calls)
	}
	has(t, d, "已入库")
	var n int64
	r.DB.Model(&database.StockBasic{}).Where("trade_date = ?", latest).Count(&n)
	day, _ := r.basicsDay(context.Background(), latest)
	if n != 5 || day == nil || !day.Complete || day.Rows != 5 {
		t.Fatalf("应入库 5 行且标记为已完整: n=%d day=%+v", n, day)
	}
	// 再点一次：已有截面，不再调用
	d = runBasics(t, r, 0, "")
	has(t, d, "已存在")
	if len(fake.calls) != 2 {
		t.Fatalf("已有截面时不应调用: %v", fake.calls)
	}

	// 立刻补历史：被"每小时 1 次"的间隔挡住，不调用，并给出下次可调用时间
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 0 || len(fake.calls) != 2 || d["next_call_at"] != "今天 11:01" {
		t.Fatalf("应被间隔挡住: %v %v", d, fake.calls)
	}
	if num(t, d, "have") != 2 { // 最新交易日 + 步骤 0 补的那个决策日
		t.Fatalf("此时应有 2 个决策日有截面: %v", d)
	}
	has(t, d, "距上次调用（10:00）不足 1 小时 1 分钟")
	// 过了间隔：每次只补得动一个决策日，补完又被间隔挡住
	advance(62 * time.Minute)
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 1 || num(t, d, "rows") != 5 || len(fake.calls) != 3 || fake.calls[2] != want[2]+"@0/6000" {
		t.Fatalf("应补 %s: %v %v", want[2], d, fake.calls)
	}
	if num(t, d, "candidates") != float64(len(want)) || num(t, d, "have") != 3 {
		t.Fatalf("进度应为 3/%d: %v", len(want), d)
	}
	for i := 3; i <= 5; i++ { // 再补三个，凑满 24 小时内的 5 次
		advance(62 * time.Minute)
		d = runBasics(t, r, 3, beg)
		if num(t, d, "dates_done") != 1 || fake.calls[len(fake.calls)-1] != want[i]+"@0/6000" {
			t.Fatalf("第 %d 次应补 %s: %v %v", i, want[i], d, fake.calls)
		}
	}
	// 窗口内已有 5 次（两天后 10:00 的最新截面 + 4 个决策日；更早的那次已出窗口）：被"每天 5 次"挡住
	advance(62 * time.Minute)
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 0 || len(fake.calls) != 6 {
		t.Fatalf("每天 5 次用完后不应调用: %v %v", d, fake.calls)
	}
	has(t, d, "最近 24 小时已调用 5 次，达到每天 5 次的上限")

	// 窗口内最早的那次调用（两天后 10:00 的最新截面）满 24 小时：额度让出一次
	*clock = at(2, 10).Add(25 * time.Hour)
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 1 || len(fake.calls) != 7 {
		t.Fatalf("额度让出后应能再补一个: %v %v", d, fake.calls)
	}

	// 接口限频：被拒的调用同样记账，不重试，退避期限内定时任务也不再调用
	advance(25 * time.Hour) // 账目清空
	fake.err = errors.New(tsLimitHourly)
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 0 || len(fake.calls) != 8 {
		t.Fatalf("被限频的调用不应计入补数: %v %v", d, fake.calls)
	}
	has(t, d, "Tushare 限频：每小时 1 次")
	d = runBasics(t, r, 3, beg)
	if len(fake.calls) != 8 {
		t.Fatalf("退避期限内不应再调用: %v", fake.calls)
	}
	has(t, d, "Tushare 限频：每小时 1 次")
	if err := r.SyncBasicsDrip(context.Background()); err != nil || len(fake.calls) != 8 {
		t.Fatalf("滴灌任务在退避期限内应静默返回: %v %v", err, fake.calls)
	}

	// "每天 N 次"而本机账目解释不了：24 小时内不再调用
	advance(25 * time.Hour)
	fake.err = errors.New(tsLimitDaily)
	d = runBasics(t, r, 3, beg)
	if len(fake.calls) != 9 {
		t.Fatalf("应发起一次调用: %v", fake.calls)
	}
	has(t, d, "本机只记到 1 次调用")
	advance(23 * time.Hour)
	fake.err = nil
	d = runBasics(t, r, 3, beg)
	if len(fake.calls) != 9 || num(t, d, "dates_done") != 0 {
		t.Fatalf("24 小时退避期内不应调用: %v %v", d, fake.calls)
	}
	has(t, d, "本机只记到 1 次调用")
	advance(2 * time.Hour)
	d = runBasics(t, r, 3, beg)
	if num(t, d, "dates_done") != 1 || len(fake.calls) != 10 {
		t.Fatalf("退避期过后应恢复: %v %v", d, fake.calls)
	}

	// 上次没取完的日期（行数超过单次上限）：从断点接着取——挑一个还缺的决策日，伪造成"取了 6000 行还没完"
	plan, err := r.basicsPlan(context.Background(), "")
	if err != nil || len(plan.dates) == 0 {
		t.Fatalf("还应有用不完的决策日: %v %v", plan, err)
	}
	next := plan.dates[0]
	if err := r.DB.Create(&database.StockBasicDay{TradeDate: next, Rows: basicsPage, Complete: false, FetchedAt: *clock}).Error; err != nil {
		t.Fatal(err)
	}
	advance(62 * time.Minute)
	runBasics(t, r, 1, beg)
	if fake.calls[len(fake.calls)-1] != next+"@6000/6000" {
		t.Fatalf("应从断点续取 %s: %v", next, fake.calls)
	}
	if day, _ := r.basicsDay(context.Background(), next); day == nil || !day.Complete {
		t.Fatalf("续取后应标记为已完整: %+v", day)
	}

	// 滴灌任务每次一个，最终把决策日补齐；补齐后再触发不再调用。
	// 滴灌默认补库里最早日线以来的全部决策日：把测试范围之外的先标成已完成，只留下这十二周
	var older []database.StockBasicDay
	for _, d := range database.DecisionDates(all, "") {
		if d < beg {
			older = append(older, database.StockBasicDay{TradeDate: d, Rows: 5, Complete: true, FetchedAt: *clock})
		}
	}
	// 真实的截面在逐日入库，其中有些日期已经有进度记录：已有的跳过（OnConflict DoNothing），别撞主键
	if err := r.DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "trade_date"}}, DoNothing: true}).
		CreateInBatches(older, 500).Error; err != nil {
		t.Fatal(err)
	}
	// 每天只有 5 次额度，按 62 分钟一步走完约十二周的决策日要两三百步
	maxSteps := 12*len(want) + 200
	for i := 0; i < maxSteps; i++ {
		advance(62 * time.Minute)
		if err := r.SyncBasicsDrip(context.Background()); err != nil {
			t.Fatal(err)
		}
		var run database.SyncRun
		r.DB.Order("id DESC").First(&run)
		if run.Kind != "basics" || run.Status != "success" {
			t.Fatalf("滴灌运行记录: %+v", run)
		}
		if strings.Contains(string(run.Detail), "全部补齐") {
			break
		}
		if i == maxSteps-1 {
			t.Fatalf("滴灌没能补齐决策日: %s", run.Detail)
		}
	}
	before := len(fake.calls)
	if err := r.SyncBasicsDrip(context.Background()); err != nil {
		t.Fatal(err)
	}
	var run database.SyncRun
	r.DB.Order("id DESC").First(&run)
	if strings.Contains(string(run.Detail), "全部补齐") == false || len(fake.calls) != before {
		t.Fatalf("补齐后滴灌应静默返回: %s %v", run.Detail, fake.calls[before:])
	}
}

// 最新截面还没就绪时，补历史要为它保留 1 次额度：账目里已有 4 次就不补了，3 次才补。
// 两种情形各开一个事务，所以要写成子测试——事务到测试函数结束才回滚，同一个函数里再开一个会等前一个的锁。
func TestSyncBasicsReservesForLatest(t *testing.T) {
	for _, seeded := range []int{4, 3} {
		t.Run(fmt.Sprintf("已调用%d次", seeded), func(t *testing.T) {
			r, fake, clock := newBasicsRunner(t)
			all := clearBasics(t, r, 61)
			want := database.DecisionDates(all, all[60])
			lt, _ := time.ParseInLocation("2006-01-02", all[0], time.Local)
			*clock = time.Date(lt.Year(), lt.Month(), lt.Day(), 10, 0, 0, 0, time.Local) // 当天 10:00：最新截面还没发布
			for i := 0; i < seeded; i++ {
				if err := r.DB.Create(&database.ApiCall{ApiName: database.BasicsAPI, CalledAt: clock.Add(time.Duration(i-6) * time.Hour)}).Error; err != nil {
					t.Fatal(err)
				}
			}
			d := runBasics(t, r, 1, all[60])
			if seeded == 4 {
				if len(fake.calls) != 0 || num(t, d, "dates_done") != 0 {
					t.Fatalf("剩 1 次额度时要留给最新截面: %v %v", d, fake.calls)
				}
				has(t, d, "（另为最新截面保留 1 次）")
			} else if len(fake.calls) != 1 || fake.calls[0] != want[1]+"@0/6000" || num(t, d, "dates_done") != 1 {
				t.Fatalf("剩 2 次额度时应补一个: %v %v", d, fake.calls)
			}
		})
	}
}

// dateMinusDaysForTest date 往前 days 个自然日。
func dateMinusDaysForTest(date string, days int) string {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, -days).Format("2006-01-02")
}

// realBarsLast 库里最新一根日线的日期：行情真正到了哪一天。每日指标的测试以它为"今天"的参照，
// 而不是日历的最后一天——日历可能已经延伸到明年年底。
func realBarsLast(t *testing.T, r *Runner) string {
	t.Helper()
	var last string
	if err := r.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&last).Error; err != nil || last == "" {
		t.Fatalf("日线行情不可用（先回填日线）: %v", err)
	}
	return last
}

// nextSundayOf date 之后的第一个周日（不含当天）：从 date 到那天之间没有交易日。
func nextSundayOf(date string) time.Time {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		return t
	}
	return t.AddDate(0, 0, 7-int(t.Weekday()))
}

// 交易日历延伸到明年年底之后（配了 token 后「同步指数」会向后延伸），"最新交易日"仍是今天及以前的最后一天：
// 计划、补数、进度都不能碰未来的日期。2026-12-06 23:20 的滴灌就取了日历的最后一天 2027-12-31，
// 接口返回 0 行、那天还被标成"已完成"，当天仅有的一次额度就这么用掉了，12-04 的截面没取到。
func TestBasicsPlanIgnoresFutureCalendar(t *testing.T) {
	r, fake, clock := newBasicsRunner(t)
	last := realBarsLast(t, r)
	// 真实的截面在逐日入库（滴灌），clearBasics 只清日历最末（未来）的日期：这里要把最近的真实截面也清掉
	clearBasicsSince(t, r, dateMinusDaysForTest(last, 20))
	*clock = nextSundayOf(last).Add(10 * time.Hour) // 行情之后的那个周日 10:00：latest 的截面早该有了
	// 先把行情之后的日历清掉（事务里，结束时回滚）：本用例的前提是"行情已经到了本周最后一个交易日"，
	// 而日历里本周剩下的开市日（行情停在周中时就有）会让"今天及以前的最后一个开市日"越过行情——
	// 用例不能只在行情停在周五的日子才通过。清掉之后，未来的日期只剩下面故意加的那一天。
	if err := r.DB.Where("date > ?", last).Delete(&database.TradeCalendar{}).Error; err != nil {
		t.Fatal(err)
	}
	// 事务里把日历再往后加一天（库里的日历已经延伸过也不冲突）
	if err := r.DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "date"}}, DoNothing: true}).
		Create(&database.TradeCalendar{Date: "2099-07-15", IsOpen: true}).Error; err != nil {
		t.Fatal(err)
	}

	plan, err := r.basicsPlan(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if plan.latest != last || !plan.latestDue {
		t.Fatalf("最新交易日应是行情到的最后一天 %s（已到发布时间），实际 %q（latestDue=%v）", last, plan.latest, plan.latestDue)
	}
	today := clock.Format("2006-01-02")
	for _, d := range plan.all {
		if d > today {
			t.Fatalf("计划里不应出现今天（%s）之后的交易日 %s", today, d)
		}
	}
	for _, d := range plan.dates {
		if d > today || d == plan.latest {
			t.Fatalf("待补的决策日里不应有未来的日期或最新交易日: %s", d)
		}
	}

	// 「每日指标」按钮（只保证最新截面）：一次调用取的是最新交易日的截面，不是未来的某一天
	d := runBasics(t, r, 0, "")
	if d["date"] != last || d["rows"] != float64(5) || len(fake.calls) != 1 || fake.calls[0] != last+"@0/6000" {
		t.Fatalf("应只取 %s 的截面: %v %v", last, d, fake.calls)
	}
	has(t, d, "已入库")

	// 兜底：真有人拿着未来的日期来取，直接报错，不花额度
	var before int64
	r.DB.Model(&database.ApiCall{}).Count(&before)
	if _, err := r.fetchBasics(context.Background(), fake, "2099-07-15", 0); err == nil || !strings.Contains(err.Error(), "今天之后") {
		t.Fatalf("未来的日期应报错且不调用: %v %v", err, fake.calls)
	}
	var after int64
	r.DB.Model(&database.ApiCall{}).Count(&after)
	if after != before || len(fake.calls) != 1 {
		t.Fatalf("报错不应记账、不应调用: 账目 %d → %d，调用 %v", before, after, fake.calls)
	}

	// 进度：最新截面是行情到的最后一天；决策日总数按今天及以前的交易日算（未来的一年多不算）
	prog, err := database.LoadBasicsProgress(context.Background(), r.DB, "", *clock)
	if err != nil {
		t.Fatal(err)
	}
	if prog.Latest != last || prog.Snapshots != 1 {
		t.Fatalf("进度应为最新截面 %s、1 个截面: %+v", last, prog)
	}
	var open []string // 最早的日线以来、今天及以前的交易日（升序）——进度的决策日下限就是最早的日线
	var first string
	r.DB.Model(&database.DailyBar{}).Select("COALESCE(MIN(trade_date), '')").Scan(&first)
	r.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date >= ? AND date <= ?", first, today).
		Order("date ASC").Pluck("date", &open)
	if n := countDecisionDates(open); prog.Candidates != n || n == 0 {
		t.Fatalf("决策日总数应为 %d（今天及以前），实际 %d", n, prog.Candidates)
	}
}

// countDecisionDates 独立数一遍决策日（每周、每月的最后一个交易日，从升序的交易日里数）：
// 不用被测的 database.DecisionDates，免得两边一起数错。
func countDecisionDates(open []string) int {
	seen := map[string]bool{} // 按日期去重：月末恰逢周末的那天只算一个决策日
	for i, d := range open {
		t, _ := time.ParseInLocation("2006-01-02", d, time.Local)
		weekEnds, monthEnds := i == len(open)-1, i == len(open)-1 // 最新的一天：本周、本月到目前为止的最后一天
		if i+1 < len(open) {
			n, _ := time.ParseInLocation("2006-01-02", open[i+1], time.Local)
			y, w, ny, nw := 0, 0, 0, 0
			y, w = t.ISOWeek()
			ny, nw = n.ISOWeek()
			weekEnds, monthEnds = ny != y || nw != w, n.Year() != t.Year() || n.Month() != t.Month()
		}
		if weekEnds || monthEnds {
			seen[d] = true
		}
	}
	return len(seen)
}

// clearBasicsSince 清掉某个日期以来的截面、进度与全部账目、退避（都在事务里），返回"今天"的时钟设置用不了时跳过。
func clearBasicsSince(t *testing.T, r *Runner, beg string) {
	t.Helper()
	for _, m := range []any{&database.StockBasic{}, &database.StockBasicDay{}} {
		if err := r.DB.Where("trade_date >= ?", beg).Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []any{&database.ApiCall{}, &database.ApiBackoff{}} {
		if err := r.DB.Where("api_name = ?", database.BasicsAPI).Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// 接口对最近几天的截面返回 0 行（数据还没发布）：不能把这一天标成"已完成"——以前标了之后就再也不重试，
// 当天晚些才发布的话，这一天的截面就永远缺着，页面上却写着"之后会自动重试"。
// 更早的历史日期返回 0 行则是接口没有这一天的数据：记成"已完整、0 行"，补数继续往更早的日期走。
func TestBasicsEmptyResponse(t *testing.T) {
	r, fake, clock := newBasicsRunner(t)
	last := realBarsLast(t, r)
	lt, _ := time.ParseInLocation("2006-01-02", last, time.Local)
	at := func(days, hour, minute int) time.Time {
		return time.Date(lt.Year(), lt.Month(), lt.Day()+days, hour, minute, 0, 0, time.Local)
	}
	clearBasicsSince(t, r, lt.AddDate(0, 0, -120).Format("2006-01-02"))
	fake.empty = map[string]bool{last: true}

	// 最新交易日 18:00：接口返回 0 行——不记进度，说明里写明会重试
	*clock = at(0, 18, 0)
	d := runBasics(t, r, 0, "")
	has(t, d, "之后会自动重试")
	if day, _ := r.basicsDay(context.Background(), last); day != nil {
		t.Fatalf("接口返回 0 行时不应把这一天标成已完成: %+v", day)
	}
	// 过了间隔、数据发布了：同一种调用（maxDates = 0）把这一天的截面取回来
	fake.empty = nil
	*clock = at(0, 19, 2)
	d = runBasics(t, r, 0, "")
	if d["rows"] != float64(5) || len(fake.calls) != 2 {
		t.Fatalf("数据发布后应能取到: %v %v", d, fake.calls)
	}
	day, _ := r.basicsDay(context.Background(), last)
	if day == nil || !day.Complete || day.Rows != 5 {
		t.Fatalf("取到之后应标记为已完整: %+v", day)
	}

	// 历史决策日（一周多以前）返回 0 行：记成"已完整、0 行"，下一次补数继续往更早的日期走
	var open []string
	r.DB.Model(&database.TradeCalendar{}).Where("is_open = true AND date <= ?", last).Order("date DESC").Pluck("date", &open)
	cutoff := lt.AddDate(0, 0, -9).Format("2006-01-02")
	var want []string // 比一周更早的决策日里最新的两个，从新到旧
	for _, x := range database.DecisionDates(open, "") {
		if x <= cutoff {
			want = append(want, x)
		}
		if len(want) == 2 {
			break
		}
	}
	if len(want) < 2 {
		t.Skipf("一周以前没有足够的决策日: %v", want)
	}
	done := make([]database.StockBasicDay, 0, len(open)) // 更新的决策日都标成已有截面，只剩这两个
	for _, x := range database.DecisionDates(open, "") {
		if x > want[1] && x != last && x != want[0] {
			done = append(done, database.StockBasicDay{TradeDate: x, Rows: 5, Complete: true, FetchedAt: *clock})
		}
	}
	if err := r.DB.CreateInBatches(done, 500).Error; err != nil {
		t.Fatal(err)
	}
	beg := want[1]
	fake.empty = map[string]bool{want[0]: true}
	*clock = at(0, 20, 3)
	d = runBasics(t, r, 1, beg)
	if len(fake.calls) != 3 || fake.calls[2] != want[0]+"@0/6000" || d["rows"] != float64(0) {
		t.Fatalf("应去取 %s 并得到 0 行: %v %v", want[0], d, fake.calls)
	}
	has(t, d, "Tushare 没有 "+want[0]+" 的每日指标数据")
	if day, _ := r.basicsDay(context.Background(), want[0]); day == nil || !day.Complete || day.Rows != 0 {
		t.Fatalf("历史日期没有数据应记成已完整、0 行（否则每次滴灌都在它上面打转）: %+v", day)
	}
	*clock = at(0, 21, 4)
	d = runBasics(t, r, 1, beg)
	if len(fake.calls) != 4 || fake.calls[3] != want[1]+"@0/6000" {
		t.Fatalf("下一次应继续补更早的 %s: %v %v", want[1], d, fake.calls)
	}
	// 进度里"已有截面"只数有行的：want[0] 那个 0 行的不算
	prog, err := database.LoadBasicsProgress(context.Background(), r.DB, beg, *clock)
	if err != nil || prog.Snapshots != 2+len(done) {
		t.Fatalf("应有 %d 个有数据的截面（0 行的不算）: %+v %v", 2+len(done), prog, err)
	}
}
