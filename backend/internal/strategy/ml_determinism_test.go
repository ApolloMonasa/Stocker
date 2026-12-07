package strategy

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

// 机器学习策略的结果要可复现：同一份数据、同一区间，每次回测、每周推荐都应是同一个结果。
//
// 以前做不到，根源是训练样本的顺序——buildWeekFeatures 按 map 的遍历顺序追加样本，而逻辑回归的 mini-batch
// 按下标打乱、梯度提升树按行下标采样：样本顺序一变，训练出的模型就不同。同一区间的逻辑回归回测三次得到过
// -1.2% / -8.8% / -10.5%，页面上每点一次"回测"都是一个新数字。

// syntheticML 合成一份全市场截面：n 只股票，价格走势各不相同（因子分位才有区分度），财报齐全。
// 返回序列（前复权口径随意）、报表、交易日（工作日）与沪深300 收盘。
func syntheticML(n int) (map[string]*StockSeries, map[string][]Report, []string, map[string]float64) {
	const days = 300
	start := time.Date(2025, 3, 3, 0, 0, 0, 0, time.Local) // 周一
	open := make([]string, 0, days+60)
	for d := start; len(open) < days; d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd >= time.Monday && wd <= time.Friday {
			open = append(open, d.Format("2006-01-02"))
		}
	}
	bench := make(map[string]float64, len(open))
	for i, d := range open {
		bench[d] = 4000 * (1 + 0.0004*float64(i)) // 缓慢上涨
	}
	series := make(map[string]*StockSeries, n)
	reports := make(map[string][]Report, n)
	for k := 0; k < n; k++ {
		code := fmt.Sprintf("%06d", 100000+k)
		closes := make([]float64, days)
		// 每只股票有自己的漂移、波动与一个"风格"参数（影响 20 / 60 日动量与波动率）
		drift := 0.001 * math.Sin(float64(k)*1.7)
		vol := 0.005 + 0.01*float64(k%7)/7
		phase := float64(k%13) / 13 * 2 * math.Pi
		for i := range closes {
			closes[i] = 20 * math.Exp(drift*float64(i)+vol*math.Sin(phase+float64(i)*(0.05+0.01*float64(k%5))))
		}
		amount := make([]float64, days)
		for i := range amount {
			amount[i] = 5e7 * (1 + 0.5*math.Sin(float64(i)*0.2+phase))
		}
		inds := []string{"白酒", "银行", "医药", "化工"}
		series[code] = &StockSeries{Dates: open, Closes: closes, Amount: amount, Stock: database.Stock{
			Code: code, Name: "合成" + code, Industry: inds[k%len(inds)], Exchange: "SZ", ListDate: "2010-01-01",
		}}
		reports[code] = []Report{
			{Period: "2025-09-30", Announce: "2025-10-28", EPS: 1 + float64(k%9)*0.3, BPS: 8 + float64(k%5), ROE: float64(k%17) - 3,
				RevYoY: float64(k%23) - 8, ProfYoY: float64(k%31) - 12, GMargin: float64(k%11) * 5},
			{Period: "2025-06-30", Announce: "2025-08-20", EPS: 0.7, BPS: 8, ROE: 8, RevYoY: 5, ProfYoY: 4, GMargin: 30},
			{Period: "2024-12-31", Announce: "2025-03-30", EPS: 1.4, BPS: 7.5, ROE: 18, RevYoY: 6, ProfYoY: 5, GMargin: 28},
			{Period: "2024-09-30", Announce: "2024-10-26", EPS: 1.0, BPS: 7, ROE: 12, RevYoY: 4, ProfYoY: 3, GMargin: 27},
			{Period: "2024-06-30", Announce: "2024-08-18", EPS: 0.6, BPS: 6.8, ROE: 8, RevYoY: 3, ProfYoY: 2, GMargin: 26},
		}
	}
	return series, reports, open, bench
}

