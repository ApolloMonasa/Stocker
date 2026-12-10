package sync

import (
	"context"
	"fmt"
	"strings"
	"time"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// FactorsByDate 按交易日拉取全市场当日复权因子（Tushare adj_factor 免费档
// 1 次/分钟的唯一可行用法：单次调用返回全市场当日值）。
// 适用：日常增量（每天 1~2 次调用）与历史慢补（约 2 次/分钟 × 交易日数）。
// codes 范围外另需注意：beg/end 为 YYYY-MM-DD，end 空 = 至今。
func (r *Runner) FactorsByDate(beg, end string) Task {
	return r.task(taskKey{kind: "factors_by_date", beg: beg, end: end}, func(ctx context.Context) (any, error) {
		dp, ok := r.Src.(adapter.AdjFactorByDateSource)
		if !ok {
			return nil, fmt.Errorf("当前数据源不支持按日因子（需 TUSHARE_TOKEN）")
		}
		if end == "" {
			end = time.Now().Format("2006-01-02")
		}
		var dates []string
		if err := r.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
			Where("is_open = true AND date >= ? AND date <= ?", beg, end).
			Order("date ASC").Pluck("date", &dates).Error; err != nil {
			return nil, err
		}
		if len(dates) == 0 {
			return nil, fmt.Errorf("区间内无交易日")
		}

		daysDone, rowsTotal, consecutiveFails := 0, 0, 0
		start := time.Now()
		for i, d := range dates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			factors, err := dp.AdjFactorsByDate(ctx, d)
			if err != nil {
				consecutiveFails++
				r.Log.Warn("day factors failed", "date", d, "error", err)
				if consecutiveFails >= 5 {
					return nil, fmt.Errorf("按日因子连续 %d 天失败，熔断中止（重跑可续，已完成 %d 天）", consecutiveFails, daysDone)
				}
				continue
			}
			consecutiveFails = 0
			daysDone++
			rowsTotal += len(factors)

			// 批量 UPDATE：UPDATE daily_bars SET adj_factor = v.f FROM (VALUES ...) v(code, f)
			codes := make([]string, 0, len(factors))
			for code := range factors {
				codes = append(codes, code)
			}
			for lo := 0; lo < len(codes); lo += 800 {
				hi := lo + 800
				if hi > len(codes) {
					hi = len(codes)
				}
				var sb strings.Builder
				args := make([]any, 0, (hi-lo)*2+1)
				sb.WriteString("UPDATE daily_bars d SET adj_factor = v.f FROM (VALUES ")
				for j := lo; j < hi; j++ {
					if j > lo {
						sb.WriteString(",")
					}
					code := codes[j]
					args = append(args, code, factors[code])
					sb.WriteString("(?::varchar, ?::float8)")
				}
				args = append(args, d)
				sb.WriteString(") AS v(code, f) WHERE d.stock_code = v.code AND d.trade_date = ?")
				if err := r.DB.WithContext(ctx).Exec(sb.String(), args...).Error; err != nil {
					r.Log.Warn("day factors update failed", "date", d, "error", err)
				}
			}
			if (i+1)%30 == 0 {
				r.Log.Info("day factors progress", "days", daysDone, "total_days", len(dates),
					"rows", rowsTotal, "elapsed", time.Since(start).Round(time.Minute))
			}
		}
		return map[string]any{
			"days": daysDone, "total_days": len(dates), "factor_rows": rowsTotal,
			"elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}
