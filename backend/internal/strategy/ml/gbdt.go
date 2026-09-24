package ml

import (
	"encoding/json"
	"math"
	"math/rand"
	"sort"
)

// ------------------------------------------------------------
// 梯度提升树（二分类）：直方图分裂 + shrinkage + 行/列采样 + 早停。
// 参考 LightGBM 核心机制（直方图分箱、叶子 L2、特征子采样），
// 纯 Go 实现，无外部依赖。
// ------------------------------------------------------------

// GBDTConfig 训练超参。
type GBDTConfig struct {
	NTrees    int     `json:"n_trees"`
	LR        float64 `json:"lr"`
	MaxDepth  int     `json:"max_depth"`
	MinLeaf   int     `json:"min_leaf"`
	Lambda    float64 `json:"lambda"`
	Subsample float64 `json:"subsample"`
	Colsample float64 `json:"colsample"`
	MaxBins   int     `json:"max_bins"`
	EarlyStop int     `json:"early_stop"`
	Seed      int64   `json:"seed"`
}

func DefaultGBDTConfig() GBDTConfig {
	return GBDTConfig{NTrees: 300, LR: 0.05, MaxDepth: 5, MinLeaf: 40,
		Lambda: 1.0, Subsample: 0.8, Colsample: 0.8, MaxBins: 64, EarlyStop: 30, Seed: 42}
}

// treeNode 回归树节点。叶子 Feature=-1。
type treeNode struct {
	Feature int       `json:"f"`
	Bin     int       `json:"b"`
	Left    *treeNode `json:"l,omitempty"`
	Right   *treeNode `json:"r,omitempty"`
	Leaf    float64   `json:"v"`
}

// GBDTModel 训练后的模型。
type GBDTModel struct {
	Config            GBDTConfig  `json:"config"`
	Trees             []*treeNode `json:"trees"`
	BinEdges          [][]float64 `json:"bin_edges"`
	Base              float64     `json:"base"`
	FeatureNames      []string    `json:"feature_names"`
	FeatureImportance []float64   `json:"feature_importance"`
	TrainLogloss      float64     `json:"train_logloss"`
	ValLogloss        float64     `json:"val_logloss"`
	ValAUC            float64     `json:"val_auc"`
	BestIter          int         `json:"best_iter"`
}

// fitBins 每特征等频分箱，返回上边界（不含）。NaN 样本跳过统计。
func fitBins(x [][]float64, maxBins int) [][]float64 {
	d := len(x[0])
	edges := make([][]float64, d)
	vals := make([]float64, len(x))
	for j := 0; j < d; j++ {
		k := 0
		for i := range x {
			if !math.IsNaN(x[i][j]) {
				vals[k] = x[i][j]
				k++
			}
		}
		col := vals[:k]
		sort.Float64s(col)
		var e []float64
		step := float64(k) / float64(maxBins)
		next := step
		for i, v := range col {
			if float64(i+1) >= next && (len(e) == 0 || v > e[len(e)-1]) {
				e = append(e, v)
				next += step
			}
		}
		edges[j] = e
	}
	return edges
}

