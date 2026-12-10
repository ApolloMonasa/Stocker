package strategy

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"stocker/backend/pkg/database"
)

// 涨停监测（打板）类：只做分析——收盘封板的名单、分类，以及「次日开盘买」这一可执行口径的回测。
//
// 涨跌停价 = 昨收（除权后口径）× (1 ± 幅度)，四舍五入到分；幅度：主板 10%、创业板 / 科创板 20%、
// 北交所 30%、主板 ST 5%。昨收优先取 daily_bars.pre_close（Tushare 按日行情入库），
// 没有时用前一根 K 线的收盘（除权日会偏差）。
//
// 为什么只回测「次日开盘买」：打板的收益几乎全部来自"封板价 → 次日开盘"的隔夜跳空，
// 而封得死的板排不到、排得到的多半要炸。日线回测按封板价成交等于假设每次都买到了好板，
// 结论不可信；次日开盘是集合竞价成交，一定买得到，口径才诚实（结论是明显为负）。

// LimitUpItem 一只收盘封板的股票。
type LimitUpItem struct {
	Code, Name, Industry string
	Close                float64
	PrevClose            float64
	PctChg               float64 // 当日涨幅 %
	LimitPct             float64 // 涨跌幅限制 %
	Streak               int     // 连板数（含当日）
	Kind                 string  // yizi 一字板 | t T字板 | normal 普通板
	Amount               float64 // 成交额（元）
}

// LimitUpVariant 「次日开盘买」的一个可执行口径。
type LimitUpVariant struct {
	Code string
	Name string
	Rule string
}

// limitUpVariants 回测口径（与离线调研一致）。
var limitUpVariants = []LimitUpVariant{
	{Code: "all", Name: "全部封板", Rule: "收盘封板的全部股票（含一字板）"},
	{Code: "first", Name: "首板（非一字）", Rule: "当日是最近的第一根涨停板，且不是一字板"},
	{Code: "first_main", Name: "仅主板首板", Rule: "首板里只取 10% 涨跌幅的主板股票"},
	{Code: "relay", Name: "连板接力", Rule: "2 板及以上（不含一字板）"},
	{Code: "first_lowgap", Name: "首板·次日低溢价", Rule: "首板里次日开盘涨幅不超过 3% 的"},
	{Code: "first_highgap", Name: "首板·次日追高", Rule: "首板里次日开盘涨幅不低于 5% 的"},
}

// LimitUpVariants 口径清单（只读副本）。
func LimitUpVariants() []LimitUpVariant {
	return append([]LimitUpVariant(nil), limitUpVariants...)
}

func is20PctBoard(code string) bool {
	return strings.HasPrefix(code, "300") || strings.HasPrefix(code, "301") ||
		strings.HasPrefix(code, "688") || strings.HasPrefix(code, "689")
}

func isBJBoard(code string) bool {
	return strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92")
}

// limitPctOf 涨跌幅限制：创业板 / 科创板 20%（ST 也是 20%），北交所 30%，主板 ST 5%，其余 10%。
func limitPctOf(code string, isST bool) float64 {
	switch {
	case is20PctBoard(code):
		return 0.20
	case isBJBoard(code):
		return 0.30
	case isST:
		return 0.05
	}
	return 0.10
}

// limitPrice 涨 / 跌停价：昨收 × (1 ± 幅度)，四舍五入到分。
func limitPrice(prevClose, pct float64, up bool) float64 {
	if up {
		return math.Round(prevClose*(1+pct)*100+1e-6) / 100
	}
	return math.Round(prevClose*(1-pct)*100+1e-6) / 100
}

// inUniverse 是否纳入监测：与股票池口径一致，默认不含科创板与北交所（配置项可放开）。
func (s *Server) inLUUniverse(code string) bool {
	if isBJBoard(code) {
		return s.Cfg.IncludeBSE
	}
	if strings.HasPrefix(code, "688") || strings.HasPrefix(code, "689") {
		return s.Cfg.IncludeSTAR
	}
	return true
}

// sealState 某根 K 线的封板状态。
type sealState struct {
	sealed  bool
	atLimit bool // 收盘价等于涨停价
	kind    string
	upPx    float64
}

// sealOf 用当日开 / 低 / 收与昨收判断是否封板及形态。
func sealOf(code string, isST bool, open, low, close, prevClose float64) sealState {
	if prevClose <= 0 {
		return sealState{}
	}
	up := limitPrice(prevClose, limitPctOf(code, isST), true)
	if math.Abs(close-up) >= 0.005 {
		return sealState{upPx: up}
	}
	// 形态：一字板 = 开盘即涨停且全天没开过板；T 字板 = 开盘即涨停、盘中开板、收盘回封；其余为普通板
	kind := "normal"
	switch {
	case low >= up-0.005 && open >= up-0.005:
		kind = "yizi"
	case open >= up-0.005:
		kind = "t"
	}
	return sealState{sealed: true, atLimit: true, kind: kind, upPx: up}
}

