// Package quota 外部接口调用额度的纯计算，不碰数据库与网络（方便单测）：
// 按滚动 24 小时计的每日上限、两次调用之间的最小间隔，以及接口限频报错的归类。
//
// 背景：Tushare 每日指标接口（daily_basic）对免费档有三层限频——每分钟 1 次、每小时 1 次、
// 每天 5 次，而且被限频拒绝的调用同样计数。记账的读写由调用方（market-data 的每日指标同步）完成，
// 这里只负责"现在能不能再调用、不能的话还要等多久"。
package quota

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Limits 一个接口的调用限制。
type Limits struct {
	MaxPerDay   int           // 滚动 24 小时内的调用上限
	MinInterval time.Duration // 两次调用的最小间隔
}

// Window 每日上限的统计窗口。
const Window = 24 * time.Hour

// NextAllowed 现在能否再调用：能则 wait ≤ 0；不能则返回还要等多久与原因。
//
// calls 为统计窗口内每次调用的时间，顺序不限（已满 24 小时的不占额度，会被忽略）；被接口拒绝的调用也要算在内。
// reserve 为需要留给别的用途的次数（比如为"最新交易日的截面"留一次）。
//
// 每日上限按滚动 24 小时计：调用之后窗口内的次数加预留必须少于上限，所以要等窗口内第几早的那次调用满 24 小时。
// 只看最早的一次不够——被拒的调用同样记账，窗口内可能比上限还多（最早的一次过期后仍然到顶）；
// 补历史时为最新截面预留 1 次，道理相同。
func NextAllowed(now time.Time, calls []time.Time, lim Limits, reserve int) (wait time.Duration, reason string) {
	in := make([]time.Time, 0, len(calls))
	for _, t := range calls {
		if now.Sub(t) < Window {
			in = append(in, t)
		}
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Before(in[j]) })
	if reserve >= lim.MaxPerDay {
		return Window, fmt.Sprintf("每天上限 %d 次不大于预留的 %d 次，无法再调用", lim.MaxPerDay, reserve)
	}
	if keep := lim.MaxPerDay - reserve - 1; len(in) > keep {
		wait = in[len(in)-keep-1].Add(Window).Sub(now)
		reason = fmt.Sprintf("最近 24 小时已调用 %d 次，达到每天 %d 次的上限", len(in), lim.MaxPerDay)
		if reserve > 0 {
			reason += fmt.Sprintf("（另为最新截面保留 %d 次）", reserve)
		}
	}
	if n := len(in); n > 0 {
		last := in[n-1]
		if d := last.Add(lim.MinInterval).Sub(now); d > wait {
			wait = d
			reason = fmt.Sprintf("距上次调用（%s）不足 %s", last.Format("15:04"), minutesText(lim.MinInterval))
		}
	}
	if wait <= 0 {
		return 0, ""
	}
	return wait, reason
}

// minutesText 把间隔写成"1 小时 1 分钟"这类人话。
func minutesText(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if h := m / 60; h > 0 {
		if m%60 == 0 {
			return fmt.Sprintf("%d 小时", h)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", h, m%60)
	}
	return fmt.Sprintf("%d 分钟", m)
}

// NextCallText 还要等多久才能再调用 → "今天 23:15" / "明天 11:20" / "12-08 09:50"。
func NextCallText(now time.Time, wait time.Duration) string {
	t := now.Add(wait)
	switch {
	case t.Format("2006-01-02") == now.Format("2006-01-02"):
		return "今天 " + t.Format("15:04")
	case wait <= 36*time.Hour:
		return "明天 " + t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

// DefaultLimits 免费档的默认限制：每天 5 次（滚动 24 小时）、每小时 1 次。
func DefaultLimits() Limits { return Limits{MaxPerDay: 5, MinInterval: 61 * time.Minute} }

// Normalized 把配置里的 0 或负数换回默认值。
func (l Limits) Normalized() Limits {
	d := DefaultLimits()
	if l.MaxPerDay <= 0 {
		l.MaxPerDay = d.MaxPerDay
	}
	if l.MinInterval <= 0 {
		l.MinInterval = d.MinInterval
	}
	return l
}

var limitRe = regexp.MustCompile(`频率超限\((\d+)次/(分钟|小时|天)\)`)

// LimitError 接口返回的限频报错。
type LimitError struct {
	Count int    // 上限次数
	Unit  string // 分钟 | 小时 | 天
	Raw   string // 原始报错
}

func (e *LimitError) Error() string { return e.Raw }

// AsLimit 判断是否为 Tushare 的限频报错，是则解析出上限。
func AsLimit(err error) (*LimitError, bool) {
	if err == nil {
		return nil, false
	}
	msg := err.Error()
	if !strings.Contains(msg, "频率超限") {
		return nil, false
	}
	m := limitRe.FindStringSubmatch(msg)
	if m == nil {
		return &LimitError{Raw: msg}, true
	}
	n, _ := strconv.Atoi(m[1])
	return &LimitError{Count: n, Unit: m[2], Raw: msg}, true
}

// String "每天 5 次"这样的短描述。
func (e *LimitError) String() string {
	if e.Unit == "" {
		return "接口限频"
	}
	return "每" + e.Unit + " " + fmt.Sprint(e.Count) + " 次"
}
