package sync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/quota"
)

// 每日指标（Tushare daily_basic → stock_basics）：股息率 / 市值 / 估值，红利、小市值、高增长策略用。
//
// 这个接口在免费档有三层限频——每分钟 1 次、每小时 1 次、每天 5 次（滚动 24 小时），被拒的调用同样计数；
// 单次最多返回 6000 行，全市场 5500+ 只一天的数据一次调用就能取完。因此：
//
//   - 一天的截面只花一次调用，不翻页（超过 6000 行才分多次，进度记在 stock_basic_days）；
//   - 每次调用先记账（api_calls），CLI 与服务、重启前后共用同一本账；
//   - 额度或间隔不够时不等待、不重试，立即返回进度与下次可调用时间；
//   - 历史决策日靠定时任务"滴灌"：每半小时检查一次，先保证最新交易日的截面，再用富余的额度补一个决策日。

// basicsPage 单次调用的行数上限：全市场 5500+ 只，一天的数据一次取完。
const basicsPage = 6000

// basicsPublish 当天数据最早去取的时刻（本地时间，一天内的分钟数）：Tushare 在交易日 15:00~17:00 之间更新。
const basicsPublish = 17*60 + 30

// BasicsAvailable 当前数据源是否支持每日指标（需要 TUSHARE_TOKEN）。
func (r *Runner) BasicsAvailable() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.Src.(adapter.BasicsByDateSource)
	return ok
}