// barLU 涨停分析用的一根日线。
type barLU struct {
	StockCode string
	TradeDate string
	Open      float64
	Low       float64
	Close     float64
	PreClose  float64
	Amount    float64
}

// fillPrevClose pre_close 为 0 的行用同一只股票前一根 K 线的收盘补齐（行须按股票、日期升序）。
func fillPrevClose(rows []barLU) {
	lastCode := ""
	var lastClose float64
	for i := range rows {
		if rows[i].StockCode != lastCode {
			lastClose = 0
		}
		if rows[i].PreClose <= 0 && lastClose > 0 {
			rows[i].PreClose = lastClose
		}
		lastCode, lastClose = rows[i].StockCode, rows[i].Close
	}
}

// LimitUps 某个交易日收盘封板的名单（date 为空取库里最新的交易日）。
func (s *Server) LimitUps(ctx context.Context, date string) ([]LimitUpItem, string, error) {
	if date == "" {
		var latest string
		if err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
			Select("COALESCE(MAX(trade_date), '')").Scan(&latest).Error; err != nil || latest == "" {
			return nil, "", fmt.Errorf("日线行情为空（先同步行情）")
		}
		date = latest
	}
	// 当日与前一个交易日的全部日线（前一日用于补缺失的昨收）
	var prevDate string
	_ = s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date < ?", date).Order("date DESC").Limit(1).Pluck("date", &prevDate).Error
	var rows []barLU
	if err := s.DB.WithContext(ctx).Raw(`
		SELECT stock_code, trade_date, open, low, close, pre_close, amount
		FROM daily_bars WHERE trade_date = ? OR trade_date = ? ORDER BY stock_code, trade_date`, prevDate, date).
		Scan(&rows).Error; err != nil {
		return nil, date, err
	}
	fillPrevClose(rows)
	today := make([]barLU, 0, len(rows))
	for _, r := range rows {
		if r.TradeDate == date {
			today = append(today, r)
		}
	}

	// 股票基础信息（名称 / 行业 / ST 标记）
	var stocks []database.Stock
	if err := s.DB.WithContext(ctx).Find(&stocks).Error; err != nil {
		return nil, date, err
	}
	infoOf := make(map[string]database.Stock, len(stocks))
	for _, st := range stocks {
		infoOf[st.Code] = st
	}

	items := make([]LimitUpItem, 0, 128)
	for _, r := range today {
		if !s.inLUUniverse(r.StockCode) {
			continue
		}
		info := infoOf[r.StockCode]
		isST := info.IsST || strings.Contains(info.Name, "ST")
		st := sealOf(r.StockCode, isST, r.Open, r.Low, r.Close, r.PreClose)
		if !st.sealed {
			continue
		}
		items = append(items, LimitUpItem{
			Code: r.StockCode, Name: info.Name, Industry: info.Industry,
			Close: r.Close, PrevClose: r.PreClose,
			PctChg:   (r.Close/r.PreClose - 1) * 100,
			LimitPct: limitPctOf(r.StockCode, isST) * 100,
			Streak:   1, Kind: st.kind, Amount: r.Amount,
		})
	}
	if len(items) == 0 {
		return items, date, nil
	}

	// 连板数：取这些股票此前约 40 个交易日的日线，从当日往前逐日看是否仍封在涨停价
	codes := make([]string, 0, len(items))
	for _, it := range items {
		codes = append(codes, it.Code)
	}
	var hist []barLU
	if err := s.DB.WithContext(ctx).Raw(`
		SELECT stock_code, trade_date, open, low, close, pre_close, amount
		FROM daily_bars WHERE stock_code IN ? AND trade_date < ? AND trade_date >= ?
		ORDER BY stock_code, trade_date`, codes, date, dateMinusDays(date, 90)).
		Scan(&hist).Error; err != nil {
		return nil, date, err
	}
	fillPrevClose(hist)
	byCode := make(map[string][]barLU, len(codes))
	for _, h := range hist {
		byCode[h.StockCode] = append(byCode[h.StockCode], h)
	}
	for i := range items {
		it := &items[i]
		isST := strings.Contains(it.Name, "ST")
		hs := byCode[it.Code]
		streak := 1
		for k := len(hs) - 1; k >= 0; k-- {
			h := hs[k]
			st := sealOf(it.Code, isST, h.Open, h.Low, h.Close, h.PreClose)
			if !st.sealed {
				break
			}
			streak++
		}
		it.Streak = streak
	}
	return items, date, nil
}

