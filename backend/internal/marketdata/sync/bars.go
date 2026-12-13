package sync

import (
	"context"
	"fmt"
	"maps"
	"time"

	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// backfillBeg 冷启动回填的起始日期。
func (r *Runner) backfillBeg() string {
	return r.now().AddDate(-r.Cfg.HistoryYears, 0, 0).Format(time.DateOnly)
}

// DailyBarsBackfill 冷启动全量回填：分批、断点续抓（已有数据的股票跳过）。
// codes 为空时处理全部未退市股票。
func (r *Runner) DailyBarsBackfill(codes []string) Task {
	return r.task(taskKey{kind: "daily_bars_backfill", codes: codeScope(codes)}, func(ctx context.Context) (any, error) {
		stocks, err := r.loadStocks(ctx, codes)
		if err != nil {
			return nil, err
		}
		// 断点续抓：一次性取出已有日线的股票集合
		var doneSet map[string]bool
		if len(codes) == 0 {
			doneSet, err = r.stocksHavingBars(ctx)
			if err != nil {
				return nil, err
			}
		}

		beg := r.backfillBeg()
		done, failed, totalRows := 0, 0, 0
		consecutiveFails := 0
		start := time.Now()

		// 阶段一：raw K线全量入库（新浪即可独力完成）
		var rawDone []database.Stock
		for i, s := range stocks {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if doneSet[s.Code] {
				done++
				continue
			}
			n, err := r.fetchAndStoreRaw(ctx, s, beg, "")
			if err != nil {
				failed++
				consecutiveFails++
				r.Log.Warn("backfill raw failed", "code", s.Code, "error", err)
				if consecutiveFails >= 20 {
					return nil, fmt.Errorf("raw 阶段连续 %d 只失败，疑似数据源限流，熔断中止（重跑可续）", consecutiveFails)
				}
			} else {
				done++
				totalRows += n
				consecutiveFails = 0
				rawDone = append(rawDone, s)
			}
			if (i+1)%max(1, r.Cfg.SyncBatchSize) == 0 {
				r.Log.Info("backfill raw progress",
					"done", done, "failed", failed, "total", len(stocks),
					"rows", totalRows, "elapsed", time.Since(start).Round(time.Second))
			}
		}

		// 阶段二：复权因子回填（仅腾讯/东财提供 hfq；连续失败熔断跳过，重跑可补）
		factorDone, factorFailed, factorRows, factorFails := 0, 0, 0, 0
		for i, s := range rawDone {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			n, err := r.refreshFactors(ctx, s, beg, "")
			if err != nil {
				factorFailed++
				factorFails++
				r.Log.Warn("backfill factor failed", "code", s.Code, "error", err)
				if factorFails >= 20 {
					r.Log.Warn("factor stage circuit-break", "failed", factorFailed,
						"hint", "后复权源限流，剩余股票因子待重跑补齐")
					break
				}
			} else {
				factorDone++
				factorRows += n
				factorFails = 0
			}
			if (i+1)%max(1, r.Cfg.SyncBatchSize) == 0 {
				r.Log.Info("backfill factor progress",
					"done", factorDone, "failed", factorFailed, "total", len(rawDone), "rows", factorRows)
			}
		}
		return map[string]any{
			"stocks": len(stocks), "done": done, "failed": failed,
			"rows": totalRows, "elapsed_sec": time.Since(start).Seconds(),
			"factor_done": factorDone, "factor_failed": factorFailed, "factor_rows": factorRows,
		}, nil
	})
}

// DailyBarsIncremental 日常增量：从每只股票最后入库日补到最新。
// 覆盖漏抓补数——每次从最后交易日重拉，窗口内的缺口自动补齐。
func (r *Runner) DailyBarsIncremental(codes []string) Task {
	return r.task(taskKey{kind: "daily_bars_incremental", codes: codeScope(codes)}, func(ctx context.Context) (any, error) {
		stocks, err := r.loadStocks(ctx, codes)
		if err != nil {
			return nil, err
		}
		// 配置了 Tushare 且未限定股票范围时，优先走按日全市场：每天约 2 次请求，
		// 且复权因子按昨收链式重算（不受多源后复权基准不一致的影响）。失败再回退逐股增量。
		if _, ok := r.Src.(adapter.DailyByDateSource); ok && len(codes) == 0 {
			if child, _, err := r.DailyByDate("", "").runIf(ctx, nil); err == nil {
				detail := maps.Clone(child.detail.(map[string]any))
				detail["via"] = "bars_by_date"
				return detail, nil
			} else {
				r.Log.Warn("bars by date failed, fallback to per-stock incremental", "error", err)
			}
		}
		lastDates, err := r.lastBarDates(ctx)
		if err != nil {
			return nil, err
		}

		done, failed, upserted, consecutiveFails, factorFailed := 0, 0, 0, 0, 0
		start := time.Now()
		for i, s := range stocks {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			beg := lastDates[s.Code]
			if beg == "" {
				beg = r.backfillBeg() // 无数据的新股票按回填处理
			}
			n, err := r.fetchAndStoreRaw(ctx, s, beg, "")
			if err != nil {
				failed++
				consecutiveFails++
				r.Log.Warn("incremental raw failed", "code", s.Code, "error", err)
				if consecutiveFails >= 20 {
					return nil, fmt.Errorf("raw 阶段连续 %d 只失败，疑似数据源限流，熔断中止（重跑可续）", consecutiveFails)
				}
				continue
			}
			done++
			upserted += n
			consecutiveFails = 0
			if n > 0 {
				if fn, ferr := r.refreshFactors(ctx, s, beg, ""); ferr != nil {
					factorFailed++
					r.Log.Warn("incremental factor failed", "code", s.Code, "error", ferr)
				} else {
					upserted += fn
				}
			}
			if (i+1)%max(1, r.Cfg.SyncBatchSize) == 0 || i == 0 {
				r.progress(ctx, i+1, len(stocks), "只股票")
				r.Log.Info("incremental progress",
					"done", done, "failed", failed, "total", len(stocks),
					"rows", upserted, "elapsed", time.Since(start).Round(time.Second))
			}
		}
		if done == 0 || (upserted == 0 && len(lastDates) == 0) {
			return nil, fmt.Errorf("没有获取到可用的股票行情，请检查数据源后重试")
		}
		return map[string]any{
			"stocks": len(stocks), "done": done, "failed": failed, "factor_failed": factorFailed,
			"rows": upserted, "elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}

// fetchAndStoreRaw 抓取原始K线入库（因子独立阶段，见 refreshFactors）。
// 两阶段设计：raw 可由新浪独力提供，后复权因子目前仅腾讯/东财——拆开后
// 任一源限流不阻塞另一阶段；因子未补的行 adj_factor 保持默认 1，后续补齐。
func (r *Runner) fetchAndStoreRaw(ctx context.Context, s database.Stock, beg, end string) (int, error) {
	market := MarketByCode(s.Code)
	raw, err := r.Src.StockKlines(ctx, market, s.Code, beg, end)
	if err != nil {
		return 0, fmt.Errorf("raw klines: %w", err)
	}
	if len(raw) == 0 {
		return 0, nil
	}
	bars := make([]database.DailyBar, 0, len(raw))
	for _, k := range raw {
		bars = append(bars, database.DailyBar{
			StockCode: s.Code,
			TradeDate: k.Date,
			Open:      k.Open,
			High:      k.High,
			Low:       k.Low,
			Close:     k.Close,
			Volume:    k.Volume,
			Amount:    k.Amount,
		})
	}
	err = r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "stock_code"}, {Name: "trade_date"}},
		DoUpdates: clause.AssignmentColumns([]string{"open", "high", "low", "close", "volume", "amount"}),
	}).CreateInBatches(bars, 500).Error
	return len(bars), err
}

// refreshFactors 回填区间内日线的复权因子。
// 因子来源优先级：数据源直接提供（Tushare adj_factor，口径一致）→
// hfq/raw 收盘比值推导（口径文档第 1 节，历史因子永不漂移）。
func (r *Runner) refreshFactors(ctx context.Context, s database.Stock, beg, end string) (int, error) {
	if beg == "" {
		return 0, nil
	}
	market := MarketByCode(s.Code)

	// 区间内的不复权收盘（两种来源都需要）；end 为空表示至今（不能拼进 SQL，空串永假）
	type barRow struct {
		TradeDate string
		Close     float64
	}
	q := r.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("trade_date, close").
		Where("stock_code = ? AND trade_date >= ?", s.Code, beg)
	if end != "" {
		q = q.Where("trade_date <= ?", end)
	}
	var bars []barRow
	if err := q.Find(&bars).Error; err != nil {
		return 0, err
	}
	if len(bars) == 0 {
		return 0, nil
	}

	factors := map[string]float64{}
	if ap, ok := r.Src.(adapter.AdjFactorSource); ok {
		if f, err := ap.AdjFactors(ctx, market, s.Code, beg, end); err == nil {
			factors = f
		} else {
			r.Log.Warn("direct adj_factor failed, fallback to hfq derivation", "code", s.Code, "error", err)
		}
	}
	if len(factors) == 0 {
		hfq, err := r.Src.StockHfqCloses(ctx, market, s.Code, beg, end)
		if err != nil {
			return 0, fmt.Errorf("hfq closes: %w", err)
		}
		for _, b := range bars {
			if h, ok := hfq[b.TradeDate]; ok && b.Close > 0 && h > 0 {
				factors[b.TradeDate] = h / b.Close
			}
		}
	}

	updates := make([]database.DailyBar, 0, len(bars))
	for _, b := range bars {
		f, ok := factors[b.TradeDate]
		if !ok || f <= 0 {
			continue
		}
		updates = append(updates, database.DailyBar{
			StockCode: s.Code, TradeDate: b.TradeDate, AdjFactor: f,
		})
	}
	if len(updates) == 0 {
		return 0, nil
	}
	err := r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "stock_code"}, {Name: "trade_date"}},
		DoUpdates: clause.AssignmentColumns([]string{"adj_factor"}),
	}).CreateInBatches(updates, 500).Error
	return len(updates), err
}

