package sync

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/pkg/database"
)

// SyncFinancials 抓取财务指标（含公告日）。codes 为空时处理全部未退市股票。
// 建议节奏：冷启动全量一次 + 每年财报季（4/8/10 月）增量刷新。
func (r *Runner) SyncFinancials(ctx context.Context, codes []string) error {
	return r.run(ctx, "financials", func(ctx context.Context) (any, error) {
		stocks, err := r.loadStocks(ctx, codes)
		if err != nil {
			return nil, err
		}

		// 近 12 期（三年）覆盖回测窗口；重复抓取靠 upsert 幂等
		const periods = 12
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
			if (i+1)%r.Cfg.SyncBatchSize == 0 {
				r.Log.Info("financials progress",
					"done", done, "failed", failed, "total", len(stocks),
					"rows", rowsTotal, "elapsed", time.Since(start).Round(time.Second))
			}
		}
		return map[string]any{
			"stocks": len(stocks), "done": done, "failed": failed,
			"rows": rowsTotal, "elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}