// ---------------------------------------------------------------------------
// 「次日开盘买」回测
// ---------------------------------------------------------------------------

// LimitUpBacktest 打板可执行口径的回测结果：每日整组等权、满仓轮动，下一日开盘买、再次日开盘卖。
type LimitUpBacktest struct {
	OK              bool
	Message         string
	Curve           []EquityPoint // 首个买入日以 1 起算，此后按卖出日记录已实现收益
	Trades          int           // 成交笔数
	Days            int           // 有成交的买入日数
	AvgRet          float64       // 单笔毛收益均值（%）
	WinRate         float64       // 单笔胜率 0~1
	TotalReturn     float64       // %
	AnnualReturn    float64       // %
	MaxDrawdown     float64       // 正数 %
	BenchmarkReturn float64       // 沪深300 同期 %
	Sharpe          float64       // 周收益年化
	SkippedBuy      int           // 次日一字涨停开盘买不进的笔数
	SkippedSell     int           // 再次日跌停开盘卖不出、改按收盘价卖的笔数
}

// luSeries 回测用的单只股票序列。
type luSeries struct {
	code                 string
	isST                 bool
	dates                []string
	open, low, close, pc []float64
	idx                  map[string]int
}

// sealedAt 某根 K 线的封板状态。
func (u *luSeries) sealedAt(j int) sealState {
	return sealOf(u.code, u.isST, u.open[j], u.low[j], u.close[j], u.pc[j])
}

// streakAt 从下标 j 往前数连板数（j 当日必须封板）。
func (u *luSeries) streakAt(j int) int {
	n := 1
	for k := j - 1; k >= 0 && u.sealedAt(k).sealed; k-- {
		n++
	}
	return n
}

// pick 判断 D0（下标 j0）封板的股票是否入选某个口径；返回是否入选。
// gap 为 D1 开盘相对昨收的涨幅（lowgap / highgap 口径用）。
func luPick(variant string, st sealState, streak int, limitPct float64, gap float64) bool {
	first := streak == 1 && st.kind != "yizi"
	switch variant {
	case "all":
		return true
	case "first":
		return first
	case "first_main":
		return first && limitPct < 0.15
	case "relay":
		return streak >= 2 && st.kind != "yizi"
	case "first_lowgap":
		return first && gap <= 0.03
	case "first_highgap":
		return first && gap >= 0.05
	}
	return false
}

