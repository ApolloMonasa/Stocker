// 因子中性化：截面回归剥离规模（流动性代理）与行业暴露，取残差作为纯 alpha 因子。
// 思路来源：聚宽社区多因子标准流程 / 石川等《因子投资：方法与实践》。
//
// 规模变量说明：免费接口无股本字段，无法计算真实市值；此处以
// ln(20 日日均成交额) 的截面 z 值作为规模/流动性代理——大盘股成交额系统性更高，
// 与 ln(市值) 高度相关，且与池过滤同源（docs/data-conventions.md）。后续若接入
// 股本数据，只需在设计矩阵扩展一列风格变量。
package strategy

import "math"

// 中性化模式（strategies.params 的 neutralize 字段）。
const (
	NeutralizeNone          = "none"           // 默认：不做中性化，行为与历史版本一致
	NeutralizeStyleIndustry = "style_industry" // 剥离规模代理 + 行业哑变量
)

// styleNeutralizer 一次截面上的中性化器：设计矩阵固定（规模 + 行业），
// 对每个因子列向量 y 解 (X'X+λI)β = X'y，残差 y-Xβ 即中性化因子。
type styleNeutralizer struct {
	X     [][]float64    // n×k 设计矩阵：[截距, z(ln成交额), 行业哑变量...]
	rowOf map[string]int // code -> X 的行号（进入回归的样本）
	xtx   [][]float64    // X'X（含 ridge 对角），LU 分解缓存
	lu    [][]float64
	piv   []int
}

const (
	neutralSmallIndustry   = "__small__"   // 保留命名：小行业（<5 只）不设哑变量列，由截距吸收
	neutralUnknownIndustry = "__unknown__" // 行业字段为空的独立哑变量组
	minNeutralSample       = 150           // 有效样本下限：低于此规模回归噪声大于收益
	neutralRidge           = 1e-9          // 哑变量共线兜底（相对 X'X 对角均值缩放）
)

// buildStyleNeutralizer 用截面池构建中性化器；mode 非 style_industry 或数据不足时返回 nil（调用方跳过）。
func buildStyleNeutralizer(mode string, pool map[string]*StockSeries, raw map[string]RawFactors) *styleNeutralizer {
	if mode != NeutralizeStyleIndustry || len(pool) < minNeutralSample {
		return nil
	}
	// 行业分组：>=5 只的行业各占一列哑变量；空行业独立成组；小行业不设列（截距吸收）
	indCount := make(map[string]int, 32)
	for code, ss := range pool {
		if _, ok := raw[code]; ok {
			indCount[industryKey(ss)]++
		}
	}
	indCols := make([]string, 0, len(indCount))
	for ind, n := range indCount {
		if n >= 5 || ind == neutralUnknownIndustry {
			indCols = append(indCols, ind)
		}
	}
	// 排序保证哑变量列序确定（同截面结果可复现）
	for i := 1; i < len(indCols); i++ {
		for j := i; j > 0 && indCols[j] < indCols[j-1]; j-- {
			indCols[j], indCols[j-1] = indCols[j-1], indCols[j]
		}
	}
	colIdx := make(map[string]int, len(indCols))
	for i, ind := range indCols {
		colIdx[ind] = i
	}

	// 规模变量：z(ln(20 日日均成交额))
	lnAmt := make(map[string]float64, len(raw))
	for code, f := range raw {
		if f.AvgAmount > 0 {
			lnAmt[code] = math.Log(f.AvgAmount)
		} else {
			lnAmt[code] = math.NaN()
		}
	}
	scaleZ := zscoreMap(lnAmt)

	nz := &styleNeutralizer{rowOf: make(map[string]int, len(raw))}
	k := 2 + len(indCols)
	for code := range raw {
		z, ok := scaleZ[code]
		if !ok || math.IsNaN(z) {
			continue // 成交额缺失：不进回归，apply 时保留原值
		}
		row := make([]float64, k)
		row[0] = 1
		row[1] = z
		if ci, ok := colIdx[industryKey(pool[code])]; ok {
			row[2+ci] = 1
		}
		nz.rowOf[code] = len(nz.X)
		nz.X = append(nz.X, row)
	}
	if len(nz.X) < minNeutralSample || len(nz.X) <= k {
		return nil
	}
	nz.xtx = matXtX(nz.X)
	meanDiag := 0.0
	for i := range nz.xtx {
		meanDiag += nz.xtx[i][i]
	}
	meanDiag /= float64(k)
	if meanDiag <= 0 {
		meanDiag = 1
	}
	for i := range nz.xtx {
		nz.xtx[i][i] += neutralRidge * meanDiag
	}
	nz.lu, nz.piv = luDecompose(nz.xtx)
	if nz.lu == nil {
		return nil
	}
	return nz
}