// Basics 每日指标同步。
//
//	maxDates = 0：只保证"最新交易日"的截面（已有、或当天数据还没发布，都不调用）
//	maxDates > 0：本次最多调用 maxDates 次——最新交易日的截面缺失且已到发布时间就先取它，
//	              其余名额从新到旧补历史决策日（每周、每月的最后一个交易日），并为最新截面保留 1 次额度
//
// 额度或间隔不够时不等待：带上进度与下次可调用时间正常返回，稍后再触发即可续跑。
// beg 为历史补数的下限（早于它的日期不再补），空 = 库里最早的日线日期。
func (r *Runner) Basics(maxDates int, beg string) Task {
	if maxDates <= 0 {
		maxDates, beg = 0, ""
	}
	return r.task(taskKey{kind: "basics", count: maxDates, beg: beg}, func(ctx context.Context) (any, error) {
		bp, ok := r.Src.(adapter.BasicsByDateSource)
		if !ok {
			return nil, fmt.Errorf("当前数据源不支持每日指标（需配置 TUSHARE_TOKEN）")
		}
		// 历史补数的下限：未指定时取库里最早的日线日期（更早的决策日没有行情，补了也没用）
		if maxDates > 0 {
			var err error
			if beg, err = r.basicsBeg(ctx, beg); err != nil {
				return nil, err
			}
		}
		plan, err := r.basicsPlan(ctx, beg)
		if err != nil {
			return nil, err
		}
		if maxDates <= 0 {
			out := map[string]any{"date": plan.latest}
			switch {
			case plan.latestDone:
				out["rows"] = plan.latestRows
				out["message"] = "最新截面已存在，无需重复调用；要补历史决策日请用「补指标历史」"
			case !plan.latestDue:
				out["message"] = fmt.Sprintf("%s 的数据 Tushare 一般 17:00 后才发布：为省下调用额度，这次没有发起调用（之后每半小时自动检查）", plan.latest)
			default:
				res, err := r.fetchBasics(ctx, bp, plan.latest, 0)
				if err != nil {
					return nil, err
				}
				out["rows"] = res.rows
				switch {
				case res.wait > 0:
					out["message"] = res.blockedText(r.now())
				case res.stored > 0:
					out["message"] = fmt.Sprintf("已入库 %s 截面 %d 行", plan.latest, res.rows)
				default:
					out["message"] = fmt.Sprintf("Tushare 还没有 %s 的每日指标数据（收盘后 17:00 左右更新），之后会自动重试", plan.latest)
				}
			}
			return out, nil
		}

		start := r.now()
		missing := plan.dates // 还缺截面的决策日（从新到旧，不早于 beg）
		done, rowsTotal := 0, 0
		var last *basicsFetch
		// 能否继续取下一个日期：名额没用完，且上一次调用是成功的
		canContinue := func() bool {
			return done < maxDates && ctx.Err() == nil &&
				(last == nil || (last.fetched && last.wait == 0 && last.stored > 0))
		}
		// 1. 最新截面优先：缺失且已到发布时间就先取，这一步不占用保留额度
		if plan.latestDue {
			res, err := r.fetchBasics(ctx, bp, plan.latest, 0)
			if err != nil {
				return nil, err
			}
			last = res
			if res.fetched {
				done++
				rowsTotal += res.stored
			}
		}
		// 2. 历史决策日：从新到旧；最新截面还没就绪时为它保留 1 次额度
		reserve := 0
		if !(plan.latestDone || plan.latestDue) || (plan.latestDue && !last.complete()) {
			reserve = 1
		}
		for _, d := range missing {
			if !canContinue() {
				break
			}
			res, err := r.fetchBasics(ctx, bp, d, reserve)
			if err != nil {
				return nil, err
			}
			if res.fetched {
				done++
				rowsTotal += res.stored
			}
			last = res
		}

		after, err := r.basicsPlan(ctx, beg)
		if err != nil {
			return nil, err
		}
		// 进度：决策日总数与其中已有完整截面的个数（跑完重新统计，含本次补上的）。
		// 最新交易日是本周到目前为止的最后一个交易日，本身也算一个决策日，但不在 after.dates 里
		candidates, left := len(database.DecisionDates(after.all, beg)), len(after.dates)
		if !after.latestDone {
			left++
		}
		out := map[string]any{
			"dates_done": done, "rows": rowsTotal, "candidates": candidates, "have": candidates - left,
			"elapsed_sec": r.now().Sub(start).Seconds(),
		}
		calls, err := r.basicsCalls(ctx)
		if err != nil {
			return nil, err
		}
		out["calls_24h"], out["max_per_day"] = len(calls), r.basicsLimits().MaxPerDay
		if wait, _, err := r.basicsGate(ctx, reserve); err != nil {
			return nil, err
		} else if wait > 0 {
			out["next_call_at"] = quota.NextCallText(r.now(), wait)
		}
		switch {
		case last != nil && last.wait > 0:
			out["message"] = last.blockedText(r.now())
		case last != nil && last.fetched && last.stored == 0:
			out["message"] = fmt.Sprintf("Tushare 没有 %s 的每日指标数据，已停止补数", last.date)
		case left == 0 && !after.latestDue:
			out["message"] = "决策日已全部补齐"
		case done == 0:
			out["message"] = "本次没有发起调用"
		}
		return out, nil
	})
}

// SyncBasicsDrip 定时任务入口（每半小时一次）：有该取的截面、且额度与间隔都允许时才调用一次，
// 否则静默返回——不然每半小时都会在运行记录里留一条"额度不足"。没配 TUSHARE_TOKEN 时同样静默。
func (r *Runner) SyncBasicsDrip(ctx context.Context) error {
	_, _, err := r.Basics(1, "").runIf(ctx, func() (bool, error) {
		// runIf 持有 mu，与配置切换互斥。空库等初始化完成日历后再检查。
		if _, ok := r.Src.(adapter.BasicsByDateSource); !ok {
			return false, nil
		}
		var ready bool
		if err := r.DB.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM trade_calendar WHERE is_open AND date <= ?)", r.now().Format(time.DateOnly)).Scan(&ready).Error; err != nil || !ready {
			return false, err
		}
		plan, err := r.basicsPlan(ctx, "")
		if err != nil || (!plan.latestDue && len(plan.dates) == 0) {
			return false, err
		}
		wait, _, err := r.basicsGate(ctx, 0)
		return wait <= 0, err
	})
	return err
}

func (r *Runner) basicsLimits() quota.Limits { return r.Cfg.BasicsQuota() }

// basicsGate 现在能否调用每日指标接口（退避期限、额度与间隔），能调用时 wait ≤ 0。
func (r *Runner) basicsGate(ctx context.Context, reserve int) (time.Duration, string, error) {
	return database.BasicsGate(ctx, r.DB, r.now(), r.basicsLimits(), reserve)
}

