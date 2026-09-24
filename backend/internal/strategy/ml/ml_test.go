package ml

import (
	"math"
	"math/rand"
	"testing"
)

func almostF(a, b, tol float64) bool { return math.Abs(a-b) < tol }

func TestSigmoid(t *testing.T) {
	if !almostF(sigmoid(0), 0.5, 1e-12) || !almostF(sigmoid(100), 1, 1e-9) || !almostF(sigmoid(-100), 0, 1e-9) {
		t.Fatal("sigmoid 边界错误")
	}
}

func TestAUC(t *testing.T) {
	// 完美分类
	if got := AUC([]float64{0.1, 0.2, 0.8, 0.9}, []float64{0, 0, 1, 1}); !almostF(got, 1.0, 1e-12) {
		t.Fatalf("perfect AUC = %v", got)
	}
	// 完全相反
	if got := AUC([]float64{0.9, 0.8, 0.2, 0.1}, []float64{0, 0, 1, 1}); !almostF(got, 0.0, 1e-12) {
		t.Fatalf("worst AUC = %v", got)
	}
	// 随机（并列）
	if got := AUC([]float64{0.5, 0.5, 0.5, 0.5}, []float64{0, 1, 0, 1}); !almostF(got, 0.5, 1e-12) {
		t.Fatalf("tie AUC = %v", got)
	}
}

// makeLinear 线性可分合成数据：y = 1[x1*w1 + x2*w2 + noise > 0]
func makeLinear(n int, w1, w2, noise float64, seed int64) ([][]float64, []float64) {
	rng := rand.New(rand.NewSource(seed))
	X := make([][]float64, n)
	y := make([]float64, n)
	for i := 0; i < n; i++ {
		x1, x2 := rng.NormFloat64(), rng.NormFloat64()
		z := x1*w1 + x2*w2 + rng.NormFloat64()*noise
		X[i] = []float64{x1, x2}
		if z > 0 {
			y[i] = 1
		}
	}
	return X, y
}

func TestLogisticLearnsLinearBoundary(t *testing.T) {
	X, y := makeLinear(4000, 1.5, -1.0, 0.3, 1)
	Xv, yv := makeLinear(2000, 1.5, -1.0, 0.3, 2)
	m := TrainLogistic(X, y, Xv, yv, 60, 0.5, 1e-4, 1)

	// 权重方向正确（w1>0, w2<0）
	if m.Weights[0] <= 0 || m.Weights[1] >= 0 {
		t.Fatalf("权重方向错误: %v", m.Weights)
	}
	// 验证集 AUC 显著优于随机
	if m.ValAUC < 0.85 {
		t.Fatalf("AUC = %.3f，应 >= 0.85", m.ValAUC)
	}
	// logloss 合理（优于预测基率）
	base := 0.0
	for _, v := range yv {
		base += v
	}
	base /= float64(len(yv))
	baseLL := -(base*math.Log(base) + (1-base)*math.Log(1-base))
	if m.ValLogloss > baseLL {
		t.Fatalf("logloss %.4f 未优于基率 %.4f", m.ValLogloss, baseLL)
	}
	// 预测一致性
	p := m.PredictProb([]float64{2, -2})
	if p < 0.8 {
		t.Fatalf("明显正样本预测 P=%v", p)
	}
	p = m.PredictProb([]float64{-2, 2})
	if p > 0.2 {
		t.Fatalf("明显负样本预测 P=%v", p)
	}
}

// makeXOR 非线性数据（异或）：线性模型无法分离，树模型可以。
func makeXOR(n int, seed int64) ([][]float64, []float64) {
	rng := rand.New(rand.NewSource(seed))
	X := make([][]float64, n)
	y := make([]float64, n)
	for i := 0; i < n; i++ {
		x1 := rng.NormFloat64()*2 + func() float64 {
			if rng.Intn(2) == 0 {
				return -3
			} else {
				return 3
			}
		}()
		x2 := rng.NormFloat64() + func() float64 {
			if rng.Intn(2) == 0 {
				return -2
			} else {
				return 2
			}
		}()
		X[i] = []float64{x1, x2}
		if (x1 > 0) != (x2 > 0) {
			y[i] = 1
		}
	}
	return X, y
}

func TestGBDTLearnsNonlinear(t *testing.T) {
	X, y := makeXOR(5000, 1)
	Xv, yv := makeXOR(2500, 2)

	cfg := GBDTConfig{NTrees: 120, LR: 0.15, MaxDepth: 4, MinLeaf: 30,
		Lambda: 1.0, Subsample: 0.9, Colsample: 1.0, MaxBins: 32, EarlyStop: 20, Seed: 7}
	m := TrainGBDT(cfg, []string{"x1", "x2"}, X, y, Xv, yv)

	if m.ValAUC < 0.9 {
		t.Fatalf("GBDT 对 XOR 数据 AUC = %.3f，应 >= 0.9", m.ValAUC)
	}
	// 对比：逻辑回归在同一数据上应接近随机
	lr := TrainLogistic(X, y, Xv, yv, 60, 0.5, 1e-4, 1)
	if lr.ValAUC > 0.65 {
		t.Logf("注意：逻辑回归在 XOR 上 AUC=%.3f 偏高（噪声实现）", lr.ValAUC)
	}
	// 序列化往返
	data, err := m.Save()
	if err != nil {
		t.Fatal(err)
	}
	m2, err := LoadGBDT(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range Xv {
		if !almostF(m.PredictProb(Xv[i]), m2.PredictProb(Xv[i]), 1e-9) {
			t.Fatalf("序列化往返预测不一致 @%d", i)
		}
	}
	// 特征重要性都应非零（两维都有用）
	if m.FeatureImportance[0] <= 0 || m.FeatureImportance[1] <= 0 {
		t.Fatalf("特征重要性异常: %v", m.FeatureImportance)
	}
}

func TestGBDTDeterministic(t *testing.T) {
	X, y := makeXOR(1500, 3)
	cfg := DefaultGBDTConfig()
	cfg.NTrees = 30
	cfg.EarlyStop = 0
	m1 := TrainGBDT(cfg, []string{"a", "b"}, X, y, nil, nil)
	m2 := TrainGBDT(cfg, []string{"a", "b"}, X, y, nil, nil)
	for i := range X {
		if !almostF(m1.PredictProb(X[i]), m2.PredictProb(X[i]), 1e-12) {
			t.Fatalf("固定种子训练不可复现 @%d", i)
		}
	}
}

func TestLogisticHandlesDegenerate(t *testing.T) {
	// 全 0 标签：不应 NaN
	X := make([][]float64, 100)
	y := make([]float64, 100)
	for i := range X {
		X[i] = []float64{float64(i % 10), float64(i / 10)}
	}
	m := TrainLogistic(X, y, nil, nil, 10, 0.1, 0.01, 1)
	p := m.PredictProb([]float64{5, 5})
	if math.IsNaN(p) || math.IsInf(p, 0) {
		t.Fatalf("退化数据产生 NaN: %v", p)
	}
}
