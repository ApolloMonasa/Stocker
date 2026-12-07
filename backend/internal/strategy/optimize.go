// Package strategy 的组合优化：最优夏普（tangency）权重求解与整手资金分配。
// 口径见 docs/data-conventions.md：
//   - 收益率用前复权周收益（每周最后交易日收盘对收盘）；手数用最新不复权收盘（真实价格）。
//   - 期望收益向候选池均值收缩，协方差向对角收缩（k≤10、T≈104 下的稳健化）。
//   - 仅多头（A股现货），权重和为 1，单股上限 cap。
package strategy

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"stocker/backend/pkg/database"
)

const (
	optLookbackWeeks  = 104 // 默认回看周数（约 2 年）
	optMinWeeks       = 52  // 低于此样本量的股票按"零相关+自身方差"保守近似
	optMuShrink       = 0.6 // μ 收缩到候选池均值的比例
	optCovDiagShrink  = 0.2 // Σ 收缩到对角的比例
	optWinsorLo       = 0.01
	optWinsorHi       = 0.99
	optLotSize        = 100 // A 股一手
	optDefaultMaxW    = 0.4
	optMaxCodes       = 10
	optGradIterations = 400
)

// OptimizeParams 组合优化输入。
type OptimizeParams struct {
	Codes         []string // 候选（手动模式 = 用户勾选的子集；自动模式 = 全量候选池）
	Budget        float64  // 总预算（元）；0 = 不计算手数
	LookbackWeeks int      // 0 = 默认 104
	MaxWeight     float64  // 单股权重上限；0 = 默认 0.4
	AutoPick      bool     // true = 在预算约束（每只至少一手）下遍历子集找夏普最高
}

// PortfolioAsset 单资产结果。
type PortfolioAsset struct {
	Code         string
	Name         string
	Industry     string
	Weight       float64 // 优化权重
	Price        float64 // 最新不复权收盘（真实价格）
	Shares       int64   // 建议股数（整百；0 = 预算不足一手）
	Amount       float64 // Shares × Price
	ActualWeight float64 // 整手后实际权重
	ExpRetWeek   float64 // 收缩后期望周收益
	ShortSample  bool    // 周样本 < 52
}

// OptimizeResult 组合优化输出。
type OptimizeResult struct {
	Assets           []PortfolioAsset // 按权重降序
	Sharpe           float64          // 年化（rf 扣除）
	ExpRetAnnual     float64
	VolAnnual        float64
	EqualSharpe      float64 // 等权组合对照
	CashLeft         float64
	WeeksUsed        int
	SubsetsEvaluated int // 自动模式评估的可行子集数
}

// weeklyReturns 按公共时间线对齐的周收益（NaN = 该股该周无观测）。
type weeklyReturns struct {
	weeks []string    // "2026-W38" 升序
	rets  [][]float64 // [股票][周] 周收益，已 winsorize
	means []float64
}

