package strategy

import (
	"context"
	"encoding/json"
	"errors"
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

// loadSeriesRange 加载 [cutoff, endDate] 的前复权序列（只有收盘价与成交额：因子模型与 ML 用）。
func (s *Server) loadSeriesRange(ctx context.Context, cutoff, endDate string) (map[string]*StockSeries, map[string][]Report, error) {
	return s.loadSeriesOpts(ctx, cutoff, endDate, false)
}

// loadSeriesOHLCV 同上，但带前复权开 / 高 / 低与成交量——均线、突破、MACD 等技术面策略需要。
func (s *Server) loadSeriesOHLCV(ctx context.Context, cutoff, endDate string) (map[string]*StockSeries, map[string][]Report, error) {
	return s.loadSeriesOpts(ctx, cutoff, endDate, true)
}

func (s *Server) loadSeriesOpts(ctx context.Context, cutoff, endDate string, ohlcv bool) (map[string]*StockSeries, map[string][]Report, error) {
	type barRow struct {
		StockCode string
		TradeDate string
		Open      float64
		High      float64
		Low       float64
		Close     float64
		Volume    float64
		Amount    float64
		AdjFactor float64
	}
	cols := "stock_code, trade_date, close, amount, adj_factor"
	if ohlcv {
		cols = "stock_code, trade_date, open, high, low, close, volume, amount, adj_factor"
	}
	rows, err := s.DB.WithContext(ctx).
		Model(&database.DailyBar{}).
		Select(cols).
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
			f := cur.factors[i] / lastFactor
			cur.Closes[i] = c * f
			if ohlcv {
				cur.Opens[i] *= f
				cur.Highs[i] *= f
				cur.Lows[i] *= f
			}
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
			if ohlcv {
				cur.Opens, cur.Highs, cur.Lows, cur.Vols = []float64{}, []float64{}, []float64{}, []float64{}
			}
			series[b.StockCode] = cur
		}
		cur.Dates = append(cur.Dates, b.TradeDate)
		cur.Closes = append(cur.Closes, b.Close)
		cur.Amount = append(cur.Amount, b.Amount)
		if ohlcv {
			cur.Opens = append(cur.Opens, b.Open)
			cur.Highs = append(cur.Highs, b.High)
			cur.Lows = append(cur.Lows, b.Low)
			cur.Vols = append(cur.Vols, b.Volume)
		}
		cur.factors = append(cur.factors, b.AdjFactor)
		lastFactor = b.AdjFactor
	}
	flush()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	reports, err := s.loadReports(ctx, series)
	return series, reports, err
}

// loadReports 合并股票基础信息到序列，并返回全部财务报告（code → 报告列表）。
func (s *Server) loadReports(ctx context.Context, series map[string]*StockSeries) (map[string][]Report, error) {
	var stocks []database.Stock
	if err := s.DB.WithContext(ctx).Find(&stocks).Error; err != nil {
		return nil, err
	}
	for i := range stocks {
		if ss, ok := series[stocks[i].Code]; ok {
			ss.Stock = stocks[i]
		}
	}
	var fins []database.FinancialMetric
	if err := s.DB.WithContext(ctx).Find(&fins).Error; err != nil {
		return nil, err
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
	return reports, nil
}

// RunResult 一次策略运行的结果摘要。
type RunResult struct {
	RunID       int64
	Week        string
	Recommended int
	DataDate    string
	Skipped     string // 已存在同周推荐、或未到调仓日时的说明
	Note        string // 正常跑完，但有要提醒的事（如每日指标用的是前几天的截面）
}

// dataReadyRatio 某个交易日的股票数达到前几个交易日的这个比例，才算"行情到齐了"。
const dataReadyRatio = 0.9

// latestDataDate 推荐生成的数据截止日：最近一个行情"基本到齐"的交易日（不晚于今天）。
//
// 不能直接取日历里今天之前的最后一个交易日。配了 token 后日历延伸到明年年底，交易日 0 点到收盘后同步完成之前，
// "今天"是交易日却没有今天的行情：拿它当截止日，股票池过滤（要求决策日当天有行情）会把整个池子滤空，推荐 0 只
// （2026-12-07 周一 0 点，连库测试当场抓到：小市值推荐 0 只）。所以要看日线实际到了哪一天：某个交易日的股票数
// 不到之前几天最大值的 90%，就当同步还没完成，再往前找一天——同步进行到一半时也不会拿半截行情去选股。
func (s *Server) latestDataDate(ctx context.Context) (string, error) {
	today := s.now().Format("2006-01-02")
	var rows []struct {
		TradeDate string
		N         int64
	}
	if err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("trade_date, COUNT(*) AS n").
		Where("trade_date >= ? AND trade_date <= ?", dateMinusDays(today, 30), today).
		Group("trade_date").Order("trade_date DESC").Scan(&rows).Error; err != nil {
		return "", err
	}
	for i, r := range rows {
		var prev int64 // 之前几个交易日里最多有多少只股票有行情
		for j := i + 1; j < len(rows) && j <= i+5; j++ {
			if rows[j].N > prev {
				prev = rows[j].N
			}
		}
		if prev == 0 || float64(r.N) >= dataReadyRatio*float64(prev) {
			return r.TradeDate, nil
		}
	}
	// 最近 30 天没有日线（很久没同步的库）：退回库里最新的一天
	var last string
	if err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&last).Error; err != nil {
		return "", err
	}
	if last == "" {
		return "", fmt.Errorf("日线行情为空（先回填日线）")
	}
	return last, nil
}

