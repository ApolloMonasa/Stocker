// Package indicators 技术指标计算：MA / RSI / MACD / 波动率。
// 输入统一为按日期升序的收盘价序列，输出与输入等长（无法计算的头部为 NaN）。
package indicators

import "math"

func nanSlice(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

// SMA 简单移动平均。
func SMA(values []float64, period int) []float64 {
	out := nanSlice(len(values))
	if period <= 0 || len(values) < period {
		return out
	}
	sum := 0.0
	for i, v := range values {
		sum += v
		if i >= period {
			sum -= values[i-period]
		}
		if i >= period-1 {
			out[i] = sum / float64(period)
		}
	}
	return out
}

// StdDev 滚动标准差（样本标准差）。
func StdDev(values []float64, period int) []float64 {
	out := nanSlice(len(values))
	if period <= 1 || len(values) < period {
		return out
	}
	for i := period - 1; i < len(values); i++ {
		mean := 0.0
		for _, v := range values[i-period+1 : i+1] {
			mean += v
		}
		mean /= float64(period)
		var ss float64
		for _, v := range values[i-period+1 : i+1] {
			ss += (v - mean) * (v - mean)
		}
		out[i] = math.Sqrt(ss / float64(period-1))
	}
	return out
}

// DailyReturns 日收益率（简单收益），首元素为 NaN。
func DailyReturns(closes []float64) []float64 {
	out := nanSlice(len(closes))
	for i := 1; i < len(closes); i++ {
		if closes[i-1] != 0 {
			out[i] = closes[i]/closes[i-1] - 1
		}
	}
	return out
}

// RSI Wilder 平滑的相对强弱指标。
func RSI(closes []float64, period int) []float64 {
	out := nanSlice(len(closes))
	if period <= 1 || len(closes) <= period {
		return out
	}
	var avgGain, avgLoss float64
	for i := 1; i <= period; i++ {
		chg := closes[i] - closes[i-1]
		if chg >= 0 {
			avgGain += chg
		} else {
			avgLoss -= chg
		}
	}
	avgGain /= float64(period)
	avgLoss /= float64(period)
	out[period] = rsiFrom(avgGain, avgLoss)
	for i := period + 1; i < len(closes); i++ {
		chg := closes[i] - closes[i-1]
		gain, loss := 0.0, 0.0
		if chg >= 0 {
			gain = chg
		} else {
			loss = -chg
		}
		avgGain = (avgGain*float64(period-1) + gain) / float64(period)
		avgLoss = (avgLoss*float64(period-1) + loss) / float64(period)
		out[i] = rsiFrom(avgGain, avgLoss)
	}
	return out
}

func rsiFrom(avgGain, avgLoss float64) float64 {
	if avgLoss == 0 {
		if avgGain == 0 {
			return 50
		}
		return 100
	}
	rs := avgGain / avgLoss
	return 100 - 100/(1+rs)
}

// MACDIndex 单点 MACD 值。
type MACDIndex struct {
	DIF  float64 // 快慢均线差
	DEA  float64 // DIF 的信号线
	Hist float64 // 柱状 (DIF-DEA)×2，国内惯例乘 2
}

// MACD 标准 12/26/9。返回与输入等长，前 2*period 个为 NaN。
func MACD(closes []float64, fast, slow, signal int) []MACDIndex {
	out := make([]MACDIndex, len(closes))
	for i := range out {
		out[i] = MACDIndex{DIF: math.NaN(), DEA: math.NaN(), Hist: math.NaN()}
	}
	if len(closes) < slow+signal {
		return out
	}
	emaFast, emaSlow := nanSlice(len(closes)), nanSlice(len(closes))
	emaFast[0], emaSlow[0] = closes[0], closes[0]
	kf := 2.0 / float64(fast+1)
	ks := 2.0 / float64(slow+1)
	for i := 1; i < len(closes); i++ {
		emaFast[i] = closes[i]*kf + emaFast[i-1]*(1-kf)
		emaSlow[i] = closes[i]*ks + emaSlow[i-1]*(1-ks)
	}
	// DEA：DIF 的 EMA(signal)，从 slow-1 起有效
	start := slow - 1
	dif := make([]float64, len(closes))
	for i := start; i < len(closes); i++ {
		dif[i] = emaFast[i] - emaSlow[i]
	}
	ksig := 2.0 / float64(signal+1)
	dea := dif[start]
	out[start] = MACDIndex{DIF: dif[start], DEA: dea, Hist: (dif[start] - dea) * 2}
	for i := start + 1; i < len(closes); i++ {
		dea = dif[i]*ksig + dea*(1-ksig)
		out[i] = MACDIndex{DIF: dif[i], DEA: dea, Hist: (dif[i] - dea) * 2}
	}
	return out
}

// PeriodReturn 区间收益率：values[n-1]/values[0]-1。数据不足返回 NaN。
func PeriodReturn(values []float64, n int) float64 {
	if n <= 0 || len(values) < n+1 {
		return math.NaN()
	}
	prev := values[len(values)-1-n]
	if prev == 0 {
		return math.NaN()
	}
	return values[len(values)-1]/prev - 1
}
