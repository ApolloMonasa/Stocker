package sync

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// factorUpdate 待回写的某日复权因子。
type factorUpdate struct {
	Code string
	Adj  float64
}

// adjState 链式推导复权因子时，每只股票"上一根 K 线"的状态。
type adjState struct {
	Close float64
	Adj   float64
}

// nextAdj 相邻两日的复权因子：adj(t) = adj(prev) × close(prev) / pre_close(t)。
//
// pre_close 是除权后口径的昨收，close(prev)/pre_close(t) 恰好补上了分红送股造成的价格缺口，
// 因此按它链式得到的因子与后复权因子等价（只差常数基准），且不依赖任何一家的后复权价——
// 多源混用时后复权基准不一致、拼接后因子跳变的问题（见 docs/data-conventions.md 第 1 节）由此规避。
// 昨收缺失或价格异常时无法推导，返回 ok=false；该股票首个入库交易日锚定为 1。
func nextAdj(prev adjState, hasPrev bool, preClose float64) (float64, bool) {
	if preClose <= 0 {
		return 0, false
	}
	if !hasPrev || prev.Close <= 0 || prev.Adj <= 0 {
		return 1, true
	}
	return prev.Adj * prev.Close / preClose, true
}

// DailyByDate 按交易日拉取全市场日线（Tushare daily，含昨收）并重算复权因子。
//
// 一天约 2 次请求即可覆盖全市场，远快于逐股增量；因子按 nextAdj 逐日链式推导：
//   - beg 为空：从已入库最后交易日的次一交易日补到最新（日常增量；失败可直接重跑续传）
//   - beg 显式给出：从该日起重算。要让整段历史口径一致，应从库里最早的交易日开始跑
func (r *Runner) DailyByDate(beg, end string) Task {
	return r.task(taskKey{kind: "bars_by_date", beg: beg, end: end}, func(ctx context.Context) (any, error) {
		dp, ok := r.Src.(adapter.DailyByDateSource)
		if !ok {
			return nil, fmt.Errorf("当前数据源不支持按日行情（需配置 TUSHARE_TOKEN）")
		}
		if end == "" {
			end = r.now().Format(time.DateOnly)
		}
		if beg == "" {
			last, err := r.lastCoveredDay(ctx, end)
			if err != nil {
				return nil, err
			}
			if last == "" {
				beg = r.backfillBeg() // 空库：按冷启动回填起点
			} else {
				if err := r.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
					Where("is_open = true AND date > ? AND date <= ?", last, end).
					Order("date ASC").Limit(1).Pluck("date", &beg).Error; err != nil {
					return nil, err
				}
				if beg == "" {
					return map[string]any{"days": 0, "rows": 0, "message": "行情已是最新（截至 " + last + "）"}, nil
				}
			}
		}
		var dates []string
		if err := r.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
			Where("is_open = true AND date >= ? AND date <= ?", beg, end).
			Order("date ASC").Pluck("date", &dates).Error; err != nil {
			return nil, err
		}
		if len(dates) == 0 {
			var hasCalendar bool
			if err := r.DB.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM trade_calendar WHERE is_open AND date <= ?)", end).Scan(&hasCalendar).Error; err != nil {
				return nil, err
			}
			if !hasCalendar {
				return nil, fmt.Errorf("交易日历为空，请先同步指数与日历")
			}
			return map[string]any{"days": 0, "rows": 0, "message": "区间内无交易日"}, nil
		}

		// 链式起点：每只股票在起始日之前最后一根 K 线的收盘与因子
		prev, err := r.lastBarsBefore(ctx, dates[0])
		if err != nil {
			return nil, err
		}
		start := time.Now()
		days, rowsTotal, factorRows := 0, 0, 0
		for i, d := range dates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			rows, err := dp.DailyByDate(ctx, d)
			if err != nil {
				return nil, fmt.Errorf("%s: %w（已完成 %d 天，重跑可续）", d, err, days)
			}
			if len(rows) == 0 {
				continue
			}
			bars := make([]database.DailyBar, 0, len(rows))
			for _, k := range rows {
				bars = append(bars, database.DailyBar{
					StockCode: k.Code, TradeDate: k.Date,
					Open: k.Open, High: k.High, Low: k.Low, Close: k.Close,
					Volume: k.Volume, Amount: k.Amount, PreClose: k.PreClose,
				})
			}
			factors := make([]factorUpdate, 0, len(rows))
			for _, k := range rows {
				state, hasPrev := prev[k.Code]
				adj, ok := nextAdj(state, hasPrev, k.PreClose)
				if !ok {
					continue // 昨收缺失：不动该行因子
				}
				prev[k.Code] = adjState{Close: k.Close, Adj: adj}
				factors = append(factors, factorUpdate{Code: k.Code, Adj: adj})
			}
			// 断点是“最后一整个入库交易日”。日线与因子一起提交，避免退出时只写了日线，
			// 重启却从次日开始沿用未完成的因子。
			if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "stock_code"}, {Name: "trade_date"}},
					DoUpdates: clause.AssignmentColumns([]string{"open", "high", "low", "close", "volume", "amount", "pre_close"}),
				}).CreateInBatches(bars, 2000).Error; err != nil {
					return err
				}
				return updateFactorsOnDate(tx, d, factors)
			}); err != nil {
				return nil, err
			}
			days++
			rowsTotal += len(rows)
			factorRows += len(factors)
			if days%20 == 0 || days == 1 {
				r.progress(ctx, i+1, len(dates), "个交易日")
				r.Log.Info("bars by date progress", "date", d, "days", days, "total_days", len(dates),
					"rows", rowsTotal, "elapsed", time.Since(start).Round(time.Second))
			}
		}
		return map[string]any{
			"days": days, "total_days": len(dates), "rows": rowsTotal, "factor_rows": factorRows,
			"from": dates[0], "to": dates[len(dates)-1], "elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}

// 逐股冷启动中断后，可能只有前几只股票有今天的行情。切换到按日同步时，
// 不能拿这些股票的最大日期当作全市场断点。历史分母只算当时已上市的在市股票。
func (r *Runner) lastCoveredDay(ctx context.Context, end string) (string, error) {
	var last string
	err := r.DB.WithContext(ctx).Raw(`
		WITH days AS (
			SELECT trade_date, count(*) AS n FROM daily_bars
			WHERE trade_date <= ? AND close > 0 GROUP BY trade_date
		)
		SELECT trade_date FROM days
		WHERE n * 10 >= 9 * (SELECT count(*) FROM stocks WHERE NOT delisted AND list_date <= days.trade_date)
		ORDER BY trade_date DESC LIMIT 1`, end).Scan(&last).Error
	return last, err
}

// lastBarsBefore 每只股票在 date 之前最后一根 K 线的收盘与因子（链式起点）。
func (r *Runner) lastBarsBefore(ctx context.Context, date string) (map[string]adjState, error) {
	var rows []struct {
		StockCode string
		Close     float64
		AdjFactor float64
	}
	err := r.DB.WithContext(ctx).Raw(`
		SELECT DISTINCT ON (stock_code) stock_code, close, adj_factor
		FROM daily_bars WHERE trade_date < ? ORDER BY stock_code, trade_date DESC`, date).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]adjState, len(rows))
	for _, b := range rows {
		out[b.StockCode] = adjState{Close: b.Close, Adj: b.AdjFactor}
	}
	return out, nil
}

// updateFactorsOnDate 批量回写某日的复权因子：UPDATE ... FROM (VALUES ...)，每批 800 行。
func updateFactorsOnDate(tx *gorm.DB, date string, factors []factorUpdate) error {
	for lo := 0; lo < len(factors); lo += 800 {
		hi := min(lo+800, len(factors))
		var sb strings.Builder
		args := make([]any, 0, (hi-lo)*2+1)
		sb.WriteString("UPDATE daily_bars d SET adj_factor = v.f FROM (VALUES ")
		for j := lo; j < hi; j++ {
			if j > lo {
				sb.WriteString(",")
			}
			args = append(args, factors[j].Code, factors[j].Adj)
			sb.WriteString("(?::varchar, ?::float8)")
		}
		args = append(args, date)
		sb.WriteString(") AS v(code, f) WHERE d.stock_code = v.code AND d.trade_date = ?")
		if err := tx.Exec(sb.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}
