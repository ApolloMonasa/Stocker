package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"stocker/backend/pkg/database"
)

// 社区选股策略的打分实现。每个策略 = 「筛出符合条件的股票」+「按某个指标排序取前 N」，
// 与 docs/backtest-figs/backtest-results.csv 里离线回测的规则一一对应。
// 所有策略共用 Stocker 的股票池过滤（passPoolFilter：剔 ST / 退市、上市满一年、
// 20 日日均成交额 ≥ 3000 万、至少 120 根日线），等权买入，不做行业限额。

// scoreCtx 某个决策日的选股上下文：全市场序列（已截到决策日）、财务、因子表与每日指标截面。
type scoreCtx struct {
	series    map[string]*StockSeries
	reports   map[string][]Report
	fields    *FactorFields                  // 现有因子表：估值 / 质量 / 成长 / 动量 / 波动的原始值
	basics    map[string]database.StockBasic // 决策日可用的每日指标（股息率 / 市值）；无数据时为 nil
	peMax     float64                        // 低估值类策略的市盈率上限
	pool      []string                       // 股票池代码（升序，保证结果稳定）
	priceOnly map[string]RawFactors          // 无财务报告的股票：只算价格类指标（估值 / 质量等为 NaN）

	// ranked 非空时，takeTop 把排好序的全部候选代码记在这里（取前 N 只之前的完整排序）。
	// 推荐生成用不到；回测用它做「换一批股票」的随机对照。
	ranked *[]string
}

// 两类股票范围：Pool 是通过股票池过滤、有行情的全部股票（技术面策略用它）；
// fields.Raw 只含"有财务报告"的股票（估值 / 质量 / 成长类策略用它，与多因子模型一致）。

// rawOf 某只股票的原始指标：有财务报告的取因子表；否则只算价格类指标。
func (sc *scoreCtx) rawOf(code string) RawFactors {
	if f, ok := sc.fields.Raw[code]; ok {
		return f
	}
	if f, ok := sc.priceOnly[code]; ok {
		return f
	}
	f := priceFactors(sc.series[code])
	if sc.priceOnly == nil {
		sc.priceOnly = map[string]RawFactors{}
	}
	sc.priceOnly[code] = f
	return f
}

// priceFactors 只依赖行情的指标：20 / 60 日动量、60 日波动、20 日日均成交额。
func priceFactors(ss *StockSeries) RawFactors {
	if ss == nil {
		return RawFactors{}
	}
	rets := make([]float64, len(ss.Closes))
	for i := 1; i < len(ss.Closes); i++ {
		if ss.Closes[i-1] != 0 {
			rets[i] = ss.Closes[i]/ss.Closes[i-1] - 1
		} else {
			rets[i] = math.NaN()
		}
	}
	var avgAmt float64
	if n := len(ss.Amount); n >= 20 {
		var sum float64
		for _, a := range ss.Amount[n-20:] {
			sum += a
		}
		avgAmt = sum / 20
	} else {
		avgAmt = math.NaN()
	}
	m20 := retOver(ss.Closes, 20)
	return RawFactors{M20: m20, M60: retOver(ss.Closes, 60), Vol: stdLast(rets, 60), AvgAmount: avgAmt, Rev20: -m20}
}

// scoredItem 进入排序的候选：key 越大越优先，m 为展示用的原始指标。
type scoredItem struct {
	code string
	key  float64
	m    map[string]float64
}

// less 排序规则：key 降序，相同时按代码升序（保证同分结果稳定可复现）。
func lessItems(a, b scoredItem) bool {
	if a.key != b.key {
		return a.key > b.key
	}
	return a.code < b.code
}