// loadWeeklyReturns 加载候选股的前复权周收益与真实现价。
func (s *Server) loadWeeklyReturns(ctx context.Context, codes []string, lookback int) (*weeklyReturns, map[string]float64, error) {
	if lookback <= 0 {
		lookback = optLookbackWeeks
	}
	cutoff := time.Now().AddDate(0, 0, -(lookback*7 + 40)).Format("2006-01-02")

	type barRow struct {
		StockCode string
		TradeDate string
		Close     float64
		AdjFactor float64
	}
	var rows []barRow
	if err := s.DB.WithContext(ctx).
		Model(&database.DailyBar{}).
		Select("stock_code", "trade_date", "close", "adj_factor").
		Where("stock_code IN ? AND trade_date >= ?", codes, cutoff).
		Order("stock_code, trade_date").Find(&rows).Error; err != nil {
		return nil, nil, err
	}

	perStock := make(map[string][]barRow, len(codes))
	for _, r := range rows {
		perStock[r.StockCode] = append(perStock[r.StockCode], r)
	}

	// 每只股票：周重采样（每周最后交易日）→ 前复权周收盘 → ffwd 补停牌整周
	weekClose := make(map[string]map[string]float64, len(codes)) // code -> week -> qfq close
	rawPrices := make(map[string]float64, len(codes))
	for _, code := range codes {
		bars := perStock[code]
		if len(bars) == 0 {
			return nil, nil, fmt.Errorf("股票 %s 无行情数据", code)
		}
		rawPrices[code] = bars[len(bars)-1].Close // 最新不复权收盘 = 真实现价
		latestAdj := bars[len(bars)-1].AdjFactor
		if latestAdj <= 0 {
			latestAdj = 1
		}
		lastAdj := 1.0
		lastWeek := ""
		m := make(map[string]float64, lookback+8)
		for _, b := range bars {
			if b.AdjFactor > 0 {
				lastAdj = b.AdjFactor
			}
			wk := isoWeekOf(b.TradeDate)
			if lastWeek != "" && wk != lastWeek {
				// 跳过整周停牌：上一周收盘前复权值沿用（收益 0）
				fillSuspendedWeeks(m, lastWeek, wk)
			}
			m[wk] = b.Close * lastAdj / latestAdj // 同周后到的 bar 覆盖 → 保留最后交易日
			lastWeek = wk
		}
		weekClose[code] = m
	}

	// 公共时间线 = 周并集
	wset := map[string]bool{}
	for _, m := range weekClose {
		for w := range m {
			wset[w] = true
		}
	}
	weeks := make([]string, 0, len(wset))
	for w := range wset {
		weeks = append(weeks, w)
	}
	sort.Strings(weeks)

	n := len(codes)
	rets := make([][]float64, n)
	for i, code := range codes {
		m := weekClose[code]
		r := make([]float64, len(weeks))
		prev, hasPrev := math.NaN(), false
		for t, w := range weeks {
			c, ok := m[w]
			if ok && hasPrev && prev > 0 && c > 0 {
				r[t] = c/prev - 1
			} else {
				r[t] = math.NaN()
			}
			if ok {
				prev, hasPrev = c, true
			}
		}
		rets[i] = winsorizeNaN(r, optWinsorLo, optWinsorHi)
	}

	means := make([]float64, n)
	for i, r := range rets {
		sum, cnt := 0.0, 0
		for _, v := range r {
			if !math.IsNaN(v) {
				sum += v
				cnt++
			}
		}
		if cnt > 0 {
			means[i] = sum / float64(cnt)
		}
	}
	return &weeklyReturns{weeks: weeks, rets: rets, means: means}, rawPrices, nil
}

// fillSuspendedWeeks 停牌整周用上周前复权收盘填充（该周收益为 0）。
func fillSuspendedWeeks(m map[string]float64, fromWeek, toWeek string) {
	yf, wf, okf := parseISOWeek(fromWeek)
	_, _, okt := parseISOWeek(toWeek)
	if !okf || !okt {
		return
	}
	c, ok := m[fromWeek]
	if !ok {
		return
	}
	for y, w := yf, wf; ; {
		w++
		if w > weeksInYear(y) {
			w = 1
			y++
		}
		key := fmt.Sprintf("%d-W%02d", y, w)
		if key >= toWeek {
			break
		}
		m[key] = c
	}
}

func isoWeekOf(date string) string {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		return ""
	}
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

func parseISOWeek(s string) (int, int, bool) {
	var y, w int
	if _, err := fmt.Sscanf(s, "%d-W%d", &y, &w); err != nil || y < 1990 || w < 1 || w > 53 {
		return 0, 0, false
	}
	return y, w, true
}

// weeksInYear 该 ISO 年的周数（52 或 53）：12 月 28 日恒在最后一周。
func weeksInYear(y int) int {
	_, w := time.Date(y, 12, 28, 0, 0, 0, 0, time.Local).ISOWeek()
	return w
}

// winsorizeNaN 按分位截尾（忽略 NaN）。
func winsorizeNaN(r []float64, lo, hi float64) []float64 {
	vals := make([]float64, 0, len(r))
	for _, v := range r {
		if !math.IsNaN(v) {
			vals = append(vals, v)
		}
	}
	if len(vals) < 10 {
		return r
	}
	sort.Float64s(vals)
	loV := vals[int(float64(len(vals)-1)*lo)]
	hiV := vals[int(float64(len(vals)-1)*hi)]
	out := make([]float64, len(r))
	for i, v := range r {
		switch {
		case math.IsNaN(v):
			out[i] = v
		case v < loV:
			out[i] = loV
		case v > hiV:
			out[i] = hiV
		default:
			out[i] = v
		}
	}
	return out
}

