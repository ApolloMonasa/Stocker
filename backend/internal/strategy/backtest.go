package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"stocker/backend/internal/strategy/ml"
	"stocker/backend/pkg/database"
)

// BacktestParams 周度调仓回测参数。
type BacktestParams struct {
	StartDate string
	EndDate   string
	TopN      int
	FeeBps    float64 // 单边费率（万分之）
	StrategyCode string // multi_factor（默认）| logreg | gbdt（walk-forward）
}

// EquityPoint 每日净值。
type EquityPoint struct {
	Date      string
	Strategy  float64
	Benchmark float64
}

// BacktestResult 回测输出（净值起始为 1）。
type BacktestResult struct {
	OK              bool
	Message         string
	Curve           []EquityPoint
	TotalReturn     float64 // 百分数
	AnnualReturn    float64
	MaxDrawdown     float64 // 正数
	WinRate         float64 // 周度胜率 0~1
	BenchmarkReturn float64
	Sharpe          float64 // 年化夏普（周收益年化，扣 rf）
}

// btStock 回测用个股序列（前复权、以个股最新因子为锚；收益比率与锚无关）。
type btStock struct {
	code   string
	dates  []string
	closes []float64
	opens  []float64
	amount []float64
	adj    []float64
	idxOf  map[string]int
}

