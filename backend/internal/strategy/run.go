package strategy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/serviceauth"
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
	today := s.now().In(shanghai).Format(time.DateOnly)
	date, err := s.recentReadyDate(ctx, today)
	if err != nil || date != "" {
		return date, err
	}
	// 最近 30 天没有日线（很久没同步的库）：退回库里最新的一天
	var last string
	if err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).Where("trade_date <= ?", today).Select("COALESCE(MAX(trade_date), '')").Scan(&last).Error; err != nil {
		return "", err
	}
	if last == "" {
		return "", fmt.Errorf("日线行情为空（先回填日线）")
	}
	return last, nil
}

// 补上周名单时也要独立检查上周收盘覆盖率，不能用本周已经到齐的日线代替。
func (s *Server) recentReadyDate(ctx context.Context, through string) (string, error) {
	var rows []struct {
		TradeDate string
		N         int64
	}
	if err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("trade_date, COUNT(*) AS n").
		Where("trade_date >= ? AND trade_date <= ?", dateMinusDays(through, 30), through).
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
	return "", nil
}

// weekOf 日期所在的 ISO 周（2026-W49）。
func weekOf(date string) string {
	t, _ := time.ParseInLocation("2006-01-02", date, time.Local)
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// 周度选股统一按北京时间收盘。服务运行在其他时区时也使用相同的决策日。
var shanghai = time.FixedZone("Asia/Shanghai", 8*60*60)

type weeklyDecision struct {
	week, date, today string
	closed            bool
}

func (s *Server) currentWeeklyDecision(ctx context.Context) (weeklyDecision, error) {
	now := s.now().In(shanghai)
	today := now.Format(time.DateOnly)
	date, err := s.weeklyDecisionDate(ctx, now)
	return weeklyDecision{week: weekOf(today), date: date, today: today,
		closed: date != "" && (date < today || (date == today && now.Hour() >= 15))}, err
}

func (d weeklyDecision) waitReason(dataDate string) string {
	switch {
	case d.date == "":
		return "本周休市，本周没有周度推荐"
	case !d.closed:
		return fmt.Sprintf("本周最后一个交易日（%s）尚未收盘", d.date)
	case dataDate != d.date:
		return fmt.Sprintf("本周最后一个交易日（%s）的收盘行情尚未到齐，当前日线截至 %s", d.date, dataDate)
	default:
		return ""
	}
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

	if st.Rebalance != RebalanceMonthly {
		decision, err := s.currentWeeklyDecision(ctx)
		if err != nil {
			return nil, err
		}
		if reason := decision.waitReason(dataDate); reason != "" {
			return s.runPreviousWeek(ctx, &st, decision, dataDate, reason)
		}
	}
	db := s.DB.WithContext(ctx)
	if existing, err := existingList(db, &st, week, dataDate); err != nil || existing != nil {
		return existing, err
	}

	// 月度调仓策略：只在每月最后一个交易日生成，平时返回最近一期
	if st.Rebalance == RebalanceMonthly && !s.IsLastTradeDayOfMonth(ctx, dataDate) {
		var lastWeek string
		s.DB.WithContext(ctx).Model(&database.Recommendation{}).
			Where("strategy_id = ?", st.ID).Order("week DESC").Limit(1).Pluck("week", &lastWeek)
		n, _ := s.weekRecommendCount(ctx, st.ID, lastWeek)
		return &RunResult{Week: lastWeek, Recommended: n, DataDate: dataDate,
			Skipped: fmt.Sprintf("%s 为月度调仓策略，只在每月最后一个交易日生成（下次：%s）", st.Name, s.nextMonthEndDate(ctx, dataDate))}, nil
	}

	return s.generateList(ctx, &st, dataDate)
}

// 手动运行和初始化可以补上周，定时任务仍只发布本期。上周缺行情时不能继续向前借用更早的收盘价。
func (s *Server) runPreviousWeek(ctx context.Context, st *database.Strategy, current weeklyDecision, latest, reason string) (*RunResult, error) {
	today, _ := time.ParseInLocation(time.DateOnly, current.today, shanghai)
	date, err := s.weeklyDecisionDate(ctx, today.AddDate(0, 0, -7))
	if err != nil {
		return nil, err
	}
	skip := func(msg string) (*RunResult, error) {
		return &RunResult{Week: current.week, DataDate: latest, Skipped: reason + "。" + msg}, nil
	}
	if date == "" {
		return skip("上周没有交易日，无法补算")
	}
	// 日历没同步时 weeklyDecisionDate 会按工作日推测周五。未确认的日期不能发布正式历史。
	var open int64
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).Where("date = ? AND is_open", date).Count(&open).Error; err != nil {
		return nil, err
	}
	if open == 0 {
		return skip("上周的交易日历尚未同步，请先同步指数与日历")
	}
	week := weekOf(date)
	result, err := existingList(s.DB.WithContext(ctx), st, week, date)
	if err != nil {
		return nil, err
	}
	if result == nil {
		ready, err := s.recentReadyDate(ctx, date)
		if err != nil {
			return nil, err
		}
		if ready != date {
			return skip(fmt.Sprintf("上周 %s 的收盘行情尚未到齐，请先同步股票日线", date))
		}
		result, err = s.generateList(ctx, st, date)
		if err != nil {
			return nil, err
		}
	}
	if result.Skipped != "" {
		result.Skipped = fmt.Sprintf("%s。已沿用上周 %s 收盘的名单（%d 只）", reason, date, result.Recommended)
		return result, nil
	}
	note := fmt.Sprintf("已按上周 %s 收盘行情补算，推荐 %d 只", date, result.Recommended)
	if result.Note != "" {
		note += "。" + result.Note
	}
	// 补算时买入基准日可能已经过去，直接沿用每日跟踪的收益口径。
	if result.Recommended > 0 && latest > date {
		if _, err := s.TrackRecommendationsNow(ctx); err != nil {
			s.Log.Warn("track backfilled recommendations", "run_id", result.RunID, "error", err)
			note += "。收益待下次跟踪更新"
		}
	}
	result.Note = note
	return result, nil
}