// estimateMuCov 收缩估计：μ 向候选池均值收缩；Σ 向对角收缩；短样本股零相关近似。
func estimateMuCov(wr *weeklyReturns) (mu []float64, sigma [][]float64, shortFlags []bool) {
	n := len(wr.rets)
	mu = make([]float64, n)
	grand := 0.0
	for _, m := range wr.means {
		grand += m
	}
	grand /= float64(n)

	sigma = make([][]float64, n)
	shortFlags = make([]bool, n)
	for i := 0; i < n; i++ {
		mu[i] = (1-optMuShrink)*wr.means[i] + optMuShrink*grand
		sigma[i] = make([]float64, n)
	}

	for i := 0; i < n; i++ {
		cnt := 0
		for _, v := range wr.rets[i] {
			if !math.IsNaN(v) {
				cnt++
			}
		}
		shortFlags[i] = cnt < optMinWeeks
	}
	for i := 0; i < n; i++ {
		for j := i; j < n; j++ {
			var cov float64
			if i == j || (!shortFlags[i] && !shortFlags[j]) {
				// 成对完整样本协方差
				sumXY, sumX, sumY := 0.0, 0.0, 0.0
				cnt := 0
				for t := range wr.weeks {
					x, y := wr.rets[i][t], wr.rets[j][t]
					if math.IsNaN(x) || math.IsNaN(y) {
						continue
					}
					sumXY += x * y
					sumX += x
					sumY += y
					cnt++
				}
				if cnt > 1 {
					cov = (sumXY - sumX*sumY/float64(cnt)) / float64(cnt-1)
				}
			} // 短样本相关：保持 0
			if i == j && cov <= 0 {
				cov = 1e-8 // 数值兜底，避免奇异
			}
			sigma[i][j] = cov
			sigma[j][i] = cov
		}
	}
	// 对角收缩
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if i != j {
				sigma[i][j] *= (1 - optCovDiagShrink)
			}
		}
	}
	return mu, sigma, shortFlags
}

// solveLin 高斯消元（部分主元）解 A·x = b，k≤10 足够。
func solveLin(A [][]float64, b []float64) []float64 {
	n := len(b)
	M := make([][]float64, n)
	for i := range M {
		M[i] = append([]float64{}, A[i]...)
		M[i] = append(M[i], b[i])
	}
	for col := 0; col < n; col++ {
		pivot := col
		for r := col + 1; r < n; r++ {
			if math.Abs(M[r][col]) > math.Abs(M[pivot][col]) {
				pivot = r
			}
		}
		if math.Abs(M[pivot][col]) < 1e-14 {
			return nil
		}
		M[col], M[pivot] = M[pivot], M[col]
		for r := 0; r < n; r++ {
			if r == col {
				continue
			}
			f := M[r][col] / M[col][col]
			for c := col; c <= n; c++ {
				M[r][c] -= f * M[col][c]
			}
		}
	}
	x := make([]float64, n)
	for i := range x {
		x[i] = M[i][n] / M[i][i]
	}
	return x
}

func portStats(w, mu []float64, sigma [][]float64, rfAnn float64) (expAnn, volAnn, sharpe float64) {
	n := len(w)
	expW, varW := 0.0, 0.0
	for i := 0; i < n; i++ {
		expW += w[i] * mu[i]
		for j := 0; j < n; j++ {
			varW += w[i] * w[j] * sigma[i][j]
		}
	}
	expAnn = expW * 52
	volAnn = math.Sqrt(math.Max(varW, 0) * 52)
	if volAnn > 1e-10 {
		sharpe = (expAnn - rfAnn) / volAnn
	}
	return
}

// projectCapSimplex 精确投影到 {w≥0, Σw=1, w≤cap}：
// w_i = clip(x_i−τ, 0, cap)，二分求 τ 使投影后和为 1（Duchi et al. 的有界单纯形投影）。
func projectCapSimplex(w []float64, cap float64) {
	n := len(w)
	if cap*float64(n) < 1 {
		cap = 1/float64(n) + 1e-9 // 上限不可行时退化为等权可行点
	}
	sumClipped := func(tau float64) float64 {
		s := 0.0
		for _, v := range w {
			s += math.Min(cap, math.Max(0, v-tau))
		}
		return s
	}
	lo, hi := -1e9, 1e9 // sumClipped(lo) ≥ 1 ≥ sumClipped(hi)
	for i := 0; i < 100; i++ {
		if mid := (lo + hi) / 2; sumClipped(mid) > 1 {
			lo = mid
		} else {
			hi = mid
		}
	}
	tau := (lo + hi) / 2
	for i := range w {
		w[i] = math.Min(cap, math.Max(0, w[i]-tau))
	}
}

func sharpeOf(w, mu []float64, sigma [][]float64, rfAnn float64) float64 {
	_, _, sh := portStats(w, mu, sigma, rfAnn)
	return sh
}