// weekOf 日期所在的 ISO 周（2026-W49）。
func weekOf(date string) string {
	t, _ := time.ParseInLocation("2006-01-02", date, time.Local)
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// RunStrategyInternal 生成一期推荐（幂等：同策略同周已存在则直接返回）。
//
// 按策略类型分发：ML 策略走训练流程；社区选股策略按注册表的规则打分；
// 其余（multi_factor）走多因子等权。月度调仓策略只在每月最后一个交易日生成。
func (s *Server) RunStrategyInternal(ctx context.Context, strategyCode string) (*RunResult, error) {
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	var st database.Strategy
	if err := s.DB.WithContext(ctx).Where("code = ?", strategyCode).First(&st).Error; err != nil {
		return nil, fmt.Errorf("strategy %s: %w", strategyCode, err)
	}
	switch st.Kind {
	case "etf":
		return nil, fmt.Errorf("%s 是 ETF 策略，按日出信号、不生成周度推荐（见「ETF 策略」页）", st.Name)
	case "event":
		return nil, fmt.Errorf("%s 只提供当日名单与回测，不生成推荐", st.Name)
	}

	dataDate, err := s.latestDataDate(ctx)
	if err != nil {
		return nil, err
	}
	week := weekOf(dataDate)

	// 幂等检查
	existing, err := s.weekRecommendCount(ctx, st.ID, week)
	if err != nil {
		return nil, err
	}
	if existing > 0 {
		var runID int64
		s.DB.WithContext(ctx).Model(&database.Recommendation{}).
			Where("strategy_id = ? AND week = ?", st.ID, week).Limit(1).Pluck("run_id", &runID)
		return &RunResult{RunID: runID, Week: week, Recommended: existing, DataDate: dataDate,
			Skipped: "本周推荐已存在"}, nil
	}

	// 月度调仓策略：只在每月最后一个交易日生成，平时返回最近一期
	if def := StockStrategyByCode(st.Code); def != nil && def.Rebalance == RebalanceMonthly &&
		!s.IsLastTradeDayOfMonth(ctx, dataDate) {
		var lastWeek string
		s.DB.WithContext(ctx).Model(&database.Recommendation{}).
			Where("strategy_id = ?", st.ID).Order("week DESC").Limit(1).Pluck("week", &lastWeek)
		n, _ := s.weekRecommendCount(ctx, st.ID, lastWeek)
		return &RunResult{Week: lastWeek, Recommended: n, DataDate: dataDate,
			Skipped: fmt.Sprintf("%s 为月度调仓策略，只在每月最后一个交易日生成（下次：%s）", st.Name, s.nextMonthEndDate(ctx, dataDate))}, nil
	}

	series, reports, err := s.loadSeriesForRun(ctx, st.Code, dataDate)
	if err != nil {
		return nil, err
	}
	return s.runStockStrategy(ctx, &st, StockStrategyByCode(st.Code), series, reports, dataDate, week)
}

// loadSeriesForRun 按策略决定是否加载开高低量：技术面策略需要，其余只取收盘价与成交额。
func (s *Server) loadSeriesForRun(ctx context.Context, code, dataDate string) (map[string]*StockSeries, map[string][]Report, error) {
	if def := StockStrategyByCode(code); def != nil && needsOHLCV(def.Code) {
		return s.loadSeriesOHLCV(ctx, dateMinusDays(dataDate, 400), dataDate)
	}
	return s.loadSeries(ctx, dataDate)
}

// needsOHLCV 策略是否用到开高低 / 成交量。
func needsOHLCV(code string) bool {
	switch code {
	case "ma_bull", "vol_breakout":
		return true
	}
	return false
}

func (s *Server) weekRecommendCount(ctx context.Context, strategyID int64, week string) (int, error) {
	if week == "" {
		return 0, nil
	}
	var n int64
	err := s.DB.WithContext(ctx).Model(&database.Recommendation{}).
		Where("strategy_id = ? AND week = ?", strategyID, week).Count(&n).Error
	return int(n), err
}

// nextMonthEndDate 下一个"每月最后一个交易日"（含 dataDate 当天）。
func (s *Server) nextMonthEndDate(ctx context.Context, dataDate string) string {
	t, _ := time.ParseInLocation("2006-01-02", dataDate, time.Local)
	var dates []string
	// 取接下来约 50 个自然日内的交易日，逐个判断是否当月最后一个
	s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date <= ?", dataDate, t.AddDate(0, 0, 50).Format("2006-01-02")).
		Order("date ASC").Pluck("date", &dates)
	for i, d := range dates {
		if i+1 < len(dates) && d[:7] != dates[i+1][:7] {
			return d
		}
	}
	return ""
}

// runStockStrategy 执行一次选股类策略并落库（run 记录 + recommendations）。
// series / reports 由调用方加载（批量运行时多个策略共用同一份数据）。
func (s *Server) runStockStrategy(ctx context.Context, st *database.Strategy, def *StockStrategyDef,
	series map[string]*StockSeries, reports map[string][]Report, dataDate, week string) (*RunResult, error) {
	run := database.StrategyRun{StrategyID: st.ID, Week: week, Status: "running", StartedAt: time.Now()}
	if err := s.DB.WithContext(ctx).Create(&run).Error; err != nil {
		return nil, err
	}
	log := s.Log.With("run_id", run.ID, "week", week, "strategy", st.Code)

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

	params := json.RawMessage(st.Params)
	var selected []Candidate
	var mlMeta *mlTrainMeta
	poolSize := 0
	note := ""
	detail := map[string]any{"data_date": dataDate}

	switch {
	case IsMLStrategy(st.Code):
		var err error
		selected, mlMeta, err = s.RunMLStrategy(ctx, st.Code, week, dataDate, params)
		if err != nil {
			finish(nil, err)
			return nil, err
		}
		poolSize = -1 // ML 流程内部自行加载数据，池规模不在 detail 里重复统计
	case def != nil:
		var basics map[string]database.StockBasic
		if def.NeedsBasics {
			var bDate string
			var err error
			basics, bDate, err = s.latestBasicsOnOrBefore(ctx, dataDate)
			if err != nil {
				finish(nil, err)
				return nil, err
			}
			if len(basics) == 0 {
				err := errors.New(s.basicsMissingMsg())
				finish(nil, err)
				return nil, err
			}
			if !basicsFresh(bDate, dataDate) {
				msg := fmt.Sprintf("每日指标截面过旧：行情截至 %s，库里最新的截面是 %s（超过 %d 天）。"+
					"系统每半小时自动补一期，也可到「运行状态」页点「每日指标」", dataDate, bDate, basicsMaxStaleDays)
				finish(nil, errors.New(msg))
				return nil, errors.New(msg)
			}
			detail["basics_date"] = bDate
			if bDate < dataDate {
				note = fmt.Sprintf("每日指标用的是 %s 的截面（%s 的还没同步到）", bDate, dataDate)
			}
		}
		sc := s.newScoreCtx(series, reports, dataDate, basics, params)
		poolSize = len(sc.fields.Pool)
		selected = scoreStock(def, sc, parseTopN(params))
	default: // multi_factor
		sc := s.newScoreCtxNoRank(series, reports, dataDate)
		poolSize = len(sc.fields.Pool)
		selected = s.ScoreMultiFactor(series, reports, dataDate, defaultMFParams(params))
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
	detail["pool"], detail["selected"] = poolSize, len(selected)
	if mlMeta != nil {
		detail["ml"] = mlMeta
	}
	finish(detail, nil)
	log.Info("strategy run finished", "selected", len(selected), "algo", st.Code)

	return &RunResult{RunID: run.ID, Week: week, Recommended: len(selected), DataDate: dataDate, Note: note}, nil
}

// newScoreCtxNoRank 只做股票池过滤、不算分位（等权多因子自己会算）。
func (s *Server) newScoreCtxNoRank(series map[string]*StockSeries, reports map[string][]Report, date string) *scoreCtx {
	pool := make(map[string]*StockSeries)
	for code, ss := range series {
		if s.passPoolFilter(ss, date) {
			pool[code] = ss
		}
	}
	return &scoreCtx{series: series, reports: reports, fields: &FactorFields{Pool: pool}, peMax: 20, pool: poolOf(pool)}
}

// RunDueStrategies 定时任务入口：对到期的选股类策略各生成一期推荐。
// 周度策略在其所在周的最后一个交易日运行，月度策略在每月最后一个交易日运行；
// 只跑注册表里标记为自动运行的策略（ML 训练耗分钟级，保持手动触发）。
// 同一批策略共用一次行情加载（带开高低量），返回每个策略的运行摘要。
func (s *Server) RunDueStrategies(ctx context.Context) ([]RunResult, error) {
	dataDate, err := s.latestDataDate(ctx)
	if err != nil {
		return nil, err
	}
	week := weekOf(dataDate)
	// 今天是决策日、行情却还没到齐：说不清楚就走了的话，这一期的推荐就悄无声息地没有了
	if today := s.now().Format("2006-01-02"); dataDate < today &&
		(s.IsLastTradeDayOfWeek(ctx, today) || s.IsLastTradeDayOfMonth(ctx, today)) {
		msg := fmt.Sprintf("今天是决策日，但行情还没同步到今天（日线截至 %s），本期推荐没有生成；同步完成后请在「运行状态」页手动运行", dataDate)
		s.Log.Warn("decision day but today's bars are not ready", "data_date", dataDate)
		return []RunResult{{Week: weekOf(today), DataDate: dataDate, Skipped: msg}}, nil
	}

	var sts []database.Strategy
	if err := s.DB.WithContext(ctx).Where("enabled = true AND kind = 'stock'").Order("id ASC").Find(&sts).Error; err != nil {
		return nil, err
	}
	type due struct {
		st  database.Strategy
		def *StockStrategyDef
	}
	var dues []due
	lastOfWeek := s.IsLastTradeDayOfWeek(ctx, dataDate)
	lastOfMonth := s.IsLastTradeDayOfMonth(ctx, dataDate)
	for _, st := range sts {
		def := StockStrategyByCode(st.Code)
		if IsMLStrategy(st.Code) || (def != nil && !def.Scheduled) {
			continue
		}
		monthly := def != nil && def.Rebalance == RebalanceMonthly
		if (monthly && !lastOfMonth) || (!monthly && !lastOfWeek) {
			continue
		}
		n, err := s.weekRecommendCount(ctx, st.ID, week)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			continue // 本周已生成
		}
		dues = append(dues, due{st, def})
	}
	out := make([]RunResult, 0, len(dues))
	if len(dues) == 0 {
		return out, nil
	}

	series, reports, err := s.loadSeriesOHLCV(ctx, dateMinusDays(dataDate, 400), dataDate)
	if err != nil {
		return nil, err
	}
	for _, d := range dues {
		res, err := s.runStockStrategy(ctx, &d.st, d.def, series, reports, dataDate, week)
		if err != nil {
			// 单个策略失败不中断其余策略；失败原因已写入该次 run 记录
			s.Log.Error("scheduled strategy run failed", "strategy", d.st.Code, "error", err)
			out = append(out, RunResult{Week: week, DataDate: dataDate, Skipped: "运行失败：" + err.Error()})
			continue
		}
		out = append(out, *res)
	}
	return out, nil
}
