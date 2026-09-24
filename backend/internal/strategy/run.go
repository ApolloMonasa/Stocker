package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"stocker/backend/pkg/database"
)

// loadSeries 加载截止日前约 400 个自然日的前复权序列（含复权换算）。
// 注：strategy 直接读行情表（共享库取舍，见 docs/data-conventions.md 与 AGENTS.md），
// 写入职责仍归 market-data。
func (s *Server) loadSeries(ctx context.Context, dataDate string) (map[string]*StockSeries, map[string][]Report, error) {
	return s.loadSeriesRange(ctx, dateMinusDays(dataDate, 400), dataDate)
}

// loadSeriesRange 加载 [cutoff, endDate] 的前复权序列。
func (s *Server) loadSeriesRange(ctx context.Context, cutoff, endDate string) (map[string]*StockSeries, map[string][]Report, error) {

	type barRow struct {
		StockCode string
		TradeDate string
		Close     float64
		Amount    float64
		AdjFactor float64
	}
	rows, err := s.DB.WithContext(ctx).
		Model(&database.DailyBar{}).
		Select("stock_code", "trade_date", "close", "amount", "adj_factor").
		Where("trade_date >= ? AND trade_date <= ?", cutoff, endDate).
		Order("stock_code, trade_date").Rows()
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	series := make(map[string]*StockSeries)
	var cur *StockSeries
	var lastFactor float64
	flush := func() {
		if cur == nil || len(cur.Closes) == 0 {
			return
		}
		if lastFactor <= 0 {
			lastFactor = 1
		}
		// 前复权换算：qfq = raw × adj / adj(latest)
		for i, c := range cur.Closes {
			cur.Closes[i] = c * cur.factors[i] / lastFactor
		}
		cur.factors = nil
	}
	for rows.Next() {
		var b barRow
		if err := s.DB.ScanRows(rows, &b); err != nil {
			return nil, nil, err
		}
		if cur == nil || cur.Stock.Code != b.StockCode {
			flush()
			cur = &StockSeries{Dates: []string{}, Closes: []float64{}, Amount: []float64{}}
			cur.Stock.Code = b.StockCode
			series[b.StockCode] = cur
		}
		cur.Dates = append(cur.Dates, b.TradeDate)
		cur.Closes = append(cur.Closes, b.Close)
		cur.Amount = append(cur.Amount, b.Amount)
		cur.factors = append(cur.factors, b.AdjFactor)
		lastFactor = b.AdjFactor
	}
	flush()

	// 股票基础信息合并
	var stocks []database.Stock
	if err := s.DB.WithContext(ctx).Find(&stocks).Error; err != nil {
		return nil, nil, err
	}
	for i := range stocks {
		if ss, ok := series[stocks[i].Code]; ok {
			ss.Stock = stocks[i]
		}
	}

	// 财务指标
	var fins []database.FinancialMetric
	if err := s.DB.WithContext(ctx).Find(&fins).Error; err != nil {
		return nil, nil, err
	}
	reports := make(map[string][]Report)
	for _, f := range fins {
		reports[f.StockCode] = append(reports[f.StockCode], Report{
			Period:   f.ReportPeriod,
			Announce: f.AnnounceDate,
			EPS:      f.EPS,
			BPS:      f.BPS,
			ROE:      f.ROE,
			RevYoY:   f.RevenueYoY,
			ProfYoY:  f.ProfitYoY,
			GMargin:  f.GrossMargin,
		})
	}
	return series, reports, nil
}

// RunResult 一次策略运行的结果摘要。
type RunResult struct {
	RunID       int64
	Week        string
	Recommended int
	DataDate    string
	Skipped     string // 已存在同周推荐时的说明
}