// 训练样本的顺序必须固定：同一份数据构造两次，逐个决策日的样本顺序、特征、标签完全相同。
// Go 每次 range map 的顺序都是随机的——以前这里两次构造出来的顺序几乎必然不同。
func TestBuildWeekFeaturesOrderStable(t *testing.T) {
	s := &Server{Cfg: config.Strategy{MinListDays: 365, MinAvgAmount: 0, IncludeSTAR: true, IncludeBSE: true}}
	series, reports, open, bench := syntheticML(40)
	dates := lastOfDayWeek(open)[30:] // 留出前置窗口：池过滤要求至少 120 根日线
	a := s.buildWeekFeatures(series, reports, dates, open, bench, FactorOptions{})
	b := s.buildWeekFeatures(series, reports, dates, open, bench, FactorOptions{})
	totalLabeled, totalOnes := 0, 0
	for _, d := range dates {
		x, y := a[d], b[d]
		if x == nil || y == nil || len(x.Codes) == 0 {
			t.Fatalf("%s 没有构造出样本", d)
		}
		if !reflect.DeepEqual(x.Codes, y.Codes) || !reflect.DeepEqual(x.X, y.X) || !reflect.DeepEqual(x.Y, y.Y) {
			t.Fatalf("%s 两次构造的样本顺序应相同:\n %v\n %v", d, x.Codes[:8], y.Codes[:8])
		}
		for i := 1; i < len(x.Codes); i++ {
			if x.Codes[i-1] > x.Codes[i] {
				t.Fatalf("%s 的样本应按代码升序: %v", d, x.Codes)
			}
		}
		labeled, ones := 0, 0
		for _, v := range x.Y { // 最后几个决策日的"下一周"落在序列之外，没有标签（-1）
			if v >= 0 {
				labeled++
			}
			if v == 1 {
				ones++
			}
		}
		if labeled > 0 && (ones == 0 || ones == labeled) {
			t.Fatalf("%s 的标签应既有 0 也有 1，实际 %d 个有标签、其中 %d 个为 1: %v", d, labeled, ones, x.Y[:10])
		}
		totalLabeled += labeled
		totalOnes += ones
	}
	if totalLabeled == 0 || totalOnes == 0 {
		t.Fatal("合成数据应能算出两类的标签（否则等于没有测到 Y 的顺序）")
	}
}

// 模型打分相同的股票按代码升序：梯度提升树的打分是叶子值之和，同分的很多，卡在前 N 名边界上的不能看运气。
func TestMLPickTopNBreaksTiesByCode(t *testing.T) {
	codes := []string{"600004", "000002", "300001", "600001", "000009"}
	p := map[string]float64{"600004": 0.9, "000002": 0.1, "300001": 0.9, "600001": 0.2, "000009": 0.1}
	wf := &weekFeatures{Codes: codes, Inds: []string{"a", "a", "b", "b", "c"}, X: make([][]float64, len(codes))}
	for i, c := range codes {
		wf.X[i] = []float64{p[c]} // 特征行里直接放分数
	}
	got := mlPickTopN(wf, func(row []float64) float64 { return row[0] }, 10, 10)
	if want := []string{"300001", "600004", "600001", "000002", "000009"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("分数降序、同分按代码升序: %v，期望 %v", got, want)
	}
	got = mlPickTopN(wf, func([]float64) float64 { return 0.5 }, 3, 10) // 全部同分：取代码最小的 3 只
	if want := []string{"000002", "000009", "300001"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("全部同分应按代码升序取前 3: %v，期望 %v", got, want)
	}
}

// 同一区间的机器学习回测跑两遍，结果必须逐位相同（真实行情与财报；未设置 STOCKER_TEST_DATABASE_URL 时跳过）。
// 训练在本区间内走步进行：区间短，只有前一两周的样本参与第一次训练，这里只验证"可复现"，不看收益好坏。
func TestMLBacktestReproducible(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	var latest string
	s.DB.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&latest)
	if latest < "2026-12-04" {
		t.Skipf("行情只到 %s，本测试按截至 2026-12-04 的开发库写的", latest)
	}
	if testing.Short() {
		t.Skip("连库全量回测较慢（约半分钟），-short 时跳过")
	}
	for _, algo := range []string{"logreg", "gbdt"} {
		run := func() *BacktestResult {
			res, err := s.RunBacktestNow(context.Background(), BacktestParams{
				StartDate: "2026-10-26", EndDate: "2026-12-04", FeeBps: s.Cfg.FeeBps, StrategyCode: algo})
			if err != nil || !res.OK {
				t.Fatalf("%s: %v %+v", algo, err, res)
			}
			return res
		}
		a, b := run(), run()
		if a.TotalReturn != b.TotalReturn || a.MaxDrawdown != b.MaxDrawdown || !reflect.DeepEqual(a.Curve, b.Curve) {
			t.Fatalf("%s 同一区间两次回测应完全相同: %v / %v（回撤 %v / %v）", algo, a.TotalReturn, b.TotalReturn, a.MaxDrawdown, b.MaxDrawdown)
		}
	}
}