// takeTop 排序后取前 n 只，转成推荐候选。Score 记「入选名单内的分位」（第一名 = 1），
// 供 recommendations 表按 score 倒序展示；真正的排序依据是 Factors 里的原始指标与 rank。
func (sc *scoreCtx) takeTop(items []scoredItem, n int) []Candidate {
	sort.Slice(items, func(i, j int) bool { return lessItems(items[i], items[j]) })
	if sc.ranked != nil {
		all := make([]string, len(items))
		for i, it := range items {
			all[i] = it.code
		}
		*sc.ranked = all
	}
	if len(items) > n {
		items = items[:n]
	}
	out := make([]Candidate, 0, len(items))
	for rank, it := range items {
		f := make(map[string]float64, len(it.m)+1)
		for k, v := range it.m {
			if !math.IsNaN(v) {
				f[k] = math.Round(v*1e4) / 1e4
			}
		}
		f["rank"] = float64(rank + 1)
		c := Candidate{
			Code:    it.code,
			Score:   float64(len(items)-rank) / float64(len(items)),
			Factors: f,
		}
		if ss := sc.series[it.code]; ss != nil {
			c.Name, c.Industry = ss.Stock.Name, ss.Stock.Industry
			if len(ss.Closes) > 0 {
				c.PriceAtRec = ss.Closes[len(ss.Closes)-1]
			}
		}
		out = append(out, c)
	}
	return out
}

const tradingDaysOfYear = 250.0

func annVol(v float64) float64 { return v * math.Sqrt(tradingDaysOfYear) * 100 }

// ---- 技术指标 ----

// meanLast 序列末尾 n 个的均值。
func meanLast(xs []float64, n int) float64 {
	if len(xs) < n || n <= 0 {
		return math.NaN()
	}
	var sum float64
	for _, x := range xs[len(xs)-n:] {
		sum += x
	}
	return sum / float64(n)
}

// emaSeries 指数移动平均（alpha = 2/(n+1)，首值作种子）。
func emaSeries(xs []float64, n int) []float64 {
	out := make([]float64, len(xs))
	if len(xs) == 0 {
		return out
	}
	alpha := 2.0 / float64(n+1)
	out[0] = xs[0]
	for i := 1; i < len(xs); i++ {
		out[i] = alpha*xs[i] + (1-alpha)*out[i-1]
	}
	return out
}

// macdSeries 标准 MACD(12, 26, 9)：DIF = EMA12 − EMA26，DEA = EMA9(DIF)。
func macdSeries(closes []float64) (dif, dea []float64) {
	fast, slow := emaSeries(closes, 12), emaSeries(closes, 26)
	dif = make([]float64, len(closes))
	for i := range closes {
		dif[i] = fast[i] - slow[i]
	}
	return dif, emaSeries(dif, 9)
}

// ---- 策略实现 ----