// basicsBeg 历史补数的下限：beg 为空时取库里最早的日线日期——交易日历从上证指数全量历史生成，
// 能一直追溯到 1990 年，而个股行情晚得多，更早的决策日没有行情可回测。
func (r *Runner) basicsBeg(ctx context.Context, beg string) (string, error) {
	if beg != "" {
		return beg, nil
	}
	err := r.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("COALESCE(MIN(trade_date), '')").Scan(&beg).Error
	return beg, err
}

// basicsPlan 还缺哪些截面。
type basicsPlan struct {
	all        []string // 交易日，从新到旧
	latest     string   // 最新交易日
	latestDone bool     // 它的截面已完整
	latestRows int
	latestDue  bool     // 最新截面缺失且已到发布时间：该取
	dates      []string // 还缺完整截面的决策日（从新到旧，不早于最早的日线），不含最新交易日
}

func (r *Runner) basicsPlan(ctx context.Context, beg string) (*basicsPlan, error) {
	var all []string
	// 只取今天及以前的交易日。交易日历可能延伸到明年年底（配了 token 后「同步指数」会向后延伸，供周度 / 月度策略
	// 判断"本周 / 本月之后还有没有交易日"），不限定的话"最新交易日"就是日历的最后一天：滴灌会拿当天仅有的一次额度
	// 去取一个还没有行情的日期，接口返回 0 行（2026-12-06 23:20 就是这样，取的是 2027-12-31）。
	if err := r.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date <= ?", r.now().Format("2006-01-02")).Order("date DESC").Pluck("date", &all).Error; err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("交易日历为空（先同步指数）")
	}
	var doneDates []string
	if err := r.DB.WithContext(ctx).Model(&database.StockBasicDay{}).
		Where("complete = true").Pluck("trade_date", &doneDates).Error; err != nil {
		return nil, err
	}
	done := make(map[string]bool, len(doneDates))
	for _, d := range doneDates {
		done[d] = true
	}
	p := &basicsPlan{all: all, latest: all[0], latestDone: done[all[0]]}
	if day, err := r.basicsDay(ctx, p.latest); err != nil {
		return nil, err
	} else if day != nil {
		p.latestRows = day.Rows
	}
	p.latestDue = !p.latestDone && basicsDueNow(p.latest, r.now())
	// 当天的数据还没发布时，最新交易日既不取、也不算进待补的决策日（它是本周到目前为止的最后一个交易日）
	if b, err := r.basicsBeg(ctx, beg); err != nil {
		return nil, err
	} else {
		beg = b
	}
	for _, d := range database.DecisionDates(all, beg) {
		if d != p.latest && !done[d] {
			p.dates = append(p.dates, d)
		}
	}
	return p, nil
}

// basicsDueNow 最新交易日的截面现在是否该取：往日的随时可取，当天的要等 Tushare 发布（basicsPublish 之后）。
func basicsDueNow(latest string, now time.Time) bool {
	return latest < now.Format("2006-01-02") || now.Hour()*60+now.Minute() >= basicsPublish
}

// basicsFetch 对一个日期取截面的结果。
type basicsFetch struct {
	date    string
	rows    int           // 该日现有行数（已有或本次入库之后）
	stored  int           // 本次新入库的行数
	fetched bool          // 本次是否发起了调用（含被接口拒绝）
	done    bool          // 该日截面已完整
	wait    time.Duration // > 0：受额度 / 间隔限制，没调用或被接口拒绝
	reason  string
}

func (f *basicsFetch) complete() bool { return f.done && f.wait == 0 }

// blockedText 被额度或间隔挡住时的说明。
func (f *basicsFetch) blockedText(now time.Time) string {
	return fmt.Sprintf("%s；%s 的截面暂未取到，下次可调用时间 %s（系统每半小时自动检查，额度一恢复就续补）",
		f.reason, f.date, quota.NextCallText(now, f.wait))
}