// loadStocks 加载目标股票。codes 为空时取全部未退市股票。
func (r *Runner) loadStocks(ctx context.Context, codes []string) ([]database.Stock, error) {
	q := r.DB.WithContext(ctx).Where("delisted = false")
	if len(codes) > 0 {
		q = q.Where("code IN ?", codes)
	}
	var stocks []database.Stock
	err := q.Order("code").Find(&stocks).Error
	if err == nil && len(stocks) == 0 {
		return nil, fmt.Errorf("找不到可用股票，请先同步股票列表并检查股票代码")
	}
	return stocks, err
}

// stocksHavingBars 已有日线数据的股票集合（断点续抓依据）。
func (r *Runner) stocksHavingBars(ctx context.Context) (map[string]bool, error) {
	var codes []string
	err := r.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Distinct().Pluck("stock_code", &codes).Error
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(codes))
	for _, c := range codes {
		set[c] = true
	}
	return set, nil
}

// lastBarDates 每只股票最后入库交易日。
func (r *Runner) lastBarDates(ctx context.Context) (map[string]string, error) {
	type row struct {
		StockCode string
		LastDate  string
	}
	var rows []row
	err := r.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("stock_code, max(trade_date) AS last_date").
		Group("stock_code").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, len(rows))
	for _, r := range rows {
		m[r.StockCode] = r.LastDate
	}
	return m, nil
}