func scoreLowVol(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, len(sc.fields.Raw))
	for _, code := range sc.pool {
		f := sc.rawOf(code)
		if math.IsNaN(f.Vol) {
			continue
		}
		items = append(items, scoredItem{code: code, key: -f.Vol, m: map[string]float64{
			"vol60": annVol(f.Vol), "ret20": f.M20 * 100, "ret60": f.M60 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreLowVal(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, len(sc.fields.Raw))
	for code, f := range sc.fields.Raw {
		if math.IsNaN(f.PE) || f.PE <= 0 || f.PE > sc.peMax {
			continue
		}
		items = append(items, scoredItem{code: code, key: -f.PE, m: map[string]float64{
			"pe": f.PE, "pb": f.PB, "roe": f.ROE, "ret20": f.M20 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreHighROE(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, len(sc.fields.Raw))
	for code, f := range sc.fields.Raw {
		if math.IsNaN(f.ROE) || f.ROE <= 0 {
			continue
		}
		items = append(items, scoredItem{code: code, key: f.ROE, m: map[string]float64{
			"roe": f.ROE, "pb": f.PB, "pe": f.PE,
		}})
	}
	return sc.takeTop(items, topN)
}

func (sc *scoreCtx) circMVYi(code string) float64 {
	if b, ok := sc.basics[code]; ok && b.CircMV > 0 {
		return b.CircMV / 1e8
	}
	return math.NaN()
}

func scoreHighGrowth(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 1024)
	for code, f := range sc.fields.Raw {
		if math.IsNaN(f.Prof) || math.IsNaN(f.Rev) || f.Prof <= 30 || f.Rev <= 0 {
			continue
		}
		mv := sc.circMVYi(code)
		if math.IsNaN(mv) {
			continue // 没有这只股票的流通市值就不参与排序：宁可少选，也不换成别的口径
		}
		items = append(items, scoredItem{code: code, key: mv, m: map[string]float64{
			"profit_yoy": f.Prof, "revenue_yoy": f.Rev, "circ_mv": mv,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreGrowthValue(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 1024)
	for code, f := range sc.fields.Raw {
		if math.IsNaN(f.Prof) || math.IsNaN(f.PE) || f.Prof <= 30 || f.PE <= 0 || f.PE > sc.peMax {
			continue
		}
		items = append(items, scoredItem{code: code, key: f.ROE, m: map[string]float64{
			"profit_yoy": f.Prof, "pe": f.PE, "roe": f.ROE,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreSmallCap(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 4096)
	for _, code := range sc.pool {
		f := sc.rawOf(code)
		mv := sc.circMVYi(code)
		if math.IsNaN(mv) {
			continue
		}
		items = append(items, scoredItem{code: code, key: -mv, m: map[string]float64{
			"circ_mv": mv, "ret20": f.M20 * 100, "ret60": f.M60 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreMABull(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 256)
	for _, code := range sc.pool {
		c := sc.series[code].Closes
		ma5, ma10, ma20, ma60 := meanLast(c, 5), meanLast(c, 10), meanLast(c, 20), meanLast(c, 60)
		if math.IsNaN(ma60) || ma60 <= 0 || !(ma5 > ma10 && ma10 > ma20 && ma20 > ma60) {
			continue
		}
		f := sc.rawOf(code)
		items = append(items, scoredItem{code: code, key: ma5/ma60 - 1, m: map[string]float64{
			"ma_ratio": (ma5/ma60 - 1) * 100, "ret20": f.M20 * 100, "ret60": f.M60 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreVolBreakout(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 256)
	for _, code := range sc.pool {
		ss := sc.series[code]
		h, v := ss.Highs, ss.Vols
		n := len(h)
		if n < 61 || len(v) < n {
			continue
		}
		today, breakout := h[n-1], true
		for _, p := range h[n-60 : n-1] { // 前 60 个交易日里只要有一天更高，就不算新高
			if p > today {
				breakout = false
				break
			}
		}
		if !breakout || today <= 0 {
			continue
		}
		avg5 := meanLast(v[:n-1], 5)
		if math.IsNaN(avg5) || avg5 <= 0 || v[n-1] < 2*avg5 {
			continue
		}
		f := sc.rawOf(code)
		items = append(items, scoredItem{code: code, key: v[n-1] / avg5, m: map[string]float64{
			"vol_ratio": v[n-1] / avg5, "ret20": f.M20 * 100, "ret60": f.M60 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreMACDCross(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 256)
	for _, code := range sc.pool {
		c := sc.series[code].Closes
		n := len(c)
		if n < 40 || c[n-1] <= 0 {
			continue
		}
		dif, dea := macdSeries(c)
		crossAgo := -1
		for k := 0; k <= 2; k++ { // 近 3 根 K 线内 DIF 上穿 DEA
			i := n - 1 - k
			if i < 1 || math.IsNaN(dif[i-1]) || math.IsNaN(dea[i-1]) || dif[i-1] > dea[i-1] || dif[i] <= dea[i] {
				continue
			}
			crossAgo = k
			break
		}
		if crossAgo < 0 || dif[n-1] <= dea[n-1] { // 金叉后当前仍须在 DEA 之上
			continue
		}
		gap := (dif[n-1] - dea[n-1]) / c[n-1] // 归一化后作同新鲜度内的次序依据
		f := sc.rawOf(code)
		items = append(items, scoredItem{code: code, key: -float64(crossAgo) + math.Max(-0.5, math.Min(0.5, gap)), m: map[string]float64{
			"cross_ago": float64(crossAgo), "dif_dea": gap * 100, "ret20": f.M20 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

func scoreOversold(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 4096)
	for _, code := range sc.pool {
		f := sc.rawOf(code)
		if math.IsNaN(f.M20) {
			continue
		}
		items = append(items, scoredItem{code: code, key: -f.M20, m: map[string]float64{ // 跌得越多越优先
			"ret20": f.M20 * 100, "ret60": f.M60 * 100, "vol60": annVol(f.Vol),
		}})
	}
	return sc.takeTop(items, topN)
}

// scoreMomentum6M 6 个月动量，跳过最近 1 个月（学术与业界通行的 12-1 动量的半年版）。
func scoreMomentum6M(sc *scoreCtx, topN int) []Candidate {
	const lookback, skip = 126, 21
	items := make([]scoredItem, 0, 4096)
	for _, code := range sc.pool {
		f := sc.rawOf(code)
		mom := retSkip(sc.series[code].Closes, lookback, skip)
		if math.IsNaN(mom) {
			continue
		}
		items = append(items, scoredItem{code: code, key: mom, m: map[string]float64{
			"mom_6m": mom * 100, "ret20": f.M20 * 100, "ret60": f.M60 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

// retSkip c[end-skip] / c[end-lookback] − 1：截至 skip 个交易日前、回看 lookback 个交易日的涨幅。
func retSkip(c []float64, lookback, skip int) float64 {
	n := len(c)
	if n < lookback+1 {
		return math.NaN()
	}
	base := c[n-1-lookback]
	if base <= 0 {
		return math.NaN()
	}
	return c[n-1-skip]/base - 1
}

func scoreHighDiv(sc *scoreCtx, topN int) []Candidate {
	items := make([]scoredItem, 0, 2048)
	for _, code := range sc.pool {
		b, ok := sc.basics[code]
		if !ok || b.DVTtm <= 0 {
			continue
		}
		f := sc.rawOf(code)
		items = append(items, scoredItem{code: code, key: b.DVTtm, m: map[string]float64{
			"dv_ttm": b.DVTtm, "pe": f.PE, "profit_yoy": f.Prof, "ret20": f.M20 * 100,
		}})
	}
	return sc.takeTop(items, topN)
}

// divUniverseTop 股息率最高的前 n 只（n 只以内按股息率降序、同值按代码升序）。
func (sc *scoreCtx) divUniverseTop(n int) []scoredItem {
	items := make([]scoredItem, 0, 2048)
	for _, code := range sc.pool {
		if b, ok := sc.basics[code]; ok && b.DVTtm > 0 {
			items = append(items, scoredItem{code: code, key: b.DVTtm})
		}
	}
	sort.Slice(items, func(i, j int) bool { return lessItems(items[i], items[j]) })
	if len(items) > n {
		items = items[:n]
	}
	return items
}

// scoreDivLowVol 红利低波：先按股息率取前 50，再在其中挑 60 日波动率最低的。
func scoreDivLowVol(sc *scoreCtx, topN int) []Candidate {
	picked := make([]scoredItem, 0, 50)
	for _, it := range sc.divUniverseTop(50) {
		f := sc.rawOf(it.code)
		if math.IsNaN(f.Vol) {
			continue
		}
		b := sc.basics[it.code]
		picked = append(picked, scoredItem{code: it.code, key: -f.Vol, m: map[string]float64{
			"dv_ttm": b.DVTtm, "vol60": annVol(f.Vol), "ret20": f.M20 * 100, "pe": f.PE,
		}})
	}
	return sc.takeTop(picked, topN)
}

// newScoreCtx 组装某个决策日的选股上下文。basics 为 nil 表示该日没有可用的每日指标截面。
func (s *Server) newScoreCtx(series map[string]*StockSeries, reports map[string][]Report, date string,
	basics map[string]database.StockBasic, params json.RawMessage) *scoreCtx {
	var p struct {
		PEMax float64 `json:"pe_max"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &p)
	}
	if p.PEMax <= 0 {
		p.PEMax = 20
	}
	// 社区策略不用特质波动率，基准日收益传 nil 省一次查询
	fields := s.computeFactorFields(series, reports, date, nil, FactorOptions{})
	return &scoreCtx{series: series, reports: reports, fields: fields, basics: basics, peMax: p.PEMax, pool: poolOf(fields.Pool)}
}

// poolOf 股票池代码的有序列表（升序，保证结果稳定）。
func poolOf(pool map[string]*StockSeries) []string {
	codes := make([]string, 0, len(pool))
	for code := range pool {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

// scoreStock 单个选股类策略在决策日的选股结果。
func scoreStock(def *StockStrategyDef, sc *scoreCtx, topN int) []Candidate {
	return def.score(sc, topN)
}

// basicsMissing 依赖每日指标的策略在数据缺失时的提示（没配 token 的情形；配了 token 的见 basicsMissingMsg）。
var basicsMissing = "缺少每日指标数据（股息率 / 市值）。需要配置 TUSHARE_TOKEN，请到「运行状态」设置 Tushare，确认账号有每日指标权限后点「每日指标」。"

// basicsMissingMsg 同上，按有没有配置 token 区分：已经配了 token 还说"需要配置"，会让人以为配置没生效——
// 这时候缺的是额度（接口限频，拒绝同样计数），不是 token。
func (s *Server) basicsMissingMsg() string {
	enabled := s.Cfg.BasicsEnabled
	if !enabled && s.DB != nil {
		// 配置在行情服务内即时生效，策略只读取能力开关。
		s.DB.Raw("SELECT enabled FROM market_source_status WHERE provider = 'tushare'").Scan(&enabled)
	}
	if !enabled {
		return basicsMissing
	}
	return "库里还没有任何截面。请到「运行状态」检查每日指标权限和剩余额度。服务运行期间会定时检查，优先获取最新数据。"
}

// basicsMissingForBacktest 回测区间里一个可用的截面都没有时的提示。库里已经有截面、只是不在回测区间的决策日上时，
// 不能再说"库里还没有任何截面"（2026-12-07 第一期真实截面入库后，两个月的回测区间仍然没有截面可用）：
// 要说清楚现有哪几期、历史决策日补到了哪一步。
func (s *Server) basicsMissingForBacktest(ctx context.Context) string {
	var agg struct {
		First, Last string
		N           int64
	}
	if err := s.DB.WithContext(ctx).Raw(`SELECT MIN(trade_date) AS first, MAX(trade_date) AS last, COUNT(DISTINCT trade_date) AS n FROM stock_basics`).
		Scan(&agg).Error; err != nil || agg.N == 0 {
		return s.basicsMissingMsg()
	}
	have, candidates := 0, 0
	if prog, err := database.LoadBasicsProgress(ctx, s.DB, "", s.now()); err == nil {
		have, candidates = prog.Have, prog.Candidates
	}
	return fmt.Sprintf("回测区间里的决策日还没有每日指标截面（库里目前只有 %s ~ %s 的 %d 期；历史决策日已补 %d / %d 个）："+
		"Tushare 对该接口限 1 次/小时、5 次/天，系统每天自动补几个决策日，稍后再回测就能覆盖更长的区间",
		agg.First, agg.Last, agg.N, have, candidates)
}

// basicsMaxStaleDays 每日指标截面相对决策日最多可以旧多少个自然日。
// 推荐生成当晚的截面偶尔还没同步到（接口限 1 次/小时、5 次/天），用前一两天的股息率 / 市值排序影响不大；
// 旧得太多就宁可报错，也不拿过期的数据选"小市值"。
const basicsMaxStaleDays = 10

// basicsFresh 截面日期相对决策日是否还算新鲜。
func basicsFresh(snapshotDate, date string) bool {
	if len(snapshotDate) != 10 || len(date) != 10 {
		return false
	}
	d, err1 := time.ParseInLocation("2006-01-02", date, time.Local)
	snap, err2 := time.ParseInLocation("2006-01-02", snapshotDate, time.Local)
	if err1 != nil || err2 != nil || snap.After(d) {
		return false
	}
	return d.Sub(snap) <= basicsMaxStaleDays*24*time.Hour
}

// latestBasicsOnOrBefore 取不晚于 date 的最近一期每日指标截面，返回截面与它的日期。
// 调用方要再用 basicsFresh 判断它够不够新。
func (s *Server) latestBasicsOnOrBefore(ctx context.Context, date string) (map[string]database.StockBasic, string, error) {
	var snapDate string
	err := s.DB.WithContext(ctx).Model(&database.StockBasic{}).
		Where("trade_date <= ?", date).Order("trade_date DESC").Limit(1).
		Pluck("trade_date", &snapDate).Error
	if err != nil || snapDate == "" {
		return nil, "", err
	}
	m, err := s.basicsOnDate(ctx, snapDate)
	return m, snapDate, err
}

// basicsOnDate 某日的每日指标截面。
func (s *Server) basicsOnDate(ctx context.Context, date string) (map[string]database.StockBasic, error) {
	var rows []database.StockBasic
	if err := s.DB.WithContext(ctx).Where("trade_date = ?", date).Find(&rows).Error; err != nil {
		return nil, err
	}
	m := make(map[string]database.StockBasic, len(rows))
	for _, b := range rows {
		m[b.StockCode] = b
	}
	return m, nil
}