// fetchBasics 取某个日期的截面：已有完整截面则跳过；额度或间隔不够则不调用（wait > 0）；
// 否则记账后调用并入库。超过单次行数上限时逐页取，每一页都单独过额度，进度记在 stock_basic_days。
// reserve 为需要为最新截面保留的调用次数。
func (r *Runner) fetchBasics(ctx context.Context, bp adapter.BasicsByDateSource, date string, reserve int) (*basicsFetch, error) {
	res := &basicsFetch{date: date}
	if date > r.now().Format("2006-01-02") {
		// 兜底：计划里不该出现未来的日期（见 basicsPlan），真出现了也不能花额度去取——接口只发布已有行情的日期
		return nil, fmt.Errorf("不能取 %s 的每日指标：这是今天之后的交易日，接口还没有这一天的数据", date)
	}
	offset := 0
	day, err := r.basicsDay(ctx, date)
	if err != nil {
		return nil, err
	}
	if day != nil {
		if day.Complete {
			res.rows, res.done = day.Rows, true
			return res, nil
		}
		offset = day.Rows // 上次没取完：接着取
	}
	for {
		calls, err := r.basicsCalls(ctx) // 调用前的账目：被拒时用来判断本机能否解释这次限频
		if err != nil {
			return nil, err
		}
		if wait, reason, err := r.basicsGate(ctx, reserve); err != nil {
			return nil, err
		} else if wait > 0 {
			res.wait, res.reason = wait, reason
			return res, nil
		}
		if err := r.basicsRecordCall(ctx); err != nil {
			return nil, err
		}
		rows, err := bp.BasicsByDate(ctx, date, offset, basicsPage)
		if err != nil {
			// 被接口限频：这次调用对方已经计入额度——算出下次可调用时间，不重试
			if le, limited := quota.AsLimit(err); limited {
				res.wait, res.reason = r.limitBackoff(ctx, le, calls, reserve)
				if err := r.setBasicsBackoff(ctx, res.wait, res.reason); err != nil {
					return nil, err
				}
				return res, nil
			}
			return nil, err
		}
		res.fetched = true
		n, err := r.storeBasics(ctx, date, rows)
		if err != nil {
			return nil, err
		}
		res.stored += n
		offset += len(rows)
		res.rows = offset
		if res.rows == 0 && !r.basicsSettled(date) {
			// 接口一行都没返回，又是最近几天的截面：数据还没发布，不记进度，下次滴灌再取。
			// 以前这里会把这一天标成"已完整、0 行"，之后再也不重试——当天晚些才发布的话，这一天的截面就永远缺着
			return res, nil
		}
		res.done = len(rows) < basicsPage || n == 0 // 最后一页不满，或接口返回的都是已有行
		if err := r.markBasicsDay(ctx, date, res.rows, res.done); err != nil {
			return nil, err
		}
		if err := r.DB.WithContext(ctx).Where("api_name = ?", database.BasicsAPI).Delete(&database.ApiBackoff{}).Error; err != nil {
			return nil, err // 调用成功，之前的退避作废
		}
		if res.done {
			return res, nil
		}
	}
}

// basicsSettled date 是不是"早该有数据"的历史日期：接口对这样的日期还返回 0 行，说明它根本没有这一天的数据，
// 记成"已完整、0 行"让补数继续往更早的日期走；再新的日期返回 0 行只当作还没发布，不记进度（见 fetchBasics）。
func (r *Runner) basicsSettled(date string) bool {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	return err != nil || r.now().Sub(t) > 7*24*time.Hour
}

