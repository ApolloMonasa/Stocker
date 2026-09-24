package sync

import (
	"context"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// SyncIndexes 全量刷新指数日线并重建交易日历（以上证指数为日历源，见口径文档第 4 节）。
func (r *Runner) SyncIndexes(ctx context.Context) error {
	return r.run(ctx, "indexes", func(ctx context.Context) (any, error) {
		indexes := []string{adapter.IndexSSE, adapter.IndexCSI300}
		counts := map[string]int{}
		var sseDates []string

		for _, idx := range indexes {
			rows, err := r.Src.IndexKlines(ctx, idx, "", "")
			if err != nil {
				return nil, err
			}
			bars := make([]database.IndexBar, 0, len(rows))
			for _, k := range rows {
				bars = append(bars, database.IndexBar{
					IndexCode: idx,
					TradeDate: k.Date,
					Open:      k.Open,
					High:      k.High,
					Low:       k.Low,
					Close:     k.Close,
					Volume:    k.Volume,
					Amount:    k.Amount,
				})
				if idx == adapter.IndexSSE {
					sseDates = append(sseDates, k.Date)
				}
			}
			if err := r.DB.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "index_code"}, {Name: "trade_date"}},
				DoUpdates: clause.AssignmentColumns([]string{"open", "high", "low", "close", "volume", "amount"}),
			}).CreateInBatches(bars, 500).Error; err != nil {
				return nil, err
			}
			counts[idx] = len(bars)
		}

		if err := r.rebuildCalendar(ctx, sseDates); err != nil {
			return nil, err
		}
		return map[string]any{"index_bars": counts, "calendar_source": adapter.IndexSSE}, nil
	})
}

// rebuildCalendar 以上证指数出现过的日期为交易日，补齐区间内非交易日。
func (r *Runner) rebuildCalendar(ctx context.Context, openDates []string) error {
	if len(openDates) == 0 {
		return nil
	}
	open := make(map[string]bool, len(openDates))
	for _, d := range openDates {
		open[d] = true
	}
	first, _ := time.ParseInLocation("2006-01-02", openDates[0], time.Local)
	last, _ := time.ParseInLocation("2006-01-02", openDates[len(openDates)-1], time.Local)

	var cal []database.TradeCalendar
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		ds := d.Format("2006-01-02")
		cal = append(cal, database.TradeCalendar{Date: ds, IsOpen: open[ds]})
	}
	return r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "date"}},
		DoUpdates: clause.AssignmentColumns([]string{"is_open"}),
	}).CreateInBatches(cal, 500).Error
}

// IsTradeDay 查询交易日历（含当天）。
func (r *Runner) IsTradeDay(ctx context.Context, date string) bool {
	var cal database.TradeCalendar
	err := r.DB.WithContext(ctx).Where("date = ?", date).First(&cal).Error
	return err == nil && cal.IsOpen
}

// LatestTradeOnOrBefore 最近一个 <= date 的交易日（用于推荐生成的数据截止日）。
func (r *Runner) LatestTradeOnOrBefore(ctx context.Context, date string) (string, error) {
	var cal database.TradeCalendar
	err := r.DB.WithContext(ctx).
		Where("is_open = true AND date <= ?", date).
		Order("date DESC").First(&cal).Error
	return cal.Date, err
}