// LimitUpBacktestNow 打板「可执行口径」回测。信号日 D0 收盘封板 → D1 开盘等权买入 → D2 开盘卖出；
// D1 一字涨停开盘买不进、D2 跌停开盘卖不出（改按收盘价卖）都按真实可成交性处理。
func (s *Server) LimitUpBacktestNow(ctx context.Context, variant, start, end string, feeBps float64) (*LimitUpBacktest, error) {
	known := false
	for _, v := range limitUpVariants {
		if v.Code == variant {
			known = true
		}
	}
	if !known {
		return nil, fmt.Errorf("未知口径: %s", variant)
	}
	if feeBps <= 0 {
		feeBps = s.Cfg.FeeBps
	}
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}
	if start == "" {
		start = dateMinusDays(end, 365)
	}
	var rows []barLU
	if err := s.DB.WithContext(ctx).Raw(`
		SELECT stock_code, trade_date, open, low, close, pre_close, 0 AS amount
		FROM daily_bars WHERE trade_date >= ? AND trade_date <= ? ORDER BY stock_code, trade_date`,
		dateMinusDays(start, 30), end).Scan(&rows).Error; err != nil {
		return nil, err
	}
	fillPrevClose(rows)
	var stocks []database.Stock
	if err := s.DB.WithContext(ctx).Select("code", "name", "is_st").Find(&stocks).Error; err != nil {
		return nil, err
	}
	isSTOf := make(map[string]bool, len(stocks))
	for _, st := range stocks {
		isSTOf[st.Code] = st.IsST || strings.Contains(st.Name, "ST")
	}
	var order []*luSeries
	byCode := map[string]*luSeries{}
	for _, r := range rows {
		u := byCode[r.StockCode]
		if u == nil {
			if !s.inLUUniverse(r.StockCode) {
				continue
			}
			u = &luSeries{code: r.StockCode, isST: isSTOf[r.StockCode], idx: map[string]int{}}
			byCode[r.StockCode] = u
			order = append(order, u)
		}
		u.idx[r.TradeDate] = len(u.dates)
		u.dates = append(u.dates, r.TradeDate)
		u.open = append(u.open, r.Open)
		u.low = append(u.low, r.Low)
		u.close = append(u.close, r.Close)
		u.pc = append(u.pc, r.PreClose)
	}
	var dates []string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date <= ?", start, end).
		Order("date ASC").Pluck("date", &dates).Error; err != nil {
		return nil, err
	}
	out := &LimitUpBacktest{}
	fee := feeBps / 10000
	nav := 1.0
	var sumRet float64
	wins := 0
	for i := 0; i+2 < len(dates); i++ {
		d0, d1, d2 := dates[i], dates[i+1], dates[i+2]
		var rets []float64
		for _, u := range order {
			j0, ok := u.idx[d0]
			if !ok {
				continue
			}
			st := u.sealedAt(j0)
			if !st.sealed {
				continue
			}
			j1, ok1 := u.idx[d1]
			j2, ok2 := u.idx[d2]
			if !ok1 || !ok2 {
				continue // 次日停牌，买不进
			}
			gap := 0.0
			if u.pc[j1] > 0 {
				gap = u.open[j1]/u.pc[j1] - 1
			}
			if !luPick(variant, st, u.streakAt(j0), limitPctOf(u.code, u.isST), gap) {
				continue
			}
			if u.pc[j1] <= 0 || u.open[j1] >= limitPrice(u.pc[j1], limitPctOf(u.code, u.isST), true)-0.005 {
				out.SkippedBuy++ // 次日一字涨停开盘：买不进
				continue
			}
			sell := u.open[j2]
			if u.pc[j2] <= 0 {
				continue
			}
			if sell <= limitPrice(u.pc[j2], limitPctOf(u.code, u.isST), false)+0.005 {
				sell = u.close[j2] // 跌停开盘卖不出，按收盘价卖
				out.SkippedSell++
			}
			adj := 1.0
			if u.pc[j2] > 0 && u.close[j1] > 0 {
				adj = u.close[j1] / u.pc[j2] // 买入到卖出之间除权：还原为可比口径
			}
			rets = append(rets, sell*adj/u.open[j1]-1)
		}
		if len(rets) == 0 {
			continue
		}
		var sum float64
		for _, r := range rets {
			sum += r
			if r > 0 {
				wins++
			}
		}
		avg := sum / float64(len(rets))
		sumRet += sum
		out.Trades += len(rets)
		out.Days++
		if len(out.Curve) == 0 {
			out.Curve = append(out.Curve, EquityPoint{Date: d1, Strategy: nav})
		}
		nav *= 1 + avg - 2*fee
		out.Curve = append(out.Curve, EquityPoint{Date: d2, Strategy: nav})
	}
	if out.Trades == 0 || len(out.Curve) == 0 {
		out.Message = "区间内没有可成交的信号"
		return out, nil
	}
	// 起点缺报价时也要找到之前最近的收盘。成交之间可能相隔多天，
	// 所以对每个曲线日期使用截至当天的最后一条有效报价。
	var quotes []database.IndexBar
	err := s.DB.WithContext(ctx).Raw(`
		SELECT trade_date, close FROM index_bars
		WHERE index_code = ? AND close > 0 AND trade_date BETWEEN
			(SELECT MAX(trade_date) FROM index_bars WHERE index_code = ? AND close > 0 AND trade_date <= ?)
			AND ? ORDER BY trade_date`, adapterIndexCSI300, adapterIndexCSI300,
		out.Curve[0].Date, out.Curve[len(out.Curve)-1].Date).Scan(&quotes).Error
	if err != nil {
		return nil, err
	}
	if len(quotes) == 0 {
		out.Message = "首个买入日及之前缺少沪深300收盘价，请先同步指数"
		return out, nil
	}
	q := 0
	for i, pt := range out.Curve {
		for q+1 < len(quotes) && quotes[q+1].TradeDate <= pt.Date {
			q++
		}
		out.Curve[i].Benchmark = quotes[q].Close / quotes[0].Close
	}
	stats := btStats(out.Curve, s.Cfg.RFAnnual)
	out.OK = true
	out.TotalReturn, out.AnnualReturn = stats.TotalReturn, stats.AnnualReturn
	out.MaxDrawdown, out.BenchmarkReturn, out.Sharpe = stats.MaxDrawdown, stats.BenchmarkReturn, stats.Sharpe
	out.AvgRet = sumRet / float64(out.Trades) * 100
	out.WinRate = float64(wins) / float64(out.Trades)
	return out, nil
}
