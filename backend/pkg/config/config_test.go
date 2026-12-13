package config

import (
	"testing"
	"time"

	"github.com/joho/godotenv"
	"github.com/robfig/cron/v3"
)

func TestEmptyTemplateValues(t *testing.T) {
	sample, err := godotenv.Read("../../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"TUSHARE_TOKEN", "CORS_ORIGINS", "GATEWAY_STATIC_DIR"} {
		if sample[k] != "" {
			t.Errorf("模板中的 %s 应为空", k)
		}
		t.Setenv(k, "# 旧版模板的行尾说明")
	}
	if LoadStrategy().BasicsEnabled || LoadMarketData().TushareToken != "" {
		t.Error("把旧版模板的注释误当成了 Tushare 凭证")
	}
	if g := LoadGateway(); g.StaticDir != "" || len(g.CORSOrigins) != 0 {
		t.Error("旧模板应保持网关默认配置")
	}
}

// cron 表达式必须是 5 字段（分 时 日 月 周）：robfig/cron 的默认解析器不认"秒 分 时 日 月 周"的 6 字段写法，
// 解析失败时整个定时任务都挂不上。项目里 "0 17 * * 1-5" 开头的 0 是分钟（17:00 整），不是秒。
func TestDefaultCronExpressions(t *testing.T) {
	for _, k := range []string{"DAILY_SYNC_CRON", "BASICS_SYNC_CRON", "STRATEGY_RUN_CRON", "TRACK_CRON", "FINANCIAL_SYNC_CRON"} {
		t.Setenv(k, "")
	}
	md, st := LoadMarketData(), LoadStrategy()
	// 2026-12-06 是周日，12-07 周一
	now := time.Date(2026, 12, 6, 11, 0, 0, 0, time.Local)
	mon := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, time.Local) }
	cases := []struct {
		name, expr string
		next       time.Time
	}{
		{"DAILY_SYNC_CRON", md.DailySyncCron, mon(17, 0)},
		{"STRATEGY_RUN_CRON", st.RunCron, mon(18, 0)}, // 18:00 没赶上行情同步的话，20:00、22:00 再各试一次
		{"TRACK_CRON", st.TrackCron, mon(18, 0)},
		// 每日指标是滴灌：周日 11:00 的下一次是当天 11:20（周末也补历史决策日）
		{"BASICS_SYNC_CRON", md.BasicsSyncCron, time.Date(2026, 12, 6, 11, 20, 0, 0, time.Local)},
		// 财务指标的刷新检查：每天 10:30 / 15:30 / 21:30 各一次（数据过期才真正抓取）
		{"FINANCIAL_SYNC_CRON", md.FinancialSyncCron, time.Date(2026, 12, 6, 15, 30, 0, 0, time.Local)}, // 周日 10:30 已过
	}
	for _, c := range cases {
		sched, err := cron.ParseStandard(c.expr)
		if err != nil {
			t.Fatalf("%s=%q 解析失败: %v", c.name, c.expr, err)
		}
		if got := sched.Next(now); !got.Equal(c.next) {
			t.Fatalf("%s=%q 从 %s 的下一次触发应为 %s，实际 %s", c.name, c.expr, now.Format("01-02 15:04"), c.next.Format("01-02 15:04"), got.Format("01-02 15:04"))
		}
	} // 策略运行的定时任务当天还会再触发两次（行情在 18:00 前没同步完时，当晚补上决策日的推荐）
	if sched, err := cron.ParseStandard(st.RunCron); err != nil || !sched.Next(mon(18, 0)).Equal(mon(20, 0)) ||
		!sched.Next(mon(20, 0)).Equal(mon(22, 0)) || !sched.Next(mon(22, 0)).Equal(time.Date(2026, 12, 8, 18, 0, 0, 0, time.Local)) {
		t.Fatal("STRATEGY_RUN_CRON 应在 18:00 之后于 20:00、22:00 各再触发一次，然后是下一个工作日的 18:00")
	}
	// 财务刷新的检查一天三次：15:30 之后是 21:30，再到第二天的 10:30
	fin, err := cron.ParseStandard(md.FinancialSyncCron)
	if err != nil || !fin.Next(mon(15, 30)).Equal(mon(21, 30)) || !fin.Next(mon(21, 30)).Equal(time.Date(2026, 12, 8, 10, 30, 0, 0, time.Local)) {
		t.Fatalf("FINANCIAL_SYNC_CRON=%q 应在每天 10:30 / 15:30 / 21:30 各检查一次: %v", md.FinancialSyncCron, err)
	}
	if md.FinancialSyncDays != 30 {
		t.Fatalf("FINANCIAL_SYNC_DAYS 默认应为 30，实际 %d", md.FinancialSyncDays)
	}
	// 6 字段（带秒）的写法会被拒绝——这正是 BASICS_SYNC_CRON 曾经写成 "0 30 18 * * 1-5" 时任务没挂上的原因
	if _, err := cron.ParseStandard("0 30 18 * * 1-5"); err == nil {
		t.Fatal("6 字段的 cron 表达式不应被接受")
	}
}

// BasicsEnabled 只看 TUSHARE_TOKEN 有没有配置，并且与 market-data 自己"token 是否可用"的判定一致：
// 同一份 .env 下，strategy 据此给出的提示不该与 market-data 实际能不能同步相矛盾。
func TestBasicsEnabledFollowsToken(t *testing.T) {
	t.Setenv("TUSHARE_TOKEN", "")
	if LoadStrategy().BasicsEnabled {
		t.Fatal("没配 token 时 BasicsEnabled 应为 false")
	}
	t.Setenv("TUSHARE_TOKEN", "demo-token")
	md := LoadStrategy()
	if !md.BasicsEnabled {
		t.Fatal("配了 token 时 BasicsEnabled 应为 true")
	}
	m := LoadMarketData()
	if (m.TushareToken != "") != m.BasicsEnabled {
		t.Fatalf("market-data 的 token 判定（%v）与 BasicsEnabled（%v）不一致", m.TushareToken != "", m.BasicsEnabled)
	}
}

// 财务指标的期数默认要够五年行情用：决策日的 TTM 要往前 4 期，28 期才能让基本面类策略回测满五年
// （以前固定 12 期，只能回测近三年）。非正数在同步里会按 28 兜底，这里只防默认值被改小。
func TestFinancialPeriodsDefaultCoversFiveYears(t *testing.T) {
	t.Setenv("FINANCIAL_PERIODS", "")
	if got := LoadMarketData().FinancialPeriods; got < 28 {
		t.Fatalf("FINANCIAL_PERIODS 默认值应不小于 28（五年行情 + TTM 的前 4 期），实际 %d", got)
	}
	t.Setenv("FINANCIAL_PERIODS", "40")
	if got := LoadMarketData().FinancialPeriods; got != 40 {
		t.Fatalf("FINANCIAL_PERIODS=40 应生效，实际 %d", got)
	}
}