// binIndex 二分返回 v 所在 bin（0..len(edges)）。
func binIndex(v float64, edges []float64) int {
	lo, hi := 0, len(edges)
	for lo < hi {
		mid := (lo + hi) / 2
		if v <= edges[mid] {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

func binize(x [][]float64, edges [][]float64) [][]int {
	out := make([][]int, len(x))
	for i, row := range x {
		r := make([]int, len(row))
		for j, v := range row {
			if math.IsNaN(v) {
				r[j] = 0
				continue
			}
			r[j] = binIndex(v, edges[j])
		}
		out[i] = r
	}
	return out
}

// TrainGBDT 训练二分类 GBDT（logloss，Newton 叶子）。
func TrainGBDT(cfg GBDTConfig, featureNames []string,
	trainX [][]float64, trainY []float64, valX [][]float64, valY []float64) *GBDTModel {

	edges := fitBins(trainX, cfg.MaxBins)
	Xb := binize(trainX, edges)
	n, d := len(Xb), len(Xb[0])
	var vXb [][]int
	if len(valX) > 0 {
		vXb = binize(valX, edges)
	}

	pos := 0.0
	for _, y := range trainY {
		pos += y
	}
	p := clamp01(pos/float64(n) + 1e-6)
	base := math.Log(p/(1-p) + 1e-12)
	F := make([]float64, n)
	for i := range F {
		F[i] = base
	}

	rng := rand.New(rand.NewSource(cfg.Seed))
	m := &GBDTModel{Config: cfg, BinEdges: edges, Base: base,
		FeatureNames: featureNames, FeatureImportance: make([]float64, d)}

	g := make([]float64, n)
	h := make([]float64, n)
	bestLL := math.Inf(1)
	bestTrees := 0
	bad := 0

	for t := 0; t < cfg.NTrees; t++ {
		for i := 0; i < n; i++ {
			sg := sigmoid(F[i])
			g[i] = sg - trainY[i]
			h[i] = math.Max(sg*(1-sg), 1e-9)
		}
		rowIdx := make([]int, 0, n)
		for i := 0; i < n; i++ {
			if cfg.Subsample >= 1 || rng.Float64() < cfg.Subsample {
				rowIdx = append(rowIdx, i)
			}
		}
		featIdx := make([]int, 0, d)
		for j := 0; j < d; j++ {
			if cfg.Colsample >= 1 || rng.Float64() < cfg.Colsample {
				featIdx = append(featIdx, j)
			}
		}
		if len(featIdx) == 0 {
			featIdx = append(featIdx, rng.Intn(d))
		}

		tree, gain := buildTree(Xb, g, h, rowIdx, featIdx, 0, edges, cfg)
		for j, gi := range gain {
			m.FeatureImportance[j] += gi
		}
		for i := 0; i < n; i++ {
			F[i] += cfg.LR * predictTree(tree, Xb[i])
		}
		m.Trees = append(m.Trees, tree)

		if len(vXb) > 0 && cfg.EarlyStop > 0 && (t+1)%5 == 0 {
			ll := m.loglossBins(vXb, valY)
			if ll < bestLL-1e-6 {
				bestLL = ll
				bestTrees = len(m.Trees)
				bad = 0
			} else {
				bad += 5
				if bad >= cfg.EarlyStop {
					m.Trees = m.Trees[:bestTrees]
					break
				}
			}
		}
	}
	m.BestIter = len(m.Trees)
	m.TrainLogloss = m.loglossBins(Xb, trainY)
	if len(vXb) > 0 {
		m.ValLogloss = m.loglossBins(vXb, valY)
		m.ValAUC = AUC(m.rawScoresBins(vXb), valY)
	}
	return m
}

// buildTree 递归建树，返回树与本次各特征累计增益。
func buildTree(Xb [][]int, g, h []float64, rowIdx, featIdx []int, depth int,
	edges [][]float64, cfg GBDTConfig) (*treeNode, []float64) {

	d := len(edges)
	gainTotal := make([]float64, d)

	sg, sh := 0.0, 0.0
	for _, i := range rowIdx {
		sg += g[i]
		sh += h[i]
	}
	node := &treeNode{Feature: -1, Leaf: -sg / (sh + cfg.Lambda)}
	if depth >= cfg.MaxDepth || len(rowIdx) < 2*cfg.MinLeaf {
		return node, gainTotal
	}

	bestGain, bestFeat, bestBin := 0.0, -1, -1
	parentScore := sg * sg / (sh + cfg.Lambda)

	for _, j := range featIdx {
		maxBin := len(edges[j]) + 1
		hg := make([]float64, maxBin)
		hh := make([]float64, maxBin)
		hc := make([]int, maxBin)
		for _, i := range rowIdx {
			b := Xb[i][j]
			hg[b] += g[i]
			hh[b] += h[i]
			hc[b]++
		}
		cg, ch, cc := 0.0, 0.0, 0
		for b := 0; b < maxBin-1; b++ {
			cg += hg[b]
			ch += hh[b]
			cc += hc[b]
			if cc < cfg.MinLeaf || len(rowIdx)-cc < cfg.MinLeaf {
				continue
			}
			gain := cg*cg/(ch+cfg.Lambda) + (sg-cg)*(sg-cg)/(sh-ch+cfg.Lambda) - parentScore
			if gain > bestGain+1e-9 {
				bestGain, bestFeat, bestBin = gain, j, b
			}
		}
	}

	if bestFeat < 0 {
		return node, gainTotal
	}
	gainTotal[bestFeat] += bestGain

	leftIdx := make([]int, 0, len(rowIdx))
	rightIdx := make([]int, 0, len(rowIdx))
	for _, i := range rowIdx {
		if Xb[i][bestFeat] <= bestBin {
			leftIdx = append(leftIdx, i)
		} else {
			rightIdx = append(rightIdx, i)
		}
	}
	node.Feature = bestFeat
	node.Bin = bestBin
	l, lg := buildTree(Xb, g, h, leftIdx, featIdx, depth+1, edges, cfg)
	r, rg := buildTree(Xb, g, h, rightIdx, featIdx, depth+1, edges, cfg)
	node.Left, node.Right = l, r
	for j := range gainTotal {
		gainTotal[j] += lg[j] + rg[j]
	}
	return node, gainTotal
}

func predictTree(node *treeNode, bins []int) float64 {
	for node.Feature >= 0 {
		if bins[node.Feature] <= node.Bin {
			node = node.Left
		} else {
			node = node.Right
		}
	}
	return node.Leaf
}

func (m *GBDTModel) rawScoresBins(Xb [][]int) []float64 {
	out := make([]float64, len(Xb))
	for i, bins := range Xb {
		f := m.Base
		for _, tr := range m.Trees {
			f += m.Config.LR * predictTree(tr, bins)
		}
		out[i] = f
	}
	return out
}

func (m *GBDTModel) loglossBins(Xb [][]int, y []float64) float64 {
	zs := m.rawScoresBins(Xb)
	sum := 0.0
	for i, z := range zs {
		p := clamp01(sigmoid(z))
		sum -= y[i]*math.Log(p+logisticBias) + (1-y[i])*math.Log(1-p+logisticBias)
	}
	return sum / float64(len(zs))
}

// PredictProb 单样本预测 P(y=1)。
func (m *GBDTModel) PredictProb(row []float64) float64 {
	bins := make([]int, len(row))
	for j, v := range row {
		if math.IsNaN(v) {
			bins[j] = 0
			continue
		}
		bins[j] = binIndex(v, m.BinEdges[j])
	}
	f := m.Base
	for _, tr := range m.Trees {
		f += m.Config.LR * predictTree(tr, bins)
	}
	return clamp01(sigmoid(f))
}

// Save / LoadGBDT 模型序列化。
func (m *GBDTModel) Save() ([]byte, error) { return json.Marshal(m) }

func LoadGBDT(data []byte) (*GBDTModel, error) {
	m := &GBDTModel{}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, err
	}
	return m, nil
}
