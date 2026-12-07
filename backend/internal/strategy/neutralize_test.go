package strategy

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"stocker/backend/pkg/database"
)

// mkNeutralFixture 合成截面：3 行业 × nPer 只，成交额对数均匀铺开，
// 行业间存在系统偏移，用于验证中性化对规模/行业暴露的剥离。
func mkNeutralFixture(nPer int) (pool map[string]*StockSeries, raw map[string]RawFactors, lnAmt map[string]float64) {
	rng := rand.New(rand.NewSource(42))
	inds := []string{"银行", "白酒", "半导体"}
	pool, raw, lnAmt = make(map[string]*StockSeries), make(map[string]RawFactors), make(map[string]float64)
	i := 0
	for _, ind := range inds {
		for j := 0; j < nPer; j++ {
			code := fmt.Sprintf("%s%03d", ind, j)
			la := 19 + rng.Float64()*4 // ln 成交额 ∈ [19,23)，约 1.8亿~10亿
			amt := math.Exp(la)
			pool[code] = &StockSeries{Stock: database.Stock{Code: code, Industry: ind}}
			raw[code] = RawFactors{AvgAmount: amt}
			lnAmt[code] = la
			i++
		}
	}
	return pool, raw, lnAmt
}

// pearson 两截面向量的 Pearson 相关系数（按 key 对齐，跳过 NaN）。
func pearson(a, b map[string]float64) float64 {
	var xs, ys []float64
	for k, av := range a {
		if bv, ok := b[k]; ok && !math.IsNaN(av) && !math.IsNaN(bv) {
			xs, ys = append(xs, av), append(ys, bv)
		}
	}
	n := float64(len(xs))
	if n < 3 {
		return math.NaN()
	}
	var sx, sy, sxx, syy, sxy float64
	for i := range xs {
		sx += xs[i]
		sy += ys[i]
		sxx += xs[i] * xs[i]
		syy += ys[i] * ys[i]
		sxy += xs[i] * ys[i]
	}
	cov := sxy - sx*sy/n
	va := sxx - sx*sx/n
	vb := syy - sy*sy/n
	if va <= 0 || vb <= 0 {
		return math.NaN()
	}
	return cov / math.Sqrt(va*vb)
}

// corrWithIndustryDummy 残差与"是否属于某行业"哑变量的相关系数（衡量剩余行业暴露）。
func corrWithIndustryDummy(resid map[string]float64, pool map[string]*StockSeries, ind string) float64 {
	dummy := make(map[string]float64, len(pool))
	for code, ss := range pool {
		if industryKey(ss) == ind {
			dummy[code] = 1
		} else {
			dummy[code] = 0
		}
	}
	return pearson(resid, dummy)
}

func TestNeutralizeRemovesStyleAndIndustryExposure(t *testing.T) {
	pool, raw, lnAmt := mkNeutralFixture(120) // 360 只 > minNeutralSample
	nz := buildStyleNeutralizer(NeutralizeStyleIndustry, pool, raw)
	if nz == nil {
		t.Fatal("neutralizer should build with 360 samples")
	}
	// y = 1.2·z(lnAmt) + 行业偏移 + 小噪声：含强规模与行业暴露
	offset := map[string]float64{"银行": 0.9, "白酒": -0.7, "半导体": 0.3}
	scaleZ := zscoreMap(lnAmt)
	y := make(map[string]float64, len(raw))
	for code := range raw {
		noise := 0.05 * (float64(int(code[len(code)-1])%7) - 3) / 3 // 确定性微扰
		y[code] = 1.2*scaleZ[code] + offset[industryKey(pool[code])] + noise
	}
	resid := nz.apply(y)

	// 1) 规模暴露：残差与 z(ln成交额) 相关性应接近 0
	if rho := pearson(resid, scaleZ); math.Abs(rho) > 0.05 {
		t.Fatalf("residual corr with scale = %.4f, want |rho|<0.05", rho)
	}
	// 2) 行业暴露：残差与行业哑变量的相关性应接近 0
	for _, ind := range []string{"银行", "白酒", "半导体"} {
		if rho := corrWithIndustryDummy(resid, pool, ind); math.Abs(rho) > 0.05 {
			t.Fatalf("residual corr with industry[%s] = %.4f, want |rho|<0.05", ind, rho)
		}
	}
	// 3) 未中性化的原始 y 与两者相关性显著（对照，验证测试本身有区分度）
	if rho := pearson(y, scaleZ); math.Abs(rho) < 0.5 {
		t.Fatalf("raw y should correlate with scale, got %.4f", rho)
	}
}

