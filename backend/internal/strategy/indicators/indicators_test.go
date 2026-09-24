package indicators

import (
	"math"
	"testing"
)

const eps = 1e-9

func almostEqual(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	return math.Abs(a-b) < eps
}

func TestSMA(t *testing.T) {
	got := SMA([]float64{1, 2, 3, 4, 5}, 3)
	want := []float64{math.NaN(), math.NaN(), 2, 3, 4}
	for i := range want {
		if !almostEqual(got[i], want[i]) {
			t.Fatalf("SMA[%d]=%v want %v", i, got[i], want[i])
		}
	}
}

func TestSMAInsufficient(t *testing.T) {
	got := SMA([]float64{1, 2}, 3)
	for i, v := range got {
		if !math.IsNaN(v) {
			t.Fatalf("SMA[%d] should be NaN, got %v", i, v)
		}
	}
}

func TestStdDev(t *testing.T) {
	// [2,4,4,4,5,5,7,9]：均值 5，离差平方和 32；样本标准差 = sqrt(32/7)
	got := StdDev([]float64{2, 4, 4, 4, 5, 5, 7, 9}, 8)
	if !almostEqual(got[7], math.Sqrt(32.0/7.0)) {
		t.Fatalf("StdDev=%v want %v", got[7], math.Sqrt(32.0/7.0))
	}
	if !math.IsNaN(got[6]) {
		t.Fatalf("head should be NaN")
	}
}

func TestDailyReturnsAndPeriodReturn(t *testing.T) {
	rets := DailyReturns([]float64{100, 110, 99})
	if !almostEqual(rets[1], 0.1) || !almostEqual(rets[2], -0.1) {
		t.Fatalf("returns: %v", rets)
	}
	if !math.IsNaN(rets[0]) {
		t.Fatalf("first return should be NaN")
	}
	if got := PeriodReturn([]float64{100, 110, 99}, 2); !almostEqual(got, -0.01) {
		t.Fatalf("PeriodReturn=%v", got)
	}
	if got := PeriodReturn([]float64{100}, 2); !math.IsNaN(got) {
		t.Fatalf("insufficient should be NaN")
	}
}

func TestRSIAllUpAndDown(t *testing.T) {
	up := make([]float64, 20)
	for i := range up {
		up[i] = float64(100 + i)
	}
	if got := RSI(up, 14)[19]; got < 99.9 {
		t.Fatalf("all-up RSI should be ~100, got %v", got)
	}
	down := make([]float64, 20)
	for i := range down {
		down[i] = float64(100 - i)
	}
	if got := RSI(down, 14)[19]; got > 0.1 {
		t.Fatalf("all-down RSI should be ~0, got %v", got)
	}
}

func TestRSIWilder(t *testing.T) {
	// 手工推演 Wilder 平滑：价格 [10,11,12,11,12,13]
	// 第一窗口（period=3）: gains=1+1+0=2/3, losses=0+0+1=1/3
	// RSI[3] = 100 - 100/(1+ (2/3)/(1/3)) = 66.666...
	closes := []float64{10, 11, 12, 11, 12, 13}
	got := RSI(closes, 3)
	if !almostEqual(got[3], 200.0/3.0) {
		t.Fatalf("RSI[3]=%v want %v", got[3], 200.0/3.0)
	}
	// 平滑一步: avgGain=(2/3*2+1)/3=7/9, avgLoss=(1/3*2+0)/3=2/9
	// RSI[4] = 100-100/(1+ (7/9)/(2/9)) = 100-100/4.5 = 77.777...
	if !almostEqual(got[4], 100-100/(1+3.5)) {
		t.Fatalf("RSI[4]=%v", got[4])
	}
}

func TestMACDShape(t *testing.T) {
	closes := make([]float64, 60)
	for i := range closes {
		closes[i] = 100 + 2*math.Sin(float64(i)/5)
	}
	m := MACD(closes, 12, 26, 9)
	if !math.IsNaN(m[10].DIF) || !math.IsNaN(m[24].DIF) {
		t.Fatalf("DIF head should be NaN")
	}
	if math.IsNaN(m[25].DIF) {
		t.Fatalf("DIF should be valid at slow-1")
	}
	if math.IsNaN(m[33].DEA) {
		t.Fatalf("DEA should be valid at slow+signal-2")
	}
	// 柱 = (DIF-DEA)*2
	for i := 34; i < len(m); i++ {
		if !almostEqual(m[i].Hist, (m[i].DIF-m[i].DEA)*2) {
			t.Fatalf("Hist mismatch at %d", i)
		}
	}
}
