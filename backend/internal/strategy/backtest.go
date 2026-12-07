package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"stocker/backend/internal/strategy/ml"
	"stocker/backend/pkg/database"
)

// BacktestParams 周度调仓回测参数。
type BacktestParams struct {
	StartDate    string
	EndDate      string
	TopN         int
	FeeBps       float64 // 单边费率（万分之）
	StrategyCode string  // multi_factor（默认）| logreg | gbdt（walk-forward）| 社区选股策略 | etf_* ETF 策略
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

	// PhaseReturns 仅「每 N 个交易日检查一次」的 ETF 策略：把检查日整体平移 0 ~ N-1 个交易日，
	// 各自的区间收益（百分数）。第 1 个与本回测相同（本系统的检查日历），其余说明结果对检查日起点的敏感度。
	PhaseReturns []float64

	// RandomReturns 「换一批股票」的对照：每个执行日从进入排序的全部候选里等概率随机抽取与实际持仓同样只数，
	// 重复 randomRuns 次的区间收益（百分数，升序）。只筛不排的策略（满足条件的有几百只、只买 10 只）结果主要取决于
	// 挑中哪几只；拿规则的结果与这个区间比，才知道单次回测的数字有多少来自选股规则、多少只是这段行情。
	// 只在选股类回测成功、且至少有一个执行日的候选多于持仓数时返回（见 randomPortfolioReturns）。
	RandomReturns []float64
	// RandomCandidates 每个执行日进入排序的候选平均有多少只：「几百只里挑 10 只」的那个"几百"。
	RandomCandidates int

	// BlockedBuys   调仓日开盘涨停（或停牌）买不进的笔数：这部分资金空置到下次调仓
	// DeferredSells 调仓日没能按期卖出的持仓数（停牌、开盘跌停；同一只只在第一次没卖掉时记一笔）：
	//               之后每个交易日开盘再试
	BlockedBuys   int
	DeferredSells int
}

// btStock 回测用个股序列（前复权、以个股最新因子为锚；收益比率与锚无关）。
type btStock struct {
	code   string
	dates  []string
	closes []float64
	opens  []float64
	amount []float64
	adj    []float64 // 不复权口径的复权因子（没有按 anchor 缩放）：把前复权价还原成不复权价时用
	pre    []float64 // 不复权昨收（交易所的除权参考价）；缺失为 0
	highs  []float64 // 前复权（技术面策略用）
	lows   []float64
	vols   []float64 // 成交量（股，原始）
	idxOf  map[string]int
	anchor float64 // 锚：加载窗口内最后一根 K 线的复权因子
	isST   bool    // 当前的 ST 标记（涨跌幅限制按 5% 算；历史上曾 ST 的无从得知）
}

// rawAt 把前复权价还原成不复权价。涨跌停价是交易所按不复权口径公布的，比较时两边必须同一种价。
func (st *btStock) rawAt(i int, px float64) float64 {
	if st.anchor <= 0 || i < 0 || i >= len(st.adj) || st.adj[i] <= 0 {
		return px
	}
	return px * st.anchor / st.adj[i]
}

// prevCloseAt 第 i 根 K 线的昨收（不复权、除权后口径），涨跌停价按它算。
// 优先用 pre_close；缺失时取前一根的收盘价，中间除权的话按复权因子的变化折算（与除权参考价一致）。
func (st *btStock) prevCloseAt(i int) float64 {
	if i < len(st.pre) && st.pre[i] > 0 {
		return st.pre[i]
	}
	if i > 0 && st.adj[i] > 0 {
		a := st.anchor
		if a <= 0 {
			a = 1
		}
		return st.closes[i-1] * a / st.adj[i]
	}
	return 0
}

// atLimitOpen 第 i 根 K 线是否开盘即封板：开盘价到了涨停价，买不进（一字板、T 字板都算——
// 开盘价上排着巨量封单，按开盘价成交的买单排不到）；开盘价到了跌停价，卖不出。
func (st *btStock) atLimitOpen(i int) (atUp, atDown bool) {
	pre := st.prevCloseAt(i)
	if pre <= 0 || st.opens[i] <= 0 {
		return false, false
	}
	open := st.rawAt(i, st.opens[i])
	pct := limitPctOf(st.code, st.isST)
	return open >= limitPrice(pre, pct, true)-0.005, open <= limitPrice(pre, pct, false)+0.005
}