// limitBackoff 被接口限频后的等待时间与原因。callsBefore 为这次调用之前的账目。
func (r *Runner) limitBackoff(ctx context.Context, le *quota.LimitError, callsBefore []time.Time, reserve int) (time.Duration, string) {
	lim := r.basicsLimits()
	calls, _ := r.basicsCalls(ctx) // 含刚被拒的这一次
	wait, reason := quota.NextAllowed(r.now(), calls, lim, reserve)
	switch {
	case le.Unit == "天" && len(callsBefore)+reserve >= lim.MaxPerDay:
		// 本机的账目能解释：reason 已是"最近 24 小时已调用 N 次，达到每天 5 次的上限"
	case le.Unit == "天":
		// 本机的账目解释不了这次"每天 N 次"：有别的程序在用同一个 token 调这个接口，对方何时调的无从得知——
		// 最坏要 24 小时后才让出额度，这期间不再调用，避免反复被拒（被拒的调用同样计数）。
		wait, reason = quota.Window, fmt.Sprintf(
			"Tushare 返回「%s」，但本机只记到 %d 次调用（可能有别的程序在用同一个 token）", le, len(callsBefore)+1)
	default:
		reason = "Tushare 限频：" + le.String()
	}
	if wait < time.Minute {
		wait = time.Minute
	}
	return wait, reason
}

// setBasicsBackoff 记下退避期限：定时任务每次先看它，期限之内不再调用。
func (r *Runner) setBasicsBackoff(ctx context.Context, wait time.Duration, reason string) error {
	bo := database.ApiBackoff{ApiName: database.BasicsAPI, Until: r.now().Add(wait), Reason: reason}
	return r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "api_name"}},
		DoUpdates: clause.AssignmentColumns([]string{"until_at", "reason"}),
	}).Create(&bo).Error
}

// basicsCalls 最近 24 小时内每次调用的时间（升序，含被拒的）。
func (r *Runner) basicsCalls(ctx context.Context) ([]time.Time, error) {
	return database.BasicsCalls(ctx, r.DB, r.now())
}

// basicsRecordCall 记一次调用（成功与被拒都记），顺手清理两天前的旧记录。
func (r *Runner) basicsRecordCall(ctx context.Context) error {
	if err := r.DB.WithContext(ctx).Create(&database.ApiCall{ApiName: database.BasicsAPI, CalledAt: r.now()}).Error; err != nil {
		return err
	}
	return r.DB.WithContext(ctx).Where("api_name = ? AND called_at < ?", database.BasicsAPI, r.now().Add(-2*quota.Window)).
		Delete(&database.ApiCall{}).Error
}

// basicsDay 某日截面的进度记录（没有返回 nil）。
func (r *Runner) basicsDay(ctx context.Context, date string) (*database.StockBasicDay, error) {
	var day database.StockBasicDay
	err := r.DB.WithContext(ctx).Where("trade_date = ?", date).First(&day).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &day, nil
}

func (r *Runner) markBasicsDay(ctx context.Context, date string, rows int, complete bool) error {
	day := database.StockBasicDay{TradeDate: date, Rows: rows, Complete: complete, FetchedAt: r.now()}
	return r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "trade_date"}},
		DoUpdates: clause.AssignmentColumns([]string{"rows", "complete", "fetched_at"}),
	}).Create(&day).Error
}

// storeBasics 入库一页每日指标（upsert 幂等），返回本页行数。
func (r *Runner) storeBasics(ctx context.Context, date string, rows []adapter.BasicRow) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	out := make([]database.StockBasic, 0, len(rows))
	for _, b := range rows {
		out = append(out, database.StockBasic{
			StockCode: b.Code, TradeDate: date, Close: b.Close,
			PETtm: b.PETtm, PB: b.PB, DVRatio: b.DVRatio, DVTtm: b.DVTtm,
			TotalShare: b.TotalShare, FloatShare: b.FloatShare, TotalMV: b.TotalMV, CircMV: b.CircMV,
			TurnoverRate: b.TurnoverRate,
		})
	}
	err := r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "stock_code"}, {Name: "trade_date"}},
		DoUpdates: clause.AssignmentColumns([]string{"close", "pe_ttm", "pb", "dv_ratio", "dv_ttm",
			"total_share", "float_share", "total_mv", "circ_mv", "turnover_rate"}),
	}).CreateInBatches(out, 2000).Error
	return len(out), err
}

// decisionDatesDesc 决策日（每周、每月的最后一个交易日）从新到旧，只保留 ≥ beg 的日期。
func decisionDatesDesc(openDatesDesc []string, beg string) []string {
	return database.DecisionDates(openDatesDesc, beg)
}
