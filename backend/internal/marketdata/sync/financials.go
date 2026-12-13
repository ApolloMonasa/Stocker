package sync

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/pkg/database"
)

// Financials 抓取财务指标（含公告日）。codes 为空时处理全部未退市股票。
// 建议节奏：冷启动全量一次 + 每年财报季（4/8/10 月）增量刷新。
func (r *Runner) Financials(codes []string) Task {
	return r.task(taskKey{kind: "financials", codes: codeScope(codes)}, func(ctx context.Context) (any, error) {
		stocks, err := r.loadStocks(ctx, codes)
		if err != nil {
			return nil, err
		}

		// 期数取配置（默认 28 期）：五年行情 + TTM 要用到决策日前 4 期。以前固定 12 期，基本面类策略只能回测近三年。
		// 每只股票一次调用，多抓几期不多花额度；重复抓取靠 upsert 幂等。
		periods := r.Cfg.FinancialPeriods
		if periods <= 0 {
			periods = 28
		}
		done, failed, rowsTotal, consecutiveFails := 0, 0, 0, 0
		start := time.Now()
		for i, s := range stocks {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			fins, err := r.Src.Financials(ctx, s.Code, periods)
			if err != nil {
				failed++
				consecutiveFails++
				r.Log.Warn("financials stock failed", "code", s.Code, "error", err)
				if consecutiveFails >= 20 {
					return nil, fmt.Errorf("连续 %d 只股票抓取失败，疑似被数据源限流，熔断中止（重跑可续）", consecutiveFails)
				}
			} else {
				consecutiveFails = 0
				rows := make([]database.FinancialMetric, 0, len(fins))
				for _, f := range fins {
					if f.ReportPeriod == "" {
						continue
					}
					rows = append(rows, database.FinancialMetric{
						StockCode:    s.Code,
						ReportPeriod: f.ReportPeriod,
						AnnounceDate: f.AnnounceDate,
						EPS:          f.EPS,
						BPS:          f.BPS,
						ROE:          f.ROE,
						RevenueYoY:   f.RevenueYoY,
						ProfitYoY:    f.ProfitYoY,
						GrossMargin:  f.GrossMargin,
					})
				}
				if len(rows) > 0 {
					if err := r.DB.WithContext(ctx).Clauses(clause.OnConflict{
						Columns: []clause.Column{{Name: "stock_code"}, {Name: "report_period"}},
						DoUpdates: clause.AssignmentColumns([]string{
							"announce_date", "eps", "bps", "roe", "revenue_yoy", "profit_yoy", "gross_margin"}),
					}).CreateInBatches(rows, 100).Error; err != nil {
						failed++
						r.Log.Warn("financials upsert failed", "code", s.Code, "error", err)
						continue
					}
					rowsTotal += len(rows)
				}
				done++
			}
			if (i+1)%max(1, r.Cfg.SyncBatchSize) == 0 || i == 0 {
				r.progress(ctx, i+1, len(stocks), "只股票")
				r.Log.Info("financials progress",
					"done", done, "failed", failed, "total", len(stocks),
					"rows", rowsTotal, "elapsed", time.Since(start).Round(time.Second))
			}
		}
		if rowsTotal == 0 {
			return nil, fmt.Errorf("未获取到财务指标，请检查数据源后重试")
		}
		return map[string]any{
			"stocks": len(stocks), "done": done, "failed": failed,
			"rows": rowsTotal, "elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}

// 财务指标自动刷新的节流：刚试过（不论成败）多久之内不再自动重试；运行记录里的"进行中"多久之后当作死掉的。
const (
	financialsRetryGap   = 12 * time.Hour
	financialsRunningTTL = 6 * time.Hour
)

// financialsFreshness 从运行记录看财务数据有多新：最近一次成功（且真的处理了股票）的结束时间、最近一次尝试的结束时间、
// 还在"进行中"的任务的开始时间。库里没有相应的记录时对应字段为零值。
func (r *Runner) financialsFreshness(ctx context.Context) (lastSuccess, lastAttempt, runningSince time.Time, err error) {
	var row struct {
		LastSuccess  *time.Time
		LastAttempt  *time.Time
		RunningSince *time.Time
	}
	// "成功但处理了 0 只股票"的记录（新库还没同步股票列表时点的同步）不算数，否则空库会被当成新鲜数据
	if err = r.DB.WithContext(ctx).Raw(`
		SELECT max(finished_at) FILTER (WHERE status = 'success' AND COALESCE((detail->>'stocks')::bigint, 0) > 0) AS last_success,
		       max(finished_at) FILTER (WHERE status <> 'running') AS last_attempt,
		       max(started_at) FILTER (WHERE status = 'running') AS running_since
		FROM sync_runs WHERE kind = 'financials'`).Scan(&row).Error; err != nil {
		return time.Time{}, time.Time{}, time.Time{}, fmt.Errorf("查财务同步记录: %w", err)
	}
	if row.LastSuccess != nil {
		lastSuccess = *row.LastSuccess
	}
	if row.LastAttempt != nil {
		lastAttempt = *row.LastAttempt
	}
	if row.RunningSince != nil {
		runningSince = *row.RunningSince
	}
	return lastSuccess, lastAttempt, runningSince, nil
}

// SyncFinancialsIfStale 财务数据过期了才刷新：最近一次成功同步距今超过 staleDays 天（或从没成功过）就全量同步一次，
// 返回是否执行了。财务数据没有别的定时任务——财报季过后不重新同步，估值 / 成长类策略就一直用着上一期的财报
// （2026-12-07 发现库里停在半年报，三季报出来一个多月都没进来）。
//
// 最近 financialsRetryGap 内试过（成功或失败）的不再自动重试，免得数据源不通时每几小时撞一次、运行状态页全是失败记录；
// 有任务在进行中也不重复起（桌面版手动点的同步可能还在跑），但"进行中"超过 financialsRunningTTL 的当作进程被杀留下的死记录。
func (r *Runner) SyncFinancialsIfStale(ctx context.Context, staleDays int) (bool, error) {
	_, started, err := r.Financials(nil).runIf(ctx, func() (bool, error) {
		return r.financialsDue(ctx, staleDays)
	})
	return started, err
}

func (r *Runner) financialsDue(ctx context.Context, staleDays int) (bool, error) {
	if staleDays <= 0 {
		staleDays = 30
	}
	lastSuccess, lastAttempt, runningSince, err := r.financialsFreshness(ctx)
	if err != nil {
		return false, err
	}
	now := r.now()
	if !lastSuccess.IsZero() && now.Sub(lastSuccess) < time.Duration(staleDays)*24*time.Hour {
		return false, nil
	}
	if (!lastAttempt.IsZero() && now.Sub(lastAttempt) < financialsRetryGap) ||
		(!runningSince.IsZero() && now.Sub(runningSince) < financialsRunningTTL) {
		return false, nil
	}
	var ready bool
	err = r.DB.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM stocks WHERE NOT delisted)").Scan(&ready).Error
	return ready, err
}