// atOrBefore 不晚于 date 的最后一根 K 线的下标（一根都没有返回 -1）。
func (st *btStock) atOrBefore(date string) int {
	lo, hi := 0, len(st.dates)
	for lo < hi {
		mid := (lo + hi) / 2
		if st.dates[mid] <= date {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo - 1
}

// RunBacktestNow 选股类策略回测：决策日收盘后打分（公告日对齐），次日开盘等权调仓
// （口径与实盘推荐一致，见 docs/data-conventions.md 第 3 节）。
//
// 周度策略在每个自然周的最后一个交易日决策，月度策略在每月最后一个交易日决策；
// ETF 择时 / 轮动 / 配置类策略转 backtestEtf（日频信号、同一撮合口径）。
func (s *Server) RunBacktestNow(ctx context.Context, p BacktestParams) (*BacktestResult, error) {
	if p.FeeBps <= 0 {
		p.FeeBps = s.Cfg.FeeBps
	}
	strategyCode := p.StrategyCode
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	if EtfStrategyByCode(strategyCode) != nil {
		return s.backtestEtf(ctx, p)
	}
	isML := IsMLStrategy(strategyCode)
	def := StockStrategyByCode(strategyCode)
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
		High      float64
		Low       float64
		Close     float64
		Volume    float64
		Amount    float64
		AdjFactor float64
		PreClose  float64
	}
	needOHLCV := def != nil && needsOHLCV(def.Code)
	cols := "stock_code, trade_date, open, close, amount, adj_factor, pre_close"
	if needOHLCV {
		cols = "stock_code, trade_date, open, high, low, close, volume, amount, adj_factor, pre_close"
	}
	rows, err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Select(cols).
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
		cur.anchor = lastAdj
		for i := range cur.closes {
			f := cur.adj[i] / lastAdj
			cur.closes[i] *= f
			cur.opens[i] *= f
			if needOHLCV {
				cur.highs[i] *= f
				cur.lows[i] *= f
			}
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
				adj: []float64{}, pre: []float64{}}
			if needOHLCV {
				cur.highs, cur.lows, cur.vols = []float64{}, []float64{}, []float64{}
			}
			stocks[b.StockCode] = cur
		}
		cur.dates = append(cur.dates, b.TradeDate)
		cur.closes = append(cur.closes, b.Close)
		cur.opens = append(cur.opens, b.Open)
		cur.amount = append(cur.amount, b.Amount)
		if needOHLCV {
			cur.highs = append(cur.highs, b.High)
			cur.lows = append(cur.lows, b.Low)
			cur.vols = append(cur.vols, b.Volume)
		}
		cur.adj = append(cur.adj, b.AdjFactor)
		cur.pre = append(cur.pre, b.PreClose)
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
	// 涨跌幅限制要用到 ST 标记（主板 ST 是 5%）
	for _, st := range stocksList {
		st.isST = infoOf[st.code].IsST || strings.Contains(infoOf[st.code].Name, "ST")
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
	rebalance := RebalanceWeekly
	if def != nil {
		rebalance = def.Rebalance
	}
	decisionDates := rebalanceDates(openDates, rebalance)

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

	// 2. 每个执行日的持仓：决策日收盘选股，下一交易日开盘调仓。
	// rankedByExec 记下每个执行日进入排序的全部候选（按优先顺序），「换一批股票」的随机对照用。
	fee := p.FeeBps / 10000
	partialNote := ""                       // 每日指标只覆盖了区间后一段时的说明
	portfolios := make(map[string][]string) // 执行日 -> 持仓代码
	rankedByExec := make(map[string][]string)
	if isML {
		mlPorts, mlRanked, err := s.mlBacktestPortfolios(ctx, stocksList, infoOf, reports,
			openDates, decisionDates, end, strategyCode, params, hyper)
		if err != nil {
			return nil, err
		}
		portfolios, rankedByExec = mlPorts, mlRanked
	} else if def != nil {
		// 社区选股策略：依赖每日指标的策略取"决策日当时可知"的最近一期截面
		var err error
		portfolios, rankedByExec, err = s.communityPortfolios(ctx, def, json.RawMessage(st.Params), stocksList, infoOf,
			reports, openDates, decisionDates, end, p.TopN)
		if err != nil {
			return nil, err
		}
		if def.NeedsBasics && len(portfolios) == 0 {
			return &BacktestResult{OK: false, Message: s.basicsMissingForBacktest(ctx)}, nil
		}
		partialNote = partialBasicsNote(portfolios, decisionDates, openDates)
	} else {
		for _, d := range decisionDates {
			nd, ok := nextTradeDate(openDates, d)
			if !ok || nd > end {
				continue
			}
			portfolios[nd], rankedByExec[nd] = s.backtestPick(stocksList, infoOf, reports, d, params)
		}
	}

	if backtestDumpPortfolios != nil {
		backtestDumpPortfolios(portfolios, rankedByExec)
	}

	sim := simulateStock(openDates, portfolios, stocks, benchOf, fee)
	if len(sim.curve) < 30 {
		return &BacktestResult{OK: false, Message: "回测区间数据不足"}, nil
	}
	final := sim.curve[len(sim.curve)-1]
	days := float64(len(sim.curve))
	years := days / 244.0
	totalRet := (final.Strategy - 1) * 100
	annual := (math.Pow(final.Strategy, 1/years) - 1) * 100
	if final.Strategy <= 0 || math.IsInf(annual, 0) {
		annual = math.NaN()
	}
	res := &BacktestResult{
		OK:              true,
		Message:         partialNote,
		Curve:           sim.curve,
		TotalReturn:     totalRet,
		AnnualReturn:    annual,
		MaxDrawdown:     sim.maxDD * 100,
		WinRate:         float64(sim.weekWins) / float64(sim.weeks),
		BenchmarkReturn: (final.Benchmark - 1) * 100,
		Sharpe:          weeklySharpe(sim.curve, s.Cfg.RFAnnual),
		BlockedBuys:     sim.blockedBuys,
		DeferredSells:   sim.deferredSells,
	}
	res.RandomReturns, res.RandomCandidates = randomPortfolioReturns(openDates, portfolios, rankedByExec, stocks, benchOf, fee)
	return res, nil
}

// backtestDumpPortfolios 独立复核用：回测算出各执行日的目标持仓后调用，生产环境为 nil。
// 复核脚本拿着名单直接读日线、另写一遍撮合，与引擎的净值比对——选股逻辑不在这项复核的范围内。
var backtestDumpPortfolios func(portfolios, rankedByExec map[string][]string)

// stockSim 周度调仓回测的逐日模拟结果（见 simulateStock）。
type stockSim struct {
	curve    []EquityPoint
	maxDD    float64 // 0 ~ 1
	weekWins int
	weeks    int
	// blockedBuys   调仓日开盘涨停（或停牌）买不进的笔数：这部分资金空置到下次调仓
	// deferredSells 调仓日没能按期卖出的持仓数（停牌、开盘跌停；同一只只在第一次没卖掉时记一笔）：
	//               之后每个交易日开盘再试
	blockedBuys   int
	deferredSells int
}

// simulateStock 按执行日的目标持仓逐日模拟，撮合口径与"照着推荐列表操作"一致：
//
//   - 调仓日开盘：新名单里已经持有的不动，只卖出不在名单里的、买入新进名单的；费率只按实际成交的金额算。
//     以前是整个组合先卖再买回，费率按全部换手算，周度调仓一年要多扣约 5%；继续持有的仓位也不再被拉回等权，
//     权重随涨跌漂移，与真实持仓一样。
//   - 买入：开盘就封在涨停价的买不进（一字板、T 字板），放弃这只，它那份资金空置到下次调仓。
//     以前按开盘价照买——追涨类策略选出来的股票里，开盘涨停的那部分恰恰是后来最强的。
//   - 卖出：当日没有 K 线（停牌）或开盘跌停的卖不出，记为待卖，之后每个交易日开盘再试；
//     卖掉之前一直留在持仓里、按最近收盘价估值。以前停牌的持仓只是原样保留到下一次调仓。
//
// 每日收盘记净值，同时算最大回撤与周度胜率。「换一批股票」的随机对照也走这里——只换持仓，不重新打分。
func simulateStock(openDates []string, portfolios map[string][]string, stocks map[string]*btStock,
	benchOf map[string]float64, fee float64) stockSim {
	out := stockSim{curve: make([]EquityPoint, 0, len(openDates))}
	holdings := map[string]float64{} // 每只股票的持仓份额
	pending := map[string]bool{}     // 调仓日没卖掉的持仓：之后每个交易日开盘再试
	cash := 1.0
	peak := math.Inf(-1)
	var weekStartNAV float64
	bench0 := 0.0
	// mark 组合在 date 收盘的市值。持仓按代码升序累加：浮点加法不满足结合律，按 map 的随机遍历顺序累加，
	// 同一区间两次回测的净值会在最后几位上不同（机器学习回测曾经两次差在第十四位有效数字上）。
	//
	// 当天没有 K 线的持仓按最近一根 K 线的收盘价估值，不能按 0 算。以前就是按 0 算的：持仓停牌期间净值凭空掉一块，
	// 复牌再弹回来；日历向后延伸之后更严重——回测截止日是"至今"、今天是有行情之前的一个交易日时，
	// 所有持仓当天都没有 K 线，净值直接算成 0，收益 −100%（2026-12-07 周一 0 点，「策略回测」页因此整页崩溃）。
	mark := func(date string) float64 {
		nav := cash
		for _, code := range sortedKeys(holdings) {
			if st := stocks[code]; st != nil {
				if i := st.atOrBefore(date); i >= 0 {
					nav += holdings[code] * st.closes[i]
				}
			}
		}
		return nav
	}
	// sellAt 以 date 的开盘价卖出 code。当日没有 K 线（停牌，或行情还没到）或开盘跌停时卖不出，返回 false，持仓不动。
	sellAt := func(code, date string) bool {
		st := stocks[code]
		if st == nil {
			delete(holdings, code) // 没有行情数据的持仓按一文不值处理（实际不会出现：买入时必然有行情）
			return true
		}
		i, ok := st.idxOf[date]
		if !ok || st.opens[i] <= 0 {
			return false
		}
		if _, atDown := st.atLimitOpen(i); atDown {
			return false
		}
		cash += holdings[code] * st.opens[i] * (1 - fee)
		delete(holdings, code)
		return true
	}

	for _, d := range openDates {
		if weekStartNAV == 0 {
			weekStartNAV, bench0 = mark(d), benchOf[d]
		}
		var picks []string
		if p, ok := portfolios[d]; ok && len(p) > 0 { // 空名单 = 这个执行日没有信号，不换仓
			picks = p
		}
		want := map[string]bool(nil) // 今天调仓后的目标名单；今天不调仓时为 nil
		if picks != nil {
			want = make(map[string]bool, len(picks))
			for _, c := range picks {
				want[c] = true
			}
		}
		// 之前没卖掉的持仓：每个交易日开盘都再试一次；今天的目标名单里又出现它的，留着不卖
		for _, code := range sortedKeys(holdings) {
			if !pending[code] {
				continue
			}
			if want != nil && want[code] {
				delete(pending, code)
				continue
			}
			if sellAt(code, d) {
				delete(pending, code)
			}
		}
		if want != nil {
			// 1. 卖出不在新名单里的持仓；卖不掉的记为待卖。笔数只在第一次没卖掉时记：退市后永远卖不掉的股票
			//    之后每次调仓都会再试一次，按次记的话三四只这样的股票在近五年里能记出三四百"笔"
			for _, code := range sortedKeys(holdings) {
				if want[code] {
					continue
				}
				if !sellAt(code, d) {
					if !pending[code] {
						out.deferredSells++
					}
					pending[code] = true
				}
			}
			// 2. 新进名单、手里没有的，用可用现金等权买入。开盘涨停买不进的放弃，它那份资金空置到下次调仓
			var fresh []string
			for _, code := range picks {
				if _, held := holdings[code]; !held {
					fresh = append(fresh, code)
				}
			}
			bought := 0.0
			if len(fresh) > 0 {
				per := cash / float64(len(fresh))
				for _, code := range fresh {
					st := stocks[code]
					if st == nil {
						continue
					}
					i, ok := st.idxOf[d]
					if !ok || st.opens[i] <= 0 {
						out.blockedBuys++ // 当日没有 K 线：停牌，买不进
						continue
					}
					if atUp, _ := st.atLimitOpen(i); atUp {
						out.blockedBuys++
						continue
					}
					q := per * (1 - fee) / st.opens[i]
					holdings[code] += q
					// 这一笔总共花掉 per：成交额 q × 开盘价，加上按成交额计的买入费率。
					// 以前只扣成交额，费率那部分作为现金留在了组合里——买入费率实际没扣，回测收益每次建仓虚高半个万分之一
					bought += q * st.opens[i] / (1 - fee)
				}
			}
			if bought > cash {
				bought = cash // 浮点误差保护：最多花光现金
			}
			cash -= bought
		}

		nav := mark(d)
		// 周度胜率统计
		if want != nil && weekStartNAV > 0 {
			out.weeks++
			if nav > weekStartNAV {
				out.weekWins++
			}
			weekStartNAV = nav
		}
		benchNAV := 1.0
		if bench0 > 0 && benchOf[d] > 0 {
			benchNAV = benchOf[d] / bench0
		} else if len(out.curve) > 0 {
			benchNAV = out.curve[len(out.curve)-1].Benchmark // 当天指数也没有行情：基准净值同样沿用前一日
		}
		if nav <= 0 && len(out.curve) > 0 {
			// 这一天整个市场都没有行情（日历上是交易日、行情还没到）：净值沿用前一日，不能记成 0
			nav = out.curve[len(out.curve)-1].Strategy
		}
		out.curve = append(out.curve, EquityPoint{Date: d, Strategy: nav, Benchmark: benchNAV})
		if nav > peak {
			peak = nav
		}
		if dd := (peak - nav) / peak; dd > out.maxDD {
			out.maxDD = dd
		}
	}
	return out
}

// randomRuns 「换一批股票」随机对照的次数。
const randomRuns = 30

// randomPortfolioReturns 「换一批股票」的对照：每个执行日从进入排序的全部候选里等概率随机抽取与实际持仓
// 同样只数，重复 randomRuns 次，返回各次的区间收益（百分数，升序）。
//
// 只筛不排的策略（均线多头排列、MACD 金叉：满足条件的有几百只、只买 10 只），结果主要取决于挑中哪 10 只；
// 排序明确的策略，10 只股票的组合本身波动也大。拿规则的结果与这个区间比：落在区间里，说明换个挑法结果差不多，
// 单次回测的数字主要反映这段行情；落在区间外，才说明选股规则起了作用。
//
// 只重放撮合、不重新打分（打分是回测里最慢的一步），30 次几乎不增加耗时。随机数种子固定，结果可复现。
// 每个执行日的候选都不多于持仓数时没有"换一批"可言，返回空。第二个返回值是每个执行日的候选平均数（四舍五入）。
func randomPortfolioReturns(openDates []string, portfolios, rankedByExec map[string][]string,
	stocks map[string]*btStock, benchOf map[string]float64, fee float64) ([]float64, int) {
	var dates []string
	choice, candTotal := false, 0 // 有没有"候选多于持仓数"的执行日；候选数合计
	for d, picks := range portfolios {
		if len(picks) == 0 {
			continue
		}
		if len(rankedByExec[d]) > len(picks) {
			choice = true
		}
		candTotal += len(rankedByExec[d])
		dates = append(dates, d)
	}
	if !choice {
		return nil, 0
	}
	avgCand := (candTotal + len(dates)/2) / len(dates)
	sort.Strings(dates) // 随机数按日期顺序消耗，结果才可复现
	rng := rand.New(rand.NewSource(20261206))
	out := make([]float64, 0, randomRuns)
	for k := 0; k < randomRuns; k++ {
		pf := make(map[string][]string, len(dates))
		for _, d := range dates {
			picks, all := portfolios[d], rankedByExec[d]
			if len(all) <= len(picks) {
				pf[d] = picks
				continue
			}
			sub := append([]string(nil), all...)
			for i := 0; i < len(picks); i++ { // 部分洗牌：只有前 len(picks) 个位置需要随机
				j := i + rng.Intn(len(sub)-i)
				sub[i], sub[j] = sub[j], sub[i]
			}
			pf[d] = sub[:len(picks):len(picks)]
		}
		if sim := simulateStock(openDates, pf, stocks, benchOf, fee); len(sim.curve) > 0 {
			out = append(out, (sim.curve[len(sim.curve)-1].Strategy-1)*100)
		}
	}
	sort.Float64s(out)
	return out, avgCand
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

// partialBasicsNote 依赖每日指标的策略，若第一个有数据的决策日晚于区间首个决策日，
// 说明之前的区间一直空仓——返回提示，避免把"没数据"读成"收益为 0"。
func partialBasicsNote(portfolios map[string][]string, decisionDates, openDates []string) string {
	if len(portfolios) == 0 || len(decisionDates) == 0 {
		return ""
	}
	firstExec, ok := nextTradeDate(openDates, decisionDates[0])
	if !ok {
		return ""
	}
	minExec := ""
	for d := range portfolios {
		if minExec == "" || d < minExec {
			minExec = d
		}
	}
	if minExec <= firstExec {
		return ""
	}
	firstWithData := decisionDates[0] // 第一个有持仓的执行日对应的决策日
	for _, d := range decisionDates {
		if nd, ok := nextTradeDate(openDates, d); ok && nd == minExec {
			firstWithData = d
			break
		}
	}
	return fmt.Sprintf("每日指标（股息率 / 市值）自 %s 才有数据：此前的决策日没有换仓、组合为空仓，净值持平"+
		"（系统每天自动补几个决策日，稍后再回测可覆盖更长的区间）", firstWithData)
}

// communityPortfolios 社区选股策略的逐决策日持仓（执行日 -> 持仓代码）。
// 依赖每日指标的策略：取不晚于决策日的最近一期截面，且截面不能比决策日旧太多（basicsMaxStaleDays）；
// 取不到就跳过这个决策日（不换仓），区间内一个截面都没有时返回空——两种情况都由调用方给出提示。
func (s *Server) communityPortfolios(ctx context.Context, def *StockStrategyDef, rawParams json.RawMessage,
	stocksList []*btStock, infoOf map[string]database.Stock, reports map[string][]Report,
	openDates, decisionDates []string, end string, topNOverride int) (portfolios, rankedByExec map[string][]string, err error) {

	portfolios = make(map[string][]string)
	rankedByExec = make(map[string][]string)
	topN := parseTopN(rawParams)
	if topNOverride > 0 {
		topN = topNOverride
	}
	var snapDates []string
	if def.NeedsBasics {
		if err := s.DB.WithContext(ctx).Model(&database.StockBasic{}).
			Distinct().Order("trade_date ASC").Pluck("trade_date", &snapDates).Error; err != nil {
			return nil, nil, err
		}
	}
	snapCache := map[string]map[string]database.StockBasic{}
	for _, d := range decisionDates {
		nd, ok := nextTradeDate(openDates, d)
		if !ok || nd > end {
			continue
		}
		var basics map[string]database.StockBasic
		if def.NeedsBasics {
			sd := ""
			for _, x := range snapDates { // snapDates 升序：取 <= d 的最后一个
				if x > d {
					break
				}
				sd = x
			}
			if !basicsFresh(sd, d) {
				continue // 没有足够新的截面：这个决策日不换仓
			}
			basics, ok = snapCache[sd]
			if !ok {
				var err error
				if basics, err = s.basicsOnDate(ctx, sd); err != nil {
					return nil, nil, err
				}
				snapCache[sd] = basics
			}
		}
		portfolios[nd], rankedByExec[nd] = s.backtestCommunityPick(def, stocksList, infoOf, reports, d, topN, basics, rawParams)
	}
	return portfolios, rankedByExec, nil
}

// backtestCommunityPick 社区策略在决策日的选股（序列切片到决策日，防前视）。
// 第二个返回值是进入排序的全部候选（按优先顺序），回测的随机对照用。
func (s *Server) backtestCommunityPick(def *StockStrategyDef, stocksList []*btStock, infoOf map[string]database.Stock,
	reports map[string][]Report, date string, topN int, basics map[string]database.StockBasic, rawParams json.RawMessage) (picks, ranked []string) {

	series := make(map[string]*StockSeries, len(stocksList))
	for _, st := range stocksList {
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
		if len(st.highs) >= n {
			ss.Opens, ss.Highs, ss.Lows, ss.Vols = st.opens[:n:n], st.highs[:n:n], st.lows[:n:n], st.vols[:n:n]
		}
		ss.Stock = infoOf[st.code]
		if ss.Stock.Code == "" {
			ss.Stock.Code = st.code
		}
		series[st.code] = ss
	}
	sc := s.newScoreCtx(series, reports, date, basics, rawParams)
	sc.ranked = &ranked
	picks = candidateCodes(scoreStock(def, sc, topN))
	return picks, ranked
}

// backtestPick 决策日打分选股（数据切片到决策日，防前视）。
// 第二个返回值是进入排序的全部候选（按优先顺序），回测的随机对照用。
func (s *Server) backtestPick(stocksList []*btStock, infoOf map[string]database.Stock,
	reports map[string][]Report, date string, params MFParams) (picks, ranked []string) {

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
		if len(st.highs) >= n { // 带开高低量的回放（技术面策略）
			ss.Opens, ss.Highs, ss.Lows, ss.Vols = st.opens[:n:n], st.highs[:n:n], st.lows[:n:n], st.vols[:n:n]
		}
		ss.Stock = infoOf[st.code]
		if ss.Stock.Code == "" {
			ss.Stock.Code = st.code
		}
		series[st.code] = ss
	}
	all := s.rankMultiFactor(series, reports, date, params)
	ranked = candidateCodes(all)
	return candidateCodes(pickWithIndustryCap(all, func(c Candidate) string { return c.Industry },
		params.TopN, params.IndustryCap)), ranked
}

// candidateCodes 候选的代码（保持顺序）。
func candidateCodes(cs []Candidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Code)
	}
	return out
}