// Factors 全区间复权因子补齐（独立于回填/增量：因子源限流恢复后重跑）。
// codes 为空时处理全部有日线的股票。
func (r *Runner) Factors(codes []string) Task {
	return r.task(taskKey{kind: "factors_refresh", codes: codeScope(codes)}, func(ctx context.Context) (any, error) {
		if len(codes) == 0 {
			var err error
			codes, err = r.codesHavingBars(ctx)
			if err != nil {
				return nil, err
			}
		}
		beg := r.backfillBeg()
		done, failed, rows, consecutiveFails := 0, 0, 0, 0
		start := time.Now()
		for i, code := range codes {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s := database.Stock{Code: code}
			n, err := r.refreshFactors(ctx, s, beg, "")
			if err != nil {
				failed++
				consecutiveFails++
				r.Log.Warn("factors refresh failed", "code", code, "error", err)
				if consecutiveFails >= 20 {
					return nil, fmt.Errorf("因子源连续 %d 只失败，疑似仍被限流，稍后重跑（断点：已完成 %d 只）", consecutiveFails, done)
				}
				continue
			}
			done++
			rows += n
			consecutiveFails = 0
			if (i+1)%r.Cfg.SyncBatchSize == 0 {
				r.Log.Info("factors progress", "done", done, "failed", failed,
					"total", len(codes), "rows", rows, "elapsed", time.Since(start).Round(time.Second))
			}
		}
		return map[string]any{
			"stocks": len(codes), "done": done, "failed": failed,
			"rows": rows, "elapsed_sec": time.Since(start).Seconds(),
		}, nil
	})
}

// codesHavingBars 有日线数据的股票代码列表。
func (r *Runner) codesHavingBars(ctx context.Context) ([]string, error) {
	var codes []string
	err := r.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Distinct().Pluck("stock_code", &codes).Error
	return codes, err
}