func TestNeutralizeModeNoneAndSmallSample(t *testing.T) {
	pool, raw, _ := mkNeutralFixture(30) // 90 只 < minNeutralSample
	if nz := buildStyleNeutralizer(NeutralizeStyleIndustry, pool, raw); nz != nil {
		t.Fatal("small sample should refuse to build neutralizer")
	}
	pool2, raw2, _ := mkNeutralFixture(120)
	if nz := buildStyleNeutralizer(NeutralizeNone, pool2, raw2); nz != nil {
		t.Fatal("mode none should return nil neutralizer")
	}
}

func TestNeutralizeApplyPreservesNaNAndMissing(t *testing.T) {
	pool, raw, _ := mkNeutralFixture(120)
	// 制造一只成交额缺失的股票
	raw["缺失01"] = RawFactors{AvgAmount: 0}
	pool["缺失01"] = &StockSeries{Stock: database.Stock{Code: "缺失01", Industry: "银行"}}

	nz := buildStyleNeutralizer(NeutralizeStyleIndustry, pool, raw)
	if nz == nil {
		t.Fatal("neutralizer should build")
	}
	vals := map[string]float64{"银行000": 1.5, "白酒001": math.NaN(), "缺失01": 2.0}
	out := nz.apply(vals)
	if !math.IsNaN(out["白酒001"]) {
		t.Fatalf("NaN should stay NaN, got %v", out["白酒001"])
	}
	if out["缺失01"] != 2.0 {
		t.Fatalf("stock outside regression keeps original value, got %v", out["缺失01"])
	}
}

func TestLUDecomposeSolve(t *testing.T) {
	// 常规可逆矩阵
	A := [][]float64{{4, 2}, {2, 3}}
	lu, piv := luDecompose(A)
	if lu == nil {
		t.Fatal("LU failed on invertible matrix")
	}
	x, ok := luSolve(lu, piv, []float64{8, 7}) // 2x+y=4, 2x+3y=7 → (1.25, 1.5)
	if !ok || !almostEqualF(x[0], 1.25) || !almostEqualF(x[1], 1.5) {
		t.Fatalf("luSolve = %v ok=%v, want (1.25,1.5)", x, ok)
	}
	// 奇异矩阵：两行成比例
	if lu2, _ := luDecompose([][]float64{{1, 2}, {2, 4}}); lu2 != nil {
		t.Fatal("singular matrix should fail LU")
	}
	// 零向量右端
	x0, ok := luSolve(lu, piv, []float64{0, 0})
	if !ok || !almostEqualF(x0[0], 0) || !almostEqualF(x0[1], 0) {
		t.Fatalf("luSolve zero b = %v, want (0,0)", x0)
	}
}

func TestZscoreMap(t *testing.T) {
	vals := map[string]float64{"a": 1, "b": 2, "c": 3, "n": math.NaN()}
	z := zscoreMap(vals)
	// 手工：mean=2, 样本std=sqrt(2/3)
	std := math.Sqrt(2.0 / 3.0)
	for k, want := range map[string]float64{"a": -1 / std, "b": 0, "c": 1 / std} {
		if !almostEqualF(z[k], want) {
			t.Fatalf("z[%s] = %v, want %v", k, z[k], want)
		}
	}
	if !math.IsNaN(z["n"]) {
		t.Fatalf("NaN input should map to NaN, got %v", z["n"])
	}
	// 零方差：全部映射 0
	z2 := zscoreMap(map[string]float64{"a": 5, "b": 5})
	if z2["a"] != 0 || z2["b"] != 0 {
		t.Fatalf("zero-variance should map to 0, got %v", z2)
	}
}
