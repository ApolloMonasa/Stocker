package quota

import (
	"errors"
	"testing"
	"time"
)

func at(h, m int) time.Time { return time.Date(2026, 12, 6, h, m, 0, 0, time.Local) }

var free = Limits{MaxPerDay: 5, MinInterval: 61 * time.Minute}

// 额度与间隔都满足：可以调用。
func TestNextAllowedOK(t *testing.T) {
	calls := []time.Time{at(9, 0), at(10, 0), at(11, 0)}
	if wait, reason := NextAllowed(at(12, 5), calls, free, 0); wait > 0 || reason != "" {
		t.Fatalf("应放行: %v %q", wait, reason)
	}
	// 已用 3 次、还剩 2 次额度：留 1 次给最新截面后仍可再调 1 次
	if wait, _ := NextAllowed(at(12, 5), calls, free, 1); wait > 0 {
		t.Fatalf("预留 1 次后仍应放行: %v", wait)
	}
}

// 每小时 1 次：距上次调用不足 1 小时 1 分钟时不放行，并给出还要等多久。
func TestNextAllowedInterval(t *testing.T) {
	calls := []time.Time{at(9, 0), at(11, 10)}
	wait, reason := NextAllowed(at(12, 0), calls, free, 0)
	if want := 11 * time.Minute; wait != want {
		t.Fatalf("应再等 %v，实际 %v（%q）", want, wait, reason)
	}
	if reason != "距上次调用（11:10）不足 1 小时 1 分钟" {
		t.Fatalf("原因: %q", reason)
	}
}

// 滚动 24 小时 5 次：第 6 次要等窗口内最早的那次调用满 24 小时。
func TestNextAllowedDailyCap(t *testing.T) {
	calls := []time.Time{at(0, 8), at(0, 9), at(11, 10), at(20, 0), at(21, 0)}
	// 现在 22:00：5 次已用完，要等窗口内最早的那次（00:08）满 24 小时——还有 2 小时 8 分钟
	wait, reason := NextAllowed(at(22, 0), calls, free, 0)
	if want := 2*time.Hour + 8*time.Minute; wait != want {
		t.Fatalf("应再等 %v，实际 %v（%q）", want, wait, reason)
	}
	if reason != "最近 24 小时已调用 5 次，达到每天 5 次的上限" {
		t.Fatalf("原因: %q", reason)
	}
	// 用了 4 次、要为最新截面留 1 次：同样不放行，原因里说明预留
	wait, reason = NextAllowed(at(22, 0), calls[:4], free, 1)
	if want := 2*time.Hour + 8*time.Minute; wait != want {
		t.Fatalf("应再等 %v，实际 %v", want, wait)
	}
	if reason != "最近 24 小时已调用 4 次，达到每天 5 次的上限（另为最新截面保留 1 次）" {
		t.Fatalf("原因: %q", reason)
	}
	// 最早的那次调用已满 24 小时（调用方不再把它算进窗口）：额度让出了一次，
	// 但距上次调用（23:00）还差 9 分钟才够间隔——以间隔为准
	wait, reason = NextAllowed(at(23, 52), []time.Time{at(0, 10), at(20, 0), at(21, 0), at(23, 0)}, free, 0)
	if wait != 9*time.Minute || reason != "距上次调用（23:00）不足 1 小时 1 分钟" {
		t.Fatalf("额度让出后应以间隔为准: %v %q", wait, reason)
	}
	// 只用了 4 次、额度还够，但距上次调用（20:00）不够间隔：以间隔为准
	wait, reason = NextAllowed(at(20, 30), []time.Time{at(0, 8), at(0, 9), at(11, 10), at(20, 0)}, free, 0)
	if want := 31 * time.Minute; wait != want || reason != "距上次调用（20:00）不足 1 小时 1 分钟" {
		t.Fatalf("应以间隔为准: %v %q", wait, reason)
	}
	// 调用顺序不限
	if a, _ := NextAllowed(at(12, 0), calls, free, 0); func() time.Duration {
		w, _ := NextAllowed(at(12, 0), []time.Time{at(21, 0), at(0, 8), at(20, 0), at(11, 10), at(0, 9)}, free, 0)
		return w
	}() != a {
		t.Fatal("调用顺序不应影响结果")
	}
}