// RunStrategy 生成一周推荐（幂等：同策略同周已存在则直接返回）。
func (s *Server) RunStrategyInternal(ctx context.Context, strategyCode string) (*RunResult, error) {
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	var st database.Strategy
	if err := s.DB.WithContext(ctx).Where("code = ?", strategyCode).First(&st).Error; err != nil {
		return nil, fmt.Errorf("strategy %s: %w", strategyCode, err)
	}

	// 数据截止日 = 最近一个 <= 今天的交易日
	var dataDate string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date <= ?", time.Now().Format("2006-01-02")).
		Order("date DESC").Limit(1).Pluck("date", &dataDate).Error; err != nil || dataDate == "" {
		return nil, fmt.Errorf("trade calendar empty (先运行指数同步): %v", err)
	}

	t, _ := time.ParseInLocation("2006-01-02", dataDate, time.Local)
	isoYear, isoWeek := t.ISOWeek()
	week := fmt.Sprintf("%d-W%02d", isoYear, isoWeek)

	// 幂等检查
	var existing []database.Recommendation
	if err := s.DB.WithContext(ctx).
		Where("strategy_id = ? AND week = ?", st.ID, week).
		Find(&existing).Error; err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		var runID int64
		s.DB.WithContext(ctx).Model(&database.Recommendation{}).
			Where("strategy_id = ? AND week = ?", st.ID, week).Limit(1).Pluck("run_id", &runID)
		return &RunResult{RunID: runID, Week: week, Recommended: len(existing), DataDate: dataDate,
			Skipped: "本周推荐已存在"}, nil
	}

	run := database.StrategyRun{StrategyID: st.ID, Week: week, Status: "running", StartedAt: time.Now()}
	if err := s.DB.WithContext(ctx).Create(&run).Error; err != nil {
		return nil, err
	}
	log := s.Log.With("run_id", run.ID, "week", week)

	finish := func(detail map[string]any, runErr error) {
		status := "success"
		if runErr != nil {
			status = "failed"
			detail = map[string]any{"error": runErr.Error()}
			log.Error("strategy run failed", "error", runErr)
		}
		patch := map[string]any{"status": status, "finished_at": time.Now()}
		if b, e := json.Marshal(detail); e == nil {
			patch["detail"] = string(b)
		}
		if err := s.DB.Model(&database.StrategyRun{}).Where("id = ?", run.ID).Updates(patch).Error; err != nil {
			log.Warn("update run failed", "error", err)
		}
	}

	var selected []Candidate
	var mlMeta *mlTrainMeta
	if st.Code == "logreg" || st.Code == "gbdt" {
		var err error
		selected, mlMeta, err = s.RunMLStrategy(ctx, st.Code, week, dataDate, json.RawMessage(st.Params))
		if err != nil {
			finish(nil, err)
			return nil, err
		}
	} else { // multi_factor 及未来扩展
		series, reports, err := s.loadSeries(ctx, dataDate)
		if err != nil {
			finish(nil, err)
			return nil, err
		}
		params := defaultMFParams(json.RawMessage(st.Params))
		selected = s.ScoreMultiFactor(series, reports, dataDate, params)
	}

	// buy_price 留 0：下一交易日开盘（前复权）由绩效跟踪任务回填（口径文档第 3 节）
	for i := range selected {
		rec := database.Recommendation{
			RunID:      run.ID,
			StrategyID: st.ID,
			Week:       week,
			StockCode:  selected[i].Code,
			Score:      selected[i].Score,
			Factors:    fmtFactorJSON(selected[i].Factors),
			PriceAtRec: selected[i].PriceAtRec,
		}
		if err := s.DB.WithContext(ctx).Create(&rec).Error; err != nil {
			finish(nil, err)
			return nil, err
		}
	}

	detail := map[string]any{
		"data_date": dataDate, "selected": len(selected),
	}
	if mlMeta != nil {
		detail["ml"] = mlMeta
	}
	finish(detail, nil)
	log.Info("strategy run finished", "selected", len(selected), "algo", st.Code)

	return &RunResult{RunID: run.ID, Week: week, Recommended: len(selected), DataDate: dataDate}, nil
}