// maxSharpeWeights long-only 最大夏普权重：解析 tangency 起点 + 投影梯度精化，多起点取优。
func maxSharpeWeights(mu []float64, sigma [][]float64, rfAnn, cap float64) []float64 {
	n := len(mu)
	rfW := rfAnn / 52

	starts := [][]float64{equalWeights(n)}
	if x := solveLin(sigma, subScalar(mu, rfW)); x != nil {
		w := make([]float64, n)
		sum := 0.0
		for i := range x { // 负值截零（long-only 近似起点）
			w[i] = math.Max(0, x[i])
			sum += w[i]
		}
		if sum > 1e-12 {
			for i := range w {
				w[i] /= sum
			}
			starts = append(starts, w)
		}
	}
	for k := 0; k < n; k++ { // 顶格单资产起点
		w := equalWeights(n)
		w[k] = cap
		projectCapSimplex(w, cap)
		starts = append(starts, w)
	}

	best := equalWeights(n)
	bestSh := sharpeOf(best, mu, sigma, rfAnn)
	for _, w0 := range starts {
		w := append([]float64{}, w0...)
		projectCapSimplex(w, cap)
		cur := sharpeOf(w, mu, sigma, rfAnn)
		step := 0.05
		for it := 0; it < optGradIterations; it++ {
			g := gradSharpe(w, mu, sigma, rfW)
			norm := 0.0
			for _, v := range g {
				norm += v * v
			}
			norm = math.Sqrt(norm)
			if norm < 1e-10 {
				break
			}
			trial := make([]float64, n)
			for i := range w {
				trial[i] = w[i] + step*g[i]/norm
			}
			projectCapSimplex(trial, cap)
			ts := sharpeOf(trial, mu, sigma, rfAnn)
			if ts > cur+1e-12 {
				w, cur = trial, ts
			} else {
				step *= 0.5
				if step < 1e-6 {
					break
				}
			}
		}
		if cur > bestSh {
			best, bestSh = append([]float64{}, w...), cur
		}
	}
	return best
}

// gradSharpe Sharpe 对 w 的梯度（周频口径）。
func gradSharpe(w, mu []float64, sigma [][]float64, rfW float64) []float64 {
	n := len(w)
	excess := 0.0
	sw := make([]float64, n)
	for i := 0; i < n; i++ {
		excess += w[i] * (mu[i] - rfW)
		for j := 0; j < n; j++ {
			sw[i] += sigma[i][j] * w[j]
		}
	}
	sd := math.Sqrt(math.Max(dotVec(sw, w), 1e-16))
	g := make([]float64, n)
	for i := 0; i < n; i++ {
		g[i] = (mu[i]-rfW)/sd - excess*sw[i]/(sd*sd*sd)
	}
	return g
}

func equalWeights(n int) []float64 {
	w := make([]float64, n)
	for i := range w {
		w[i] = 1 / float64(n)
	}
	return w
}

func subScalar(v []float64, s float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x - s
	}
	return out
}