// pickWithIndustryCap 按优先顺序取前 topN 个，单个行业最多 cap 个（不足 topN 就有多少取多少）。
// 多因子与机器学习策略的推荐、回测共用这一条规则。
func pickWithIndustryCap[T any](ranked []T, industry func(T) string, topN, cap int) []T {
	industryCount := make(map[string]int, 8)
	out := make([]T, 0, topN)
	for _, c := range ranked {
		if len(out) >= topN {
			break
		}
		if ind := industry(c); industryCount[ind] >= cap {
			continue
		} else {
			industryCount[ind]++
		}
		out = append(out, c)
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
// 第二个返回值是每个执行日进入排序的全部候选（按模型概率降序），回测的随机对照用。
func (s *Server) mlBacktestPortfolios(ctx context.Context, stocksList []*btStock, infoOf map[string]database.Stock,
	reports map[string][]Report, openDates, decisionDates []string, end, algo string,
	params MFParams, hyper mlHyperParams) (portfolios, rankedByExec map[string][]string, err error) {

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
		return nil, nil, err
	}
	for _, b := range idxBars {
		benchClose[b.TradeDate] = b.Close
	}

	featuresByDate := s.buildWeekFeatures(series, reports, decisionDates, openDates, benchClose, FactorOptions{Neutralize: params.Neutralize})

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
		return nil, nil, fmt.Errorf("ML 回测：无可用截面")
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

	portfolios = make(map[string][]string, len(wfs))
	rankedByExec = make(map[string][]string, len(wfs))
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
					return nil, nil, err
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
		rankedByExec[execDate] = mlRankAll(w.wf, predict)
	}
	return portfolios, rankedByExec, nil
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

// mlRankAll 全部样本按模型概率排序（同分按代码升序，见 lessCandidate），返回代码。
func mlRankAll(wf *weekFeatures, predict func([]float64) float64) []string {
	type scored struct {
		code string
		p    float64
	}
	ss := make([]scored, len(wf.Codes))
	for i := range wf.Codes {
		ss[i] = scored{wf.Codes[i], predict(wf.X[i])}
	}
	sort.Slice(ss, func(a, b int) bool {
		return lessCandidate(Candidate{Code: ss[a].code, Score: ss[a].p}, Candidate{Code: ss[b].code, Score: ss[b].p})
	})
	out := make([]string, len(ss))
	for i, v := range ss {
		out[i] = v.code
	}
	return out
}

// mlPickTopN 按模型概率排序取 TopN + 行业限额。
func mlPickTopN(wf *weekFeatures, predict func([]float64) float64, topN, industryCap int) []string {
	ranked := mlRankAll(wf, predict)
	indOf := make(map[string]string, len(wf.Codes))
	for i, c := range wf.Codes {
		indOf[c] = wf.Inds[i]
	}
	return pickWithIndustryCap(ranked, func(c string) string { return indOf[c] }, topN, industryCap)
}

// sortedKeys map[string]float64 的键升序。按金额累加、逐只卖出的循环要用它：浮点加法不满足结合律，
// 按 map 的随机遍历顺序算，同一区间两次回测的结果会在最后几位有效数字上不同。
func sortedKeys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func minStr(a, b string) string {
	if a < b {
		return a
	}
	return b
}