func (s *Server) generateList(ctx context.Context, st *database.Strategy, dataDate string) (*RunResult, error) {
	series, reports, err := s.loadSeriesForRun(ctx, st.Code, dataDate)
	if err != nil {
		return nil, err
	}
	return s.runStockStrategy(ctx, st, StockStrategyByCode(st.Code), series, reports, dataDate, weekOf(dataDate))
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

// 已发布的周度名单必须来自本周决策日；旧版本可能留下同周早些时候的运行。
func existingList(db *gorm.DB, st *database.Strategy, week, date string) (*RunResult, error) {
	var saved struct {
		RunID int64
		Count int
	}
	q := db.Model(&database.Recommendation{}).
		Select("COALESCE(MAX(run_id), 0) AS run_id, COUNT(*) AS count").
		Where("recommendations.strategy_id = ? AND recommendations.week = ?", st.ID, week)
	if st.Rebalance != RebalanceMonthly {
		q = q.Joins("JOIN strategy_runs r ON r.id = recommendations.run_id").
			Where("r.status = 'success' AND r.detail->>'data_date' = ?", date)
	}
	if err := q.Scan(&saved).Error; err != nil || saved.RunID == 0 {
		return nil, err
	}
	return &RunResult{RunID: saved.RunID, Week: week, Recommended: saved.Count, DataDate: date, Skipped: "本周推荐已存在"}, nil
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
	log := s.Log.With("actor", serviceauth.Actor(ctx), "run_id", run.ID, "week", week, "strategy", st.Code)

	fail := func(runErr error) (*RunResult, error) {
		log.Error("strategy run failed", "error", runErr)
		detail, _ := json.Marshal(map[string]string{"error": runErr.Error()})
		if err := s.DB.Model(&run).Updates(map[string]any{
			"status": "failed", "finished_at": time.Now(), "detail": string(detail),
		}).Error; err != nil {
			log.Warn("update run failed", "error", err)
		}
		return nil, runErr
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
			return fail(err)
		}
		poolSize = -1 // ML 流程内部自行加载数据，池规模不在 detail 里重复统计
	case def != nil:
		var basics map[string]database.StockBasic
		if def.NeedsBasics {
			var bDate string
			var err error
			basics, bDate, err = s.latestBasicsOnOrBefore(ctx, dataDate)
			if err != nil {
				return fail(err)
			}
			if len(basics) == 0 {
				err := errors.New(s.basicsMissingMsg())
				return fail(err)
			}
			if !basicsFresh(bDate, dataDate) {
				msg := fmt.Sprintf("每日指标截面过旧：行情截至 %s，库里最新的截面是 %s（超过 %d 天）。"+
					"系统每半小时自动补一期，也可到「运行状态」页点「每日指标」", dataDate, bDate, basicsMaxStaleDays)
				return fail(errors.New(msg))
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
	recs := make([]database.Recommendation, 0, len(selected))
	for i := range selected {
		recs = append(recs, database.Recommendation{
			RunID:      run.ID,
			StrategyID: st.ID,
			Week:       week,
			StockCode:  selected[i].Code,
			Score:      selected[i].Score,
			Factors:    fmtFactorJSON(selected[i].Factors),
			PriceAtRec: selected[i].PriceAtRec,
		})
	}
	detail["pool"], detail["selected"] = poolSize, len(selected)
	if mlMeta != nil {
		detail["ml"] = mlMeta
	}
	payload, err := json.Marshal(detail)
	if err != nil {
		return fail(err)
	}
	res := &RunResult{RunID: run.ID, Week: week, Recommended: len(recs), DataDate: dataDate, Note: note}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 手动与定时可以同时算分，发布时按策略串行。读者只会看到完整的一期。
		if err := tx.Exec("SELECT id FROM strategies WHERE id = ? FOR UPDATE", st.ID).Error; err != nil {
			return err
		}
		existing, err := existingList(tx, st, week, dataDate)
		if err != nil {
			return err
		}
		if existing != nil {
			res = existing
			return tx.Delete(&run).Error // 另一入口已经发布，复用它的运行记录
		}
		if st.Rebalance != RebalanceMonthly {
			if err := tx.Where("strategy_id = ? AND week = ?", st.ID, week).Delete(&database.Recommendation{}).Error; err != nil {
				return err
			}
		}
		if len(recs) > 0 {
			if err := tx.CreateInBatches(recs, 200).Error; err != nil {
				return err
			}
		}
		return tx.Model(&run).Updates(map[string]any{
			"status": "success", "finished_at": time.Now(), "detail": string(payload),
		}).Error
	})
	if err != nil {
		return fail(err)
	}
	log.Info("strategy run finished", "selected", res.Recommended, "algo", st.Code)
	return res, nil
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
	decision, err := s.currentWeeklyDecision(ctx)
	if err != nil {
		return nil, err
	}
	if dataDate < decision.today && (decision.today == decision.date || s.IsLastTradeDayOfMonth(ctx, decision.today)) {
		msg := fmt.Sprintf("今天是决策日，但行情还没同步到今天（日线截至 %s），请在收盘行情到齐后运行", dataDate)
		s.Log.Warn("decision day but today's bars are not ready", "data_date", dataDate)
		return []RunResult{{Week: decision.week, DataDate: dataDate, Skipped: msg}}, nil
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
	weeklyReady := decision.waitReason(dataDate) == ""
	lastOfMonth := s.IsLastTradeDayOfMonth(ctx, dataDate)
	for _, st := range sts {
		def := StockStrategyByCode(st.Code)
		if IsMLStrategy(st.Code) || (def != nil && !def.Scheduled) {
			continue
		}
		monthly := st.Rebalance == RebalanceMonthly
		if (monthly && !lastOfMonth) || (!monthly && !weeklyReady) {
			continue
		}
		existing, err := existingList(s.DB.WithContext(ctx), &st, week, dataDate)
		if err != nil {
			return nil, err
		}
		if existing != nil {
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