// apply 对一组因子原始值做中性化，返回残差；中性化器为 nil 时原样返回。
// 因子值或规模代理缺失的股票保留原值（不惩罚数据缺失，分位环节自然处理）。
func (nz *styleNeutralizer) apply(vals map[string]float64) map[string]float64 {
	if nz == nil {
		return vals
	}
	// 有效样本（进入回归矩阵且因子值非 NaN）
	rows := make([]int, 0, len(nz.rowOf))
	y := make([]float64, 0, len(nz.rowOf))
	for code, i := range nz.rowOf {
		if v, ok := vals[code]; ok && !math.IsNaN(v) {
			rows = append(rows, i)
			y = append(y, v)
		}
	}
	if len(rows) < minNeutralSample {
		return vals
	}
	k := len(nz.xtx)
	xty := make([]float64, k)
	for j, i := range rows {
		row := nz.X[i]
		v := y[j]
		for c := 0; c < k; c++ {
			if row[c] != 0 {
				xty[c] += row[c] * v
			}
		}
	}
	beta, ok := luSolve(nz.lu, nz.piv, xty)
	if !ok {
		return vals
	}
	out := make(map[string]float64, len(vals))
	for code, v := range vals {
		i, inReg := nz.rowOf[code]
		if !inReg || math.IsNaN(v) {
			out[code] = v
			continue
		}
		row := nz.X[i]
		pred := 0.0
		for c := 0; c < k; c++ {
			if row[c] != 0 {
				pred += row[c] * beta[c]
			}
		}
		out[code] = v - pred
	}
	return out
}

// industryKey 股票的行业键：空行业归 __unknown__。
func industryKey(ss *StockSeries) string {
	if ss.Stock.Industry == "" {
		return neutralUnknownIndustry
	}
	return ss.Stock.Industry
}

// zscoreMap 截面 z 标准化（忽略 NaN；样本 <2 或零方差时有效值映射为 0）。
func zscoreMap(vals map[string]float64) map[string]float64 {
	sum, sumSq, n := 0.0, 0.0, 0
	for _, v := range vals {
		if !math.IsNaN(v) {
			sum += v
			sumSq += v * v
			n++
		}
	}
	out := make(map[string]float64, len(vals))
	if n < 2 {
		for k := range vals {
			out[k] = math.NaN()
		}
		return out
	}
	m := sum / float64(n)
	variance := sumSq/float64(n) - m*m
	std := 0.0
	if variance > 0 {
		std = math.Sqrt(variance)
	}
	for k, v := range vals {
		switch {
		case math.IsNaN(v):
			out[k] = math.NaN()
		case std == 0:
			out[k] = 0
		default:
			out[k] = (v - m) / std
		}
	}
	return out
}

// matXtX 计算 X'X（对称，只算上三角再镜像）。
func matXtX(x [][]float64) [][]float64 {
	n := len(x)
	if n == 0 {
		return nil
	}
	k := len(x[0])
	a := make([][]float64, k)
	for i := range a {
		a[i] = make([]float64, k)
	}
	for _, row := range x {
		for c1 := 0; c1 < k; c1++ {
			if row[c1] == 0 {
				continue
			}
			for c2 := c1; c2 < k; c2++ {
				a[c1][c2] += row[c1] * row[c2]
			}
		}
	}
	for c1 := 1; c1 < k; c1++ {
		for c2 := 0; c2 < c1; c2++ {
			a[c1][c2] = a[c2][c1]
		}
	}
	return a
}

// luDecompose 带部分主元的 LU 分解（PA=LU）。奇异返回 (nil, nil)。
func luDecompose(a [][]float64) ([][]float64, []int) {
	n := len(a)
	m := make([][]float64, n)
	for i := range m {
		m[i] = append([]float64(nil), a[i]...)
	}
	piv := make([]int, n)
	for i := range piv {
		piv[i] = i
	}
	for c := 0; c < n; c++ {
		maxRow, maxAbs := c, math.Abs(m[c][c])
		for r := c + 1; r < n; r++ {
			if v := math.Abs(m[r][c]); v > maxAbs {
				maxAbs, maxRow = v, r
			}
		}
		if maxAbs < 1e-12 {
			return nil, nil
		}
		if maxRow != c {
			m[c], m[maxRow] = m[maxRow], m[c]
			piv[c], piv[maxRow] = piv[maxRow], piv[c]
		}
		pivot := m[c][c]
		for r := c + 1; r < n; r++ {
			f := m[r][c] / pivot
			m[r][c] = f
			if f == 0 {
				continue
			}
			for k2 := c + 1; k2 < n; k2++ {
				m[r][k2] -= f * m[c][k2]
			}
		}
	}
	return m, piv
}

// luSolve 用预分解 LU 解 A·x=b（b 长度须等于 n）。奇异返回 false。
func luSolve(lu [][]float64, piv []int, b []float64) ([]float64, bool) {
	n := len(lu)
	if len(b) != n {
		return nil, false
	}
	x := make([]float64, n)
	for i := 0; i < n; i++ {
		x[i] = b[piv[i]]
	}
	for i := 0; i < n; i++ { // 前代 Ly=Pb
		for j := 0; j < i; j++ {
			x[i] -= lu[i][j] * x[j]
		}
	}
	for i := n - 1; i >= 0; i-- { // 回代 Ux=y
		if math.Abs(lu[i][i]) < 1e-12 {
			return nil, false
		}
		for j := i + 1; j < n; j++ {
			x[i] -= lu[i][j] * x[j]
		}
		x[i] /= lu[i][i]
	}
	return x, true
}
