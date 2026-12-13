package sync

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// Indexes 全量刷新指数日线并重建交易日历（以上证指数为日历源，见口径文档第 4 节）。
func (r *Runner) Indexes() Task {
	return r.task(taskKey{kind: "indexes"}, func(ctx context.Context) (any, error) {
		indexes := []string{adapter.IndexSSE, adapter.IndexCSI300}
		counts := map[string]int{}
		var sseDates []string

		for _, idx := range indexes {
			rows, err := r.Src.IndexKlines(ctx, idx, "", "")
			if err != nil {
				return nil, err
			}
			if len(rows) == 0 {
				return nil, fmt.Errorf("指数 %s 未返回行情，请稍后重试「指数与日历」", idx)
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

		// 顺带刷新 ETF 标的池日线：与指数走同一个 K 线接口，择时 / 轮动 / 配置类策略靠它出信号。
		// 指数与日历此时已经更新成功，ETF 失败只记进明细，不让整个任务显示失败。
		detail := map[string]any{"index_bars": counts, "calendar_source": adapter.IndexSSE}
		etf, _, err := r.EtfBars().runIf(ctx, nil)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			r.Log.Warn("etf bars sync failed", "error", err)
			detail["etf_error"] = err.Error()
		} else {
			detail["etf_bars"] = etf.detail.(map[string]any)["rows"]
		}
		// 交易日历向后延伸（未来的开休市安排）：失败不影响指数与行情的同步，只记在明细里
		if n, err := r.extendTradeCalendar(ctx); err != nil {
			r.Log.Warn("trade calendar extend failed", "error", err)
			detail["calendar_error"] = err.Error()
		} else if n > 0 {
			detail["calendar_extended"] = n
		}
		return detail, nil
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
	if err == nil {
		return cal.IsOpen
	}
	// 日历还没覆盖这一天（没配 TUSHARE_TOKEN 时，由指数日线生成的日历只到最新行情日为止——交易日 17:00
	// 同步的时候"今天"这一行还不存在）：按工作日算。节假日多同步一次是空操作，把交易日当成休市跳过，
	// 当天的增量同步就永远不会执行。
	t, perr := time.ParseInLocation("2006-01-02", date, time.Local)
	return perr == nil && t.Weekday() >= time.Monday && t.Weekday() <= time.Friday
}

// extendTradeCalendar 把交易日历向后延伸到明年年底（Tushare 的 trade_cal 给出未来的开休市安排），返回新入库的天数。
//
// 为什么需要：由指数日线生成的日历只到最新行情日。于是"本周 / 本月之后还有没有交易日"无从判断——
// 周度策略的定时任务永远不会触发（"下一个交易日换周了吗"在日历末尾的答案永远是否），月度策略却每周都生成
// （"本月之后还有交易日吗"永远是没有）。只新增日历里还没有的日期，不改写由指数日线确定的历史。
// 没配 token、或已经延伸到位时静默返回 0。
func (r *Runner) extendTradeCalendar(ctx context.Context) (int, error) {
	cs, ok := r.Src.(adapter.TradeCalendarSource)
	if !ok {
		return 0, nil
	}
	var last string
	if err := r.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Select("COALESCE(MAX(date), '')").Scan(&last).Error; err != nil || last == "" {
		return 0, err
	}
	// 交易所年底才公布下一年的休市安排，所以目标是"明年年底"：到了新的一年目标随之后移，再取一次即可
	now := time.Now()
	end := time.Date(now.Year()+1, 12, 31, 0, 0, 0, 0, time.Local).Format("2006-01-02")
	if last >= end {
		return 0, nil
	}
	t, _ := time.ParseInLocation("2006-01-02", last, time.Local)
	beg := t.AddDate(0, 0, 1).Format("2006-01-02")
	rows, err := cs.TradeCalendar(ctx, beg, end)
	if err != nil {
		return 0, err
	}
	cal := make([]database.TradeCalendar, 0, len(rows))
	for _, d := range rows {
		if d.Date > last { // 只补日历里还没有的日期
			cal = append(cal, database.TradeCalendar{Date: d.Date, IsOpen: d.Open})
		}
	}
	if len(cal) == 0 {
		return 0, nil
	}
	// ON CONFLICT DO NOTHING：日历里已有的日期（包括并发写入的）保持不变。
	// 注意必须显式写 DoNothing——DoUpdates 留空时 gorm 生成的是 DO UPDATE SET "date"="date"，在 PostgreSQL 里报列名歧义
	if err := r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "date"}}, DoNothing: true,
	}).CreateInBatches(cal, 500).Error; err != nil {
		return 0, err
	}
	return len(cal), nil
}

// LatestTradeOnOrBefore 最近一个 <= date 的交易日（用于推荐生成的数据截止日）。
func (r *Runner) LatestTradeOnOrBefore(ctx context.Context, date string) (string, error) {
	var cal database.TradeCalendar
	err := r.DB.WithContext(ctx).
		Where("is_open = true AND date <= ?", date).
		Order("date DESC").First(&cal).Error
	return cal.Date, err
}