// RunBacktestNow 周度多因子回测：每周最后交易日收盘后打分（公告日对齐），
// 次日开盘等权调仓（口径与实盘推荐一致，见 docs/data-conventions.md 第 3 节）。
func (s *Server) RunBacktestNow(ctx context.Context, p BacktestParams) (*BacktestResult, error) {
	if p.FeeBps <= 0 {
		p.FeeBps = s.Cfg.FeeBps
	}
	strategyCode := p.StrategyCode
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	isML := strategyCode == "logreg" || strategyCode == "gbdt"
	end := p.EndDate
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}

	// 策略参数（权重 / TopN 兜底 / ML 超参）取自 strategies 表注册值
	var st database.Strategy
	_ = s.DB.WithContext(ctx).Where("code = ?", strategyCode).First(&st).Error
	params := defaultMFParams(json.RawMessage(st.Params))
	hyper := parseMLHyper(json.RawMessage(st.Params))
	if p.TopN > 0 {
		params.TopN = p.TopN
	}

	// 1. 加载区间行情（含前置窗口，供 60 日动量/波动率与池过滤使用；
	//    ML 需要 2.5 年训练窗口 + 400 日缓冲）
	cutoffDays := 400
	if isML {
		cutoffDays = 1400
	}
	cutoff := dateMinusDays(p.StartDate, cutoffDays)
	type barRow struct {
		StockCode string
		TradeDate string
		Open      float64
		Close     float64
		Amount    float64
		AdjFactor float64
	}
	rows, err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select("stock_code", "trade_date", "open", "close", "amount", "adj_factor").
		Where("trade_date >= ? AND trade_date <= ?", cutoff, end).
		Order("stock_code, trade_date").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stocks := make(map[string]*btStock)
	var stocksList []*btStock
	var cur *btStock
	var lastAdj float64
	flush := func() {
		if cur == nil || len(cur.dates) == 0 {
			return
		}
		if lastAdj <= 0 {
			lastAdj = 1
		}
		for i := range cur.closes {
			cur.closes[i] *= cur.adj[i] / lastAdj
			cur.opens[i] *= cur.adj[i] / lastAdj
		}
		cur.idxOf = make(map[string]int, len(cur.dates))
		for i, d := range cur.dates {
			cur.idxOf[d] = i
		}
		stocksList = append(stocksList, cur)
	}
	for rows.Next() {
		var b barRow
		if err := s.DB.ScanRows(rows, &b); err != nil {
			return nil, err
		}
		if cur == nil || cur.code != b.StockCode {
			flush()
			cur = &btStock{code: b.StockCode,
				dates: []string{}, closes: []float64{}, opens: []float64{}, amount: []float64{},
				adj: []float64{}}
			stocks[b.StockCode] = cur
		}
		cur.dates = append(cur.dates, b.TradeDate)
		cur.closes = append(cur.closes, b.Close)
		cur.opens = append(cur.opens, b.Open)
		cur.amount = append(cur.amount, b.Amount)
		cur.adj = append(cur.adj, b.AdjFactor)
		lastAdj = b.AdjFactor
	}
	flush()

	if len(stocksList) == 0 {
		return &BacktestResult{OK: false, Message: "区间内无行情数据（先回填日线）"}, nil
	}

	// 股票基础信息
	var stockInfos []database.Stock
	if err := s.DB.WithContext(ctx).Find(&stockInfos).Error; err != nil {
		return nil, err
	}
	infoOf := make(map[string]database.Stock, len(stockInfos))
	for _, si := range stockInfos {
		infoOf[si.Code] = si
	}

	// 财务（公告日对齐）
	var fins []database.FinancialMetric
	if err := s.DB.WithContext(ctx).Find(&fins).Error; err != nil {
		return nil, err
	}
	reports := make(map[string][]Report)
	for _, f := range fins {
		reports[f.StockCode] = append(reports[f.StockCode], Report{
			Period: f.ReportPeriod, Announce: f.AnnounceDate, EPS: f.EPS, BPS: f.BPS,
			ROE: f.ROE, RevYoY: f.RevenueYoY, ProfYoY: f.ProfitYoY, GMargin: f.GrossMargin,
		})
	}

	// 交易日与决策日（每周最后一个交易日）
	var openDates []string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date <= ?", p.StartDate, end).
		Order("date ASC").Pluck("date", &openDates).Error; err != nil {
		return nil, err
	}
	if len(openDates) < 30 {
		return &BacktestResult{OK: false, Message: "交易日历不足（先同步指数）"}, nil
	}
	decisionDates := lastOfDayWeek(openDates)

	// 基准（沪深300）
	var bench []database.IndexBar
	if err := s.DB.WithContext(ctx).
		Where("index_code = ? AND trade_date BETWEEN ? AND ?", "000300", p.StartDate, end).
		Order("trade_date ASC").Find(&bench).Error; err != nil {
		return nil, err
	}
	if len(bench) == 0 {
		return &BacktestResult{OK: false, Message: "沪深300 数据缺失（先同步指数）"}, nil
	}
	benchOf := make(map[string]float64, len(bench))
	for _, b := range bench {
		benchOf[b.TradeDate] = b.Close
	}

	// 2. 模拟
	fee := p.FeeBps / 10000

	holdings := map[string]float64{} // 每股持仓（份额）
	cash := 1.0
	nextDecisions := make(map[string]bool) // 次日执行调仓的日期集合
	for _, d := range decisionDates {
		if nd, ok := nextTradeDate(openDates, d); ok {
			nextDecisions[nd] = true
		}
	}
	// 预计算每周组合
	portfolios := make(map[string][]string) // 执行日 -> 持仓代码
	if isML {
		mlPorts, err := s.mlBacktestPortfolios(ctx, stocksList, infoOf, reports,
			openDates, decisionDates, end, strategyCode, params, hyper)
		if err != nil {
			return nil, err
		}
		portfolios = mlPorts
	} else {
		for _, d := range decisionDates {
			nd, ok := nextTradeDate(openDates, d)
			if !ok || nd > end {
				continue
			}
			portfolios[nd] = s.backtestPick(stocksList, infoOf, reports, d, params)
		}
	}

	var curve []EquityPoint
	peak := math.Inf(-1)
	maxDD := 0.0
	var weekStartNAV float64
	weekWins, weeks := 0, 0
	bench0 := 0.0

	for _, d := range openDates {
		// 当日净值
		nav := cash
		for code, h := range holdings {
			if st := stocks[code]; st != nil {
				if i, ok := st.idxOf[d]; ok {
					nav += h * st.closes[i]
				}
			}
		}
		if weekStartNAV == 0 {
			weekStartNAV, bench0 = nav, benchOf[d]
		}

		// 调仓：以当日开盘价执行（停牌持仓无法卖出，原样保留）
		if picks, ok := portfolios[d]; ok && len(picks) > 0 {
			for code, h := range holdings {
				st := stocks[code]
				if st == nil {
					continue
				}
				if i, ok := st.idxOf[d]; ok && st.opens[i] > 0 {
					cash += h * st.opens[i] * (1 - fee)
					delete(holdings, code)
				}
			}
			per := cash / float64(len(picks))
			bought := 0.0
			for _, code := range picks {
				st := stocks[code]
				if st == nil {
					continue
				}
				i, ok := st.idxOf[d]
				if !ok || st.opens[i] <= 0 {
					continue
				}
				q := per * (1 - fee) / st.opens[i]
				holdings[code] += q
				bought += q * st.opens[i]
			}
			cash -= bought
			// 重算当调仓后净值（开盘时点近似）
			nav = cash
			for code, h := range holdings {
				if st := stocks[code]; st != nil {
					if i, ok := st.idxOf[d]; ok {
						nav += h * st.closes[i]
					}
				}
			}
			// 周度胜率统计
			if weekStartNAV > 0 {
				weeks++
				if nav > weekStartNAV {
					weekWins++
				}
				weekStartNAV = nav
			}
		}

		benchNAV := 1.0
		if bench0 > 0 && benchOf[d] > 0 {
			benchNAV = benchOf[d] / bench0
		}
		curve = append(curve, EquityPoint{Date: d, Strategy: nav, Benchmark: benchNAV})
		if nav > peak {
			peak = nav
		}
		if dd := (peak - nav) / peak; dd > maxDD {
			maxDD = dd
		}
	}

	if len(curve) < 30 {
		return &BacktestResult{OK: false, Message: "回测区间数据不足"}, nil
	}
	final := curve[len(curve)-1]
	days := float64(len(curve))
	years := days / 244.0
	totalRet := (final.Strategy - 1) * 100
	annual := (math.Pow(final.Strategy, 1/years) - 1) * 100
	if final.Strategy <= 0 || math.IsInf(annual, 0) {
		annual = math.NaN()
	}
	return &BacktestResult{
		OK:              true,
		Curve:           curve,
		TotalReturn:     totalRet,
		AnnualReturn:    annual,
		MaxDrawdown:     maxDD * 100,
		WinRate:         float64(weekWins) / float64(weeks),
		BenchmarkReturn: (final.Benchmark - 1) * 100,
		Sharpe:          weeklySharpe(curve, s.Cfg.RFAnnual),
	}, nil
}