func dotVec(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// OptimizePortfolioNow 组合优化入口。
func (s *Server) OptimizePortfolioNow(ctx context.Context, p OptimizeParams) (*OptimizeResult, error) {
	// 去重 + 归一化（兼容 "600519.SH" 写法，库内为裸代码）
	seen := map[string]bool{}
	codes := make([]string, 0, len(p.Codes))
	for _, c := range p.Codes {
		if i := strings.IndexByte(c, '.'); i > 0 {
			c = c[:i]
		}
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		codes = append(codes, c)
	}
	if len(codes) < 2 {
		return nil, fmt.Errorf("至少需要 2 只候选股票")
	}
	if len(codes) > optMaxCodes {
		return nil, fmt.Errorf("候选数量最多 %d 只", optMaxCodes)
	}
	capW := p.MaxWeight
	if capW <= 0 || capW > 1 {
		capW = optDefaultMaxW
	}
	rfAnn := s.Cfg.RFAnnual

	wr, rawPrices, err := s.loadWeeklyReturns(ctx, codes, p.LookbackWeeks)
	if err != nil {
		return nil, err
	}
	mu, sigma, shortFlags := estimateMuCov(wr)

	names, industries := s.loadNames(ctx, codes)

	// 选子集
	var chosen []int
	subsets := 0
	if p.AutoPick {
		if p.Budget <= 0 {
			return nil, fmt.Errorf("自动选股模式需要预算（用于每只至少一手的可负担约束）")
		}
		chosen, subsets = s.bestAffordableSubset(codes, rawPrices, p.Budget, mu, sigma, rfAnn, capW)
		if len(chosen) < 2 {
			return nil, fmt.Errorf("预算不足以同时持有任意两只候选各一手")
		}
	} else {
		for i := range codes {
			chosen = append(chosen, i)
		}
	}

	// 子集上的估计量重排
	k := len(chosen)
	muK := make([]float64, k)
	sigK := make([][]float64, k)
	for a, i := range chosen {
		muK[a] = mu[i]
		sigK[a] = make([]float64, k)
		for b, j := range chosen {
			sigK[a][b] = sigma[i][j]
		}
	}
	w := maxSharpeWeights(muK, sigK, rfAnn, capW)
	expAnn, volAnn, sharpe := portStats(w, muK, sigK, rfAnn)
	eqW := equalWeights(k)
	_, _, eqSharpe := portStats(eqW, muK, sigK, rfAnn)

	res := &OptimizeResult{
		Sharpe: sharpe, ExpRetAnnual: expAnn, VolAnnual: volAnn,
		EqualSharpe: eqSharpe, WeeksUsed: len(wr.weeks) - 1,
		SubsetsEvaluated: subsets,
	}

	// 手数（真实价格）
	var amounts []float64
	if p.Budget > 0 {
		amounts = make([]float64, k)
		for a, i := range chosen {
			price := rawPrices[codes[i]]
			shares := int64(math.Floor(w[a]*p.Budget/price/optLotSize)) * optLotSize
			amounts[a] = float64(shares) * price
		}
		total := 0.0
		for _, amt := range amounts {
			total += amt
		}
		for a, i := range chosen {
			res.Assets = append(res.Assets, PortfolioAsset{
				Code: codes[i], Name: names[codes[i]], Industry: industries[codes[i]],
				Weight: w[a], Price: rawPrices[codes[i]], Shares: int64(amounts[a] / rawPrices[codes[i]]),
				Amount: amounts[a], ActualWeight: ternaryF(total > 0, amounts[a]/total, 0),
				ExpRetWeek: muK[a], ShortSample: shortFlags[i],
			})
		}
		res.CashLeft = p.Budget - total
		// 整手后实际组合指标（用实际权重重算，诚实呈现取整偏离）
		aw := make([]float64, k)
		for a := range aw {
			aw[a] = ternaryF(total > 0, amounts[a]/total, w[a])
		}
		res.ExpRetAnnual, res.VolAnnual, res.Sharpe = portStats(aw, muK, sigK, rfAnn)
	} else {
		for a, i := range chosen {
			res.Assets = append(res.Assets, PortfolioAsset{
				Code: codes[i], Name: names[codes[i]], Industry: industries[codes[i]],
				Weight: w[a], Price: rawPrices[codes[i]],
				ExpRetWeek: muK[a], ShortSample: shortFlags[i],
			})
		}
	}
	sort.Slice(res.Assets, func(a, b int) bool { return res.Assets[a].Weight > res.Assets[b].Weight })
	return res, nil
}

// bestAffordableSubset 自动选股：预算内（每只至少一手）遍历子集，返回夏普最高的子集。
func (s *Server) bestAffordableSubset(codes []string, prices map[string]float64, budget float64,
	mu []float64, sigma [][]float64, rfAnn, cap float64) ([]int, int) {
	n := len(codes)
	lotCost := make([]float64, n)
	for i, c := range codes {
		lotCost[i] = prices[c] * optLotSize
	}
	var bestIdx []int
	bestSh := math.Inf(-1)
	evaluated := 0
	for mask := 1; mask < (1 << n); mask++ {
		idx := make([]int, 0, n)
		cost := 0.0
		for i := 0; i < n; i++ {
			if mask&(1<<i) != 0 {
				idx = append(idx, i)
				cost += lotCost[i]
			}
		}
		if len(idx) < 2 || cost > budget {
			continue
		}
		evaluated++
		k := len(idx)
		if cap*float64(k) < 1 { // 该子集规模下上限不可行，跳过
			continue
		}
		muK := make([]float64, k)
		sigK := make([][]float64, k)
		for a, i := range idx {
			muK[a] = mu[i]
			sigK[a] = make([]float64, k)
			for b, j := range idx {
				sigK[a][b] = sigma[i][j]
			}
		}
		w := maxSharpeWeights(muK, sigK, rfAnn, cap)
		if sh := sharpeOf(w, muK, sigK, rfAnn); sh > bestSh {
			bestSh, bestIdx = sh, idx
		}
	}
	return bestIdx, evaluated
}

func (s *Server) loadNames(ctx context.Context, codes []string) (names, industries map[string]string) {
	names = make(map[string]string, len(codes))
	industries = make(map[string]string, len(codes))
	var stocks []database.Stock
	if err := s.DB.WithContext(ctx).Where("code IN ?", codes).Find(&stocks).Error; err != nil {
		return
	}
	for _, st := range stocks {
		names[st.Code] = st.Name
		industries[st.Code] = st.Industry
	}
	return
}

func ternaryF(cond bool, a, b float64) float64 {
	if cond {
		return a
	}
	return b
}