// 窗口内比"上限 − 预留"还多：最早的一次过期后仍然到顶，要等更早的第 2、第 3 笔调用满 24 小时。
// 开发库里真出现过（2026-12-06）：两个进程并发各调了一次，6 笔全部被拒，而拒绝同样计数。
func TestNextAllowedOverCap(t *testing.T) {
	day := func(d, h, m, s int) time.Time { return time.Date(2026, 12, d, h, m, s, 0, time.Local) }
	ledger := []time.Time{day(5, 23, 15, 0), day(5, 23, 15, 1), day(6, 0, 8, 16), day(6, 0, 8, 17), day(6, 0, 9, 11), day(6, 11, 10, 41)}
	now := day(6, 14, 20, 0)
	// 取最新截面（不预留）：6 笔里只能留 4 笔，要 2 笔满 24 小时 → 第 2 早的 23:15:01（间隔早已满足）
	if wait, reason := NextAllowed(now, ledger, free, 0); wait != day(6, 23, 15, 1).Sub(now) {
		t.Fatalf("6 笔应等到 23:15:01，实际 %v（%q）", wait, reason)
	}
	// 补历史（为最新截面预留 1 次）：只能留 3 笔，要 3 笔满 24 小时 → 第 3 早的次日 00:08:16
	if wait, reason := NextAllowed(now, ledger, free, 1); wait != day(7, 0, 8, 16).Sub(now) {
		t.Fatalf("预留后应等到次日 00:08:16，实际 %v（%q）", wait, reason)
	}

	// 相隔较远的几笔，差别一目了然：只看最早的一次会少算 11 小时
	far := []time.Time{at(0, 8), at(11, 10), at(20, 0), at(21, 0), at(21, 30), at(21, 45)}
	if wait, reason := NextAllowed(at(22, 0), far, free, 0); wait != 13*time.Hour+10*time.Minute {
		t.Fatalf("6 笔应再等 13 小时 10 分钟，实际 %v（%q）", wait, reason)
	}
	wait, reason := NextAllowed(at(22, 0), far[:5], free, 1)
	if wait != 13*time.Hour+10*time.Minute {
		t.Fatalf("5 笔且预留 1 次应再等 13 小时 10 分钟，实际 %v（%q）", wait, reason)
	}
	if reason != "最近 24 小时已调用 5 次，达到每天 5 次的上限（另为最新截面保留 1 次）" {
		t.Fatalf("原因: %q", reason)
	}
	// 已满 24 小时的调用不占额度：多带一笔前一天的，结果不变
	if wait, _ := NextAllowed(at(22, 0), append(far[:5], at(0, 8).AddDate(0, 0, -1)), free, 1); wait != 13*time.Hour+10*time.Minute {
		t.Fatalf("已过期的调用不应占额度: %v", wait)
	}
	// 预留的次数不少于上限：怎么都调不了
	if wait, reason := NextAllowed(at(12, 0), nil, free, 5); wait != Window || reason == "" {
		t.Fatalf("预留不少于上限时应一直不放行: %v %q", wait, reason)
	}
	// 没有任何调用：放行
	if wait, reason := NextAllowed(at(12, 0), nil, free, 0); wait > 0 || reason != "" {
		t.Fatalf("没有调用记录应放行: %v %q", wait, reason)
	}
}

func TestAsLimit(t *testing.T) {
	cases := []struct {
		msg  string
		unit string
		n    int
		text string
	}{
		{"tushare daily_basic: 抱歉，您访问接口(daily_basic)频率超限(1次/分钟)，具体频次详情：https://tushare.pro/document/1?doc_id=108。", "分钟", 1, "每分钟 1 次"},
		{"tushare daily_basic: 抱歉，您访问接口(daily_basic)频率超限(1次/小时)，具体频次详情：https://tushare.pro/document/1?doc_id=108。", "小时", 1, "每小时 1 次"},
		{"tushare daily_basic: 抱歉，您访问接口(daily_basic)频率超限(5次/天)，具体频次详情：https://tushare.pro/document/1?doc_id=108。", "天", 5, "每天 5 次"},
	}
	for _, c := range cases {
		le, ok := AsLimit(errors.New(c.msg))
		if !ok || le.Unit != c.unit || le.Count != c.n || le.String() != c.text {
			t.Fatalf("%s → %+v ok=%v", c.msg, le, ok)
		}
	}
	if _, ok := AsLimit(errors.New("tushare daily: 您的token不对，请确认。")); ok {
		t.Fatal("非限频报错不应被归类为限频")
	}
	if _, ok := AsLimit(nil); ok {
		t.Fatal("nil 不是限频")
	}
}