// weeklySharpe 净值曲线按 ISO 周重采样 → 周收益 → 年化夏普（(均值-rf周)/标准差 × √52）。
func weeklySharpe(curve []EquityPoint, rfAnnual float64) float64 {
	var rets []float64
	prevWeekNav, lastNav := 0.0, 0.0
	lastWk := ""
	for _, pt := range curve {
		wk := isoWeekOf(pt.Date)
		if wk != lastWk && lastWk != "" && prevWeekNav > 0 {
			rets = append(rets, lastNav/prevWeekNav-1)
			prevWeekNav = lastNav
		} else if prevWeekNav <= 0 {
			prevWeekNav = pt.Strategy
		}
		lastWk, lastNav = wk, pt.Strategy
	}
	if lastWk != "" && prevWeekNav > 0 && lastNav > 0 {
		rets = append(rets, lastNav/prevWeekNav-1)
	}
	n := len(rets)
	if n < 4 {
		return math.NaN()
	}
	mean := 0.0
	for _, r := range rets {
		mean += r
	}
	mean /= float64(n)
	var ss float64
	for _, r := range rets {
		ss += (r - mean) * (r - mean)
	}
	sd := math.Sqrt(ss / float64(n-1))
	if sd <= 1e-12 {
		return math.NaN()
	}
	return (mean - rfAnnual/52) / sd * math.Sqrt(52)
}

