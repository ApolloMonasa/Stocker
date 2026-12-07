package sync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/datatypes"

	"stocker/backend/pkg/database"
)

// 财务指标过期了才自动刷新（SyncFinancialsIfStale）。场景用运行记录来摆（事务里先清掉真实的记录，结束时回滚）；
// 假的数据源每次都报错，同步会在连续 20 只之后熔断、留下一条失败的运行记录——这里只关心"要不要起这个任务"。
//
// 未设置 STOCKER_TEST_DATABASE_URL 时跳过；连库测试要 go test -p 1（见 basics_test.go）。
func TestSyncFinancialsIfStale(t *testing.T) {
	r, fake, clock := newBasicsRunner(t)
	ctx := context.Background()
	fake.finErr = errors.New("数据源不通") // 每次调用都失败：同步会在连续 20 只之后熔断
	if err := r.DB.Where("kind = ?", "financials").Delete(&database.SyncRun{}).Error; err != nil {
		t.Fatal(err)
	}
	insert := func(status string, started, finished time.Time, detail string) *database.SyncRun {
		t.Helper()
		run := &database.SyncRun{Kind: "financials", Status: status, StartedAt: started}
		if detail != "" {
			run.Detail = datatypes.JSON(detail)
		}
		if !finished.IsZero() {
			run.FinishedAt = &finished
		}
		if err := r.DB.Create(run).Error; err != nil {
			t.Fatal(err)
		}
		return run
	}
	finRuns := func() int64 {
		var n int64
		r.DB.Model(&database.SyncRun{}).Where("kind = ?", "financials").Count(&n)
		return n
	}
	// expect 跑一次检查：wantRan 为是否应该起任务；起了任务的话数据源报错、熔断，应返回错误并多一条失败记录
	expect := func(name string, wantRan bool, before int64) {
		t.Helper()
		ran, err := r.SyncFinancialsIfStale(ctx, 30)
		after := finRuns()
		if !wantRan {
			if ran || err != nil || after != before {
				t.Fatalf("%s：不应刷新，实际 ran=%v err=%v 记录 %d → %d", name, ran, err, before, after)
			}
			return
		}
		if !ran || err == nil || !strings.Contains(err.Error(), "熔断") || after != before+1 {
			t.Fatalf("%s：应起一次同步并因数据源报错而熔断，实际 ran=%v err=%v 记录 %d → %d", name, ran, err, before, after)
		}
	}
	hours := func(h time.Duration) {
		*clock = clock.Add(h)
	}

	// 从没同步过（新库）：要刷新。期数取配置（默认 28 期，五年行情够用）
	expect("从没同步过", true, 0)
	if fake.finLimit != r.Cfg.FinancialPeriods || fake.finLimit < 28 {
		t.Fatalf("财务指标应按配置的期数抓取，实际 limit=%d（配置 %d）", fake.finLimit, r.Cfg.FinancialPeriods)
	}
	// 刚失败过：12 小时之内不再自动重试（免得数据源不通时运行状态页全是失败记录）
	expect("刚失败过", false, 1)
	// "成功"但处理了 0 只股票（新库还没同步股票列表时点的同步）：不算数，过了重试间隔照样刷新
	insert("success", *clock, *clock, `{"stocks": 0, "done": 0}`)
	expect("0 只股票的成功记录不算数", false, 2) // 但距上一次失败还不到 12 小时，不重试
	hours(13 * time.Hour)
	expect("过了重试间隔", true, 2)

	// 最近一次成功在 30 天之内：数据是新的，不刷新
	hours(13 * time.Hour)
	insert("success", clock.Add(-5*24*time.Hour), clock.Add(-5*24*time.Hour), `{"stocks": 5916, "done": 5916}`)
	expect("30 天内成功过", false, 4)
	// 成功已经是 40 天前：要刷新；但有任务在进行中（1 小时前开始的）就不重复起
	old := clock.Add(-40 * 24 * time.Hour)
	if err := r.DB.Model(&database.SyncRun{}).Where("status = ? AND kind = ?", "success", "financials").
		Updates(map[string]any{"started_at": old, "finished_at": old}).Error; err != nil {
		t.Fatal(err)
	}
	running := insert("running", clock.Add(-time.Hour), time.Time{}, "")
	expect("有任务在进行中", false, 5)
	// "进行中"的是 7 小时前的死记录（进程被杀留下的）：不算数，照常刷新
	if err := r.DB.Model(&running).Update("started_at", clock.Add(-7*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	expect("死掉的进行中记录不算数", true, 5)
}
