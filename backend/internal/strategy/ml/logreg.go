// Package ml 机器学习策略核心：监督样本构造、逻辑回归与梯度提升树。
// 特征为周度截面因子分位（0~1），标签为下一周相对沪深300 的超额收益是否为正。
package ml

import (
	"math"
	"math/rand"
	"sort"
)

// Dataset 监督学习数据集。
type Dataset struct {
	FeatureNames []string
	X            [][]float64 // n 样本 × d 特征
	Y            []float64   // 0/1
	Weeks        []string    // 每样本所属周（验证切分用）
	Codes        []string    // 每样本股票代码
}

// ------------------------------------------------------------
// 逻辑回归：标准化 + mini-batch SGD + L2 正则
// ------------------------------------------------------------

// LogisticModel 逻辑回归模型。
type LogisticModel struct {
	Weights      []float64 // 含偏置（最后一维）
	Mean         []float64 // 特征标准化参数
	Std          []float64
	FeatureNames []string
	TrainLogloss float64
	ValLogloss   float64
	ValAUC       float64
}

const logisticBias = 1e-12

func sigmoid(z float64) float64 {
	if z >= 0 {
		return 1 / (1 + math.Exp(-z))
	}
	ez := math.Exp(z)
	return ez / (1 + ez)
}

// StandardizeFit 计算均值方差（跳过 NaN 列：方差 0 时 std 置 1 防除零）。
func StandardizeFit(x [][]float64) (mean, std []float64) {
	n, d := len(x), len(x[0])
	mean = make([]float64, d)
	std = make([]float64, d)
	for _, row := range x {
		for j := 0; j < d; j++ {
			mean[j] += row[j]
		}
	}
	for j := 0; j < d; j++ {
		mean[j] /= float64(n)
	}
	for _, row := range x {
		for j := 0; j < d; j++ {
			std[j] += (row[j] - mean[j]) * (row[j] - mean[j])
		}
	}
	for j := 0; j < d; j++ {
		std[j] = math.Sqrt(std[j]/float64(n)) + logisticBias
	}
	return
}

func applyStandardize(x [][]float64, mean, std []float64) [][]float64 {
	out := make([][]float64, len(x))
	for i, row := range x {
		r := make([]float64, len(row))
		for j, v := range row {
			r[j] = (v - mean[j]) / std[j]
		}
		out[i] = r
	}
	return out
}

// TrainLogistic 训练逻辑回归。epochs 轮 mini-batch SGD，lr 学习率，l2 正则系数。
// valX/valY 非空时用于早停与评估。
func TrainLogistic(trainX [][]float64, trainY []float64, valX [][]float64, valY []float64,
	epochs int, lr, l2 float64, seed int64) *LogisticModel {

	mean, std := StandardizeFit(trainX)
	X := applyStandardize(trainX, mean, std)
	n, d := len(X), len(X[0])
	w := make([]float64, d+1) // +偏置

	rng := rand.New(rand.NewSource(seed))
	batch := 256
	best := math.Inf(1)
	bestW := make([]float64, d+1)
	patience, badRounds := 8, 0

	for ep := 0; ep < epochs; ep++ {
		idx := rng.Perm(n)
		for start := 0; start < n; start += batch {
			end := minInt(start+batch, n)
			grad := make([]float64, d+1)
			for k := start; k < end; k++ {
				i := idx[k]
				z := w[d] // 偏置
				for j := 0; j < d; j++ {
					z += w[j] * X[i][j]
				}
				err := sigmoid(z) - trainY[i]
				for j := 0; j < d; j++ {
					grad[j] += err * X[i][j]
				}
				grad[d] += err
			}
			m := float64(end - start)
			for j := 0; j < d; j++ {
				w[j] -= lr * (grad[j]/m + l2*w[j])
			}
			w[d] -= lr * grad[d] / m
		}
		if len(valX) > 0 {
			ll := loglossLogistic(w, applyStandardize(valX, mean, std), valY)
			if ll < best-1e-5 {
				best = ll
				copy(bestW, w)
				badRounds = 0
			} else {
				badRounds++
				if badRounds >= patience {
					copy(w, bestW)
					break
				}
			}
		}
	}

	m := &LogisticModel{Weights: w, Mean: mean, Std: std, TrainLogloss: loglossLogistic(w, X, trainY)}
	if len(valX) > 0 {
		vX := applyStandardize(valX, mean, std)
		m.ValLogloss = loglossLogistic(w, vX, valY)
		m.ValAUC = AUC(logitsOf(w, vX), valY)
	}
	return m
}

func logitsOf(w []float64, x [][]float64) []float64 {
	out := make([]float64, len(x))
	for i, row := range x {
		z := w[len(w)-1]
		for j, v := range row {
			z += w[j] * v
		}
		out[i] = z
	}
	return out
}

func loglossLogistic(w []float64, x [][]float64, y []float64) float64 {
	zs := logitsOf(w, x)
	sum := 0.0
	for i, z := range zs {
		p := clamp01(sigmoid(z))
		sum -= y[i]*math.Log(p+logisticBias) + (1-y[i])*math.Log(1-p+logisticBias)
	}
	return sum / float64(len(zs))
}

// PredictProb 预测 P(y=1)。
func (m *LogisticModel) PredictProb(row []float64) float64 {
	z := m.Weights[len(m.Weights)-1]
	for j, v := range row {
		z += m.Weights[j] * ((v - m.Mean[j]) / m.Std[j])
	}
	return sigmoid(z)
}

// ------------------------------------------------------------
// AUC（rank 实现）
// ------------------------------------------------------------

// AUC 计算 ROC 曲线下面积（rank 法，并列取平均秩）。scores 为模型原始打分。
func AUC(scores, y []float64) float64 {
	n := len(scores)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return scores[idx[a]] < scores[idx[b]] })

	pos, neg := 0, 0
	posRankSum := 0.0
	i := 0
	for i < n {
		j := i
		for j+1 < n && scores[idx[j+1]] == scores[idx[i]] {
			j++
		}
		avgRank := float64(i+j+2) / 2 // 1-based 平均秩
		for k := i; k <= j; k++ {
			if y[idx[k]] > 0.5 {
				pos++
				posRankSum += avgRank
			} else {
				neg++
			}
		}
		i = j + 1
	}
	if pos == 0 || neg == 0 {
		return 0.5
	}
	return (posRankSum - float64(pos)*(float64(pos)+1)/2) / (float64(pos) * float64(neg))
}

func clamp01(p float64) float64 {
	if p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