// backtestPick 决策日打分选股（数据切片到决策日，防前视）。
func (s *Server) backtestPick(stocksList []*btStock, infoOf map[string]database.Stock,
	reports map[string][]Report, date string, params MFParams) []string {

	series := make(map[string]*StockSeries, len(stocksList))
	for _, st := range stocksList {
		// 二分找 <= date 的最后索引
		lo, hi := 0, len(st.dates)
		for lo < hi {
			mid := (lo + hi) / 2
			if st.dates[mid] <= date {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		n := lo
		if n < 130 {
			continue
		}
		ss := &StockSeries{
			Dates:  st.dates[:n:n],
			Closes: st.closes[:n:n],
			Amount: st.amount[:n:n],
		}
		ss.Stock = infoOf[st.code]
		if ss.Stock.Code == "" {
			ss.Stock.Code = st.code
		}
		series[st.code] = ss
	}
	selected := s.ScoreMultiFactor(series, reports, date, params)
	out := make([]string, 0, len(selected))
	for _, c := range selected {
		out = append(out, c.Code)
	}
	return out
}

// lastOfDayWeek 每个自然周（ISO 周）的最后一个交易日。
func lastOfDayWeek(openDates []string) []string {
	var out []string
	var lastWeek, lastDate string
	for _, d := range openDates {
		t, err := time.ParseInLocation("2006-01-02", d, time.Local)
		if err != nil {
			continue
		}
		y, w := t.ISOWeek()
		wk := fmt.Sprintf("%d-W%02d", y, w)
		if wk != lastWeek && lastWeek != "" {
			out = append(out, lastDate)
		}
		lastWeek, lastDate = wk, d
	}
	if lastDate != "" {
		out = append(out, lastDate)
	}
	sort.Strings(out)
	return out
}

// mlBacktestPortfolios ML 策略的 walk-forward 回测持仓：
// 每 retrainEvery 周用"严格早于当周"的样本重训（时间序列 85/15 切分做早停），
// 中间周复用最近模型；每周按模型概率排序取 TopN + 行业限额。
// GBDT 为控制时长，树数上限 150（可在 strategies.params 调 n_trees）。
func (s *Server) mlBacktestPortfolios(ctx context.Context, stocksList []*btStock, infoOf map[string]database.Stock,
	reports map[string][]Report, openDates, decisionDates []string, end, algo string,
	params MFParams, hyper mlHyperParams) (map[string][]string, error) {

	series := make(map[string]*StockSeries, len(stocksList))
	for _, st := range stocksList {
		if len(st.dates) < 130 {
			continue
		}
		ss := &StockSeries{Dates: st.dates, Closes: st.closes, Amount: st.amount}
		ss.Stock = infoOf[st.code]
		if ss.Stock.Code == "" {
			ss.Stock.Code = st.code
		}
		series[st.code] = ss
	}
	// 基准收盘（训练窗口全程）
	benchClose := make(map[string]float64)
	var idxBars []database.IndexBar
	earliest := decisionDates[0]
	if len(stocksList) > 0 && len(stocksList[0].dates) > 0 {
		earliest = minStr(earliest, stocksList[0].dates[0])
	}
	if err := s.DB.WithContext(ctx).
		Where("index_code = ? AND trade_date >= ?", adapterIndexCSI300, earliest).
		Order("trade_date ASC").Find(&idxBars).Error; err != nil {
		return nil, err
	}
	for _, b := range idxBars {
		benchClose[b.TradeDate] = b.Close
	}

	featuresByDate := s.buildWeekFeatures(series, reports, decisionDates, openDates, benchClose)

	// 有序决策周（仅保留有特征的）
	type wfWeek struct {
		date string
		wf   *weekFeatures
	}
	var wfs []wfWeek
	for _, d := range decisionDates {
		if wf := featuresByDate[d]; wf != nil && len(wf.Codes) > 0 {
			wfs = append(wfs, wfWeek{d, wf})
		}
	}
	if len(wfs) == 0 {
		return nil, fmt.Errorf("ML 回测：无可用截面")
	}

	retrainEvery := hyper.RetrainEvery
	if retrainEvery <= 0 {
		retrainEvery = 13
	}
	topN := params.TopN
	if topN <= 0 {
		topN = s.Cfg.DefaultTopN
	}
	capI := params.IndustryCap
	if capI <= 0 {
		capI = s.Cfg.IndustryCap
	}

	var predict func([]float64) float64
	nextRetrain := 0
	var flatX [][]float64
	var flatY []float64
	flattenedUpTo := 0 // 已吸收进训练集的周数（不含当周）

	portfolios := make(map[string][]string, len(wfs))
	for wi, w := range wfs {
		if wi >= nextRetrain {
			// 吸收 [flattenedUpTo, wi) 周的样本（标签已可知）
			for j := flattenedUpTo; j < wi; j++ {
				for k, y := range wfs[j].wf.Y {
					if y >= 0 {
						flatX = append(flatX, wfs[j].wf.X[k])
						flatY = append(flatY, y)
					}
				}
			}
			flattenedUpTo = wi
			if len(flatX) >= 5000 {
				var err error
				predict, err = trainMLForBacktest(algo, flatX, flatY, hyper)
				if err != nil {
					return nil, err
				}
				nextRetrain = wi + retrainEvery
			} else {
				nextRetrain = wi + 1 // 冷启动样本不足，下周再试
			}
		}
		if predict == nil {
			continue
		}
		execDate, ok := nextTradeDate(openDates, w.date)
		if !ok || execDate > end {
			continue
		}
		portfolios[execDate] = mlPickTopN(w.wf, predict, topN, capI)
	}
	return portfolios, nil
}

// trainMLForBacktest walk-forward 单次训练（时间序列后 15% 行做早停验证）。
func trainMLForBacktest(algo string, X [][]float64, Y []float64, hyper mlHyperParams) (func([]float64) float64, error) {
	valStart := len(Y) * 85 / 100
	if valStart <= 0 || valStart >= len(Y) {
		return nil, fmt.Errorf("ML 回测训练样本不足（%d 行）", len(Y))
	}
	trX, trY, vX, vY := X[:valStart], Y[:valStart], X[valStart:], Y[valStart:]
	switch algo {
	case "logreg":
		m := ml.TrainLogistic(trX, trY, vX, vY, hyper.Epochs, hyper.LR, hyper.L2, 42)
		return m.PredictProb, nil
	case "gbdt":
		cfg := ml.DefaultGBDTConfig()
		cfg.NTrees, cfg.MaxDepth, cfg.MinLeaf = hyper.NTrees, hyper.MaxDepth, hyper.MinLeaf
		cfg.LR, cfg.Subsample, cfg.Colsample = hyper.LR, hyper.Subsample, hyper.Colsample
		if cfg.NTrees > 150 {
			cfg.NTrees = 150 // 回测时长控制
		}
		m := ml.TrainGBDT(cfg, mlFeatureNames, trX, trY, vX, vY)
		return m.PredictProb, nil
	}
	return nil, fmt.Errorf("未知 ML 算法: %s", algo)
}

// mlPickTopN 按模型概率排序取 TopN + 行业限额。
func mlPickTopN(wf *weekFeatures, predict func([]float64) float64, topN, industryCap int) []string {
	type scored struct {
		idx int
		p   float64
	}
	ss := make([]scored, len(wf.Codes))
	for i := range wf.Codes {
		ss[i] = scored{i, predict(wf.X[i])}
	}
	sort.Slice(ss, func(a, b int) bool { return ss[a].p > ss[b].p })
	industryCount := make(map[string]int)
	out := make([]string, 0, topN)
	for _, v := range ss {
		if len(out) >= topN {
			break
		}
		ind := wf.Inds[v.idx]
		if industryCount[ind] >= industryCap {
			continue
		}
		industryCount[ind]++
		out = append(out, wf.Codes[v.idx])
	}
	return out
}

func minStr(a, b string) string {
	if a < b {
		return a
	}
	return b
}
