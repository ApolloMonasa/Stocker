package sync

import (
	"context"
	"math"
	"testing"

	"stocker/backend/pkg/database"
)

// basicsFake 的 ETF 前复权收盘价：按 qfq 返回（加性口径：原始价 − 此后还要派的每份分红，再按拆分因子折算）。
func (f *basicsFake) EtfAdjCloses(context.Context, int, string, string, string) (map[string]float64, error) {
	return f.qfq, nil
}

// factorsOf 库里某只 ETF 各日的复权因子（按日期升序）。
func factorsOf(t *testing.T, r *Runner, code string) []float64 {
	t.Helper()
	var got []float64
	if err := r.DB.Model(&database.EtfBar{}).Where("etf_code = ?", code).
		Order("trade_date").Pluck("adj_factor", &got).Error; err != nil {
		t.Fatal(err)
	}
	return got
}

func near(a, b float64) bool { return a == b || math.Abs(a/b-1) < 1e-6 }

func allNear(got []float64, want ...float64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !near(got[i], want[i]) {
			return false
		}
	}
	return true
}

// 由不复权与前复权收盘还原复权因子：拆分、折算、分红被识别，两次事件之间因子是常数。
func TestEtfAdjFactors(t *testing.T) {
	cases := []struct {
		name  string
		limit float64 // 这只 ETF 的涨跌停幅度
		raw   []float64
		qfq   []float64
		want  []float64
	}{
		{
			limit: 0.105, name: "没有事件：比值随价格漂移也不该造出假涨跌",
			// 沪深300ETF：前复权 = 原始价 − 0.344（此后的累计分红）
			raw:  []float64{4.881, 4.780, 4.609, 4.264, 4.312},
			qfq:  []float64{4.537, 4.436, 4.265, 3.920, 3.968},
			want: []float64{1, 1, 1, 1, 1},
		},
		{
			limit: 0.105, name: "酒ETF 式的连续涨停：前复权与原始价一致，收益原样保留",
			raw:  []float64{0.533, 0.586, 0.645, 0.710, 0.727, 0.654},
			qfq:  []float64{0.533, 0.586, 0.645, 0.710, 0.727, 0.654},
			want: []float64{1, 1, 1, 1, 1, 1},
		},
		{
			limit: 0.105, name: "分红：昨收 1.200 派 0.060，当天收 1.150（真实收益 +0.88%）",
			raw:  []float64{1.180, 1.200, 1.150, 1.170},
			qfq:  []float64{1.120, 1.140, 1.150, 1.170}, // 除息之前的日期要减掉这笔分红
			want: []float64{1, 1, 1.200 / 1.140, 1.200 / 1.140},
		},
		{
			limit: 0.105, name: "拆分 1:2：昨收 2.700 → 1.331（真实收益 −1.4%），之后因子翻倍",
			raw:  []float64{2.943, 2.700, 1.331, 1.334},
			qfq:  []float64{1.472, 1.350, 1.331, 1.334},
			want: []float64{1, 1, 2, 2},
		},
		{
			// 折算比 8:7 不是整数：只能用交界那天"前复权收益 ÷ 不复权收益"的估计值
			limit: 0.105, name: "中证500ETF 式的折算 −12.7%：跳出了 10% 的涨跌停幅度",
			raw:  []float64{7.22, 6.30, 6.40},
			qfq:  []float64{6.318, 6.300, 6.400},
			want: []float64{1, (6.300 / 6.318) / (6.30 / 7.22), (6.300 / 6.318) / (6.30 / 7.22)},
		},
		{
			limit: 0.205, name: "创业板 ETF：+15% 是正常交易日（20% 涨跌停），不算拆分",
			raw:  []float64{1.000, 1.150, 1.000},
			qfq:  []float64{1.000, 1.150, 1.000},
			want: []float64{1, 1, 1},
		},
		{
			// 酒ETF 上市后那次的真实形态：原始价 −27%，但前复权只是减掉了 0.35——这是每份派 0.35 元现金，
			// 不是份额拆分。两段的斜率相同，不能当成拆分去换算（否则它之前的每一天都会冒出"分红"）
			limit: 0.105, name: "派现式折算：昨收 1.329 派 0.35，当天收 0.965（真实收益 +1.6%）",
			raw:  []float64{1.323, 1.373, 1.329, 0.965, 0.953, 0.945},
			qfq:  []float64{0.973, 1.023, 0.979, 0.965, 0.953, 0.945},
			want: []float64{1, 1, 1, 1.329 / 0.979, 1.329 / 0.979, 1.329 / 0.979},
		},
		{
			// 通信ETF 的形态：两次拆分（×3 再 ×2）之后，最早一段的前复权价只有原始价的 1/6，
			// 三位小数的舍入误差乘回 6 倍后上下抖动 ±0.003——不能被当成上百次小额分红
			limit: 0.105, name: "两次拆分之后的舍入噪声不算分红",
			// 第 6 天 1 拆 3，第 8 天再 1 拆 2；最早一段的前复权价 = 原始价 ÷ 6（舍入到 0.001）
			raw:  []float64{0.933, 0.935, 0.918, 0.956, 0.950, 0.310, 0.312, 0.156, 0.157},
			qfq:  []float64{0.156, 0.156, 0.153, 0.159, 0.158, 0.155, 0.156, 0.156, 0.157},
			want: []float64{1, 1, 1, 1, 1, 3, 3, 6, 6},
		},
		{
			limit: 0.105, name: "分红之后再来一次拆分：拆分前的日期里分红额被折算，仍然认得出",
			// 第 3 天除息派 0.06（昨收 1.200）；第 6 天 1 拆 2
			raw: []float64{1.180, 1.200, 1.150, 1.170, 1.190, 0.595, 0.600},
			// 拆分之后全部前复权价都除以 2；除息日之前的日期再减 0.03（0.06 ÷ 2）
			qfq:  []float64{0.560, 0.570, 0.575, 0.585, 0.595, 0.595, 0.600},
			want: []float64{1, 1, 1.200 / 1.140, 1.200 / 1.140, 1.200 / 1.140, 2 * 1.200 / 1.140, 2 * 1.200 / 1.140},
		},
	}
	for _, c := range cases {
		got, err := etfAdjFactors(c.raw, c.qfq, c.limit)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !allNear(got, c.want...) {
			t.Fatalf("%s: 因子 %v，期望 %v", c.name, got, c.want)
		}
		// 不变式：原始价 × 因子 ÷ 最后一天的因子，就是连续的前复权价——拆分日不能再出现腰斩
		for i := 1; i < len(c.raw); i++ {
			if r := c.raw[i] * got[i] / (c.raw[i-1] * got[i-1]); math.Abs(r-1) > 0.25 {
				t.Fatalf("%s: 第 %d 天前复权后仍跳动 %.1f%%", c.name, i+1, (r-1)*100)
			}
		}
	}
	if _, err := etfAdjFactors([]float64{1, 2}, []float64{1}, 0.105); err == nil {
		t.Fatal("天数对不上应报错")
	}
	if _, err := etfAdjFactors([]float64{1, 0}, []float64{1, 1}, 0.105); err == nil {
		t.Fatal("价格为 0 应报错")
	}
	if got, _ := etfAdjFactors(nil, nil, 0.105); len(got) != 0 {
		t.Fatal("空序列应返回空结果")
	}
	if got, _ := etfAdjFactors([]float64{1.5}, []float64{1.5}, 0.105); !allNear(got, 1) {
		t.Fatalf("单点序列的因子应为 1: %v", got)
	}
}

// 同步任务回填 ETF 复权因子：第一次整段还原，之后只顺着最后一个已知因子往后推；
// 取不到前复权价的日子保持未知；窗口里出现拆分则整段重算。
func TestSyncEtfFactors(t *testing.T) {
	r, fake, _ := newBasicsRunner(t)
	const code = "519999" // 不在标的池里的测试代码
	ctx := context.Background()
	// 第 3 天除息：昨收 1.200 派 0.060
	rows := []database.EtfBar{
		{EtfCode: code, TradeDate: "2026-07-01", Close: 1.180},
		{EtfCode: code, TradeDate: "2026-07-02", Close: 1.200},
		{EtfCode: code, TradeDate: "2026-07-03", Close: 1.150},
		{EtfCode: code, TradeDate: "2026-07-06", Close: 1.170},
	}
	if err := r.DB.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	fake.qfq = map[string]float64{"2026-07-01": 1.120, "2026-07-02": 1.140, "2026-07-03": 1.150, "2026-07-06": 1.170}
	if err := r.syncEtfFactors(ctx, 1, code); err != nil {
		t.Fatal(err)
	}
	div := 1.200 / 1.140
	if got := factorsOf(t, r, code); !allNear(got, 1, 1, div, div) {
		t.Fatalf("第一次应整段还原: %v", got)
	}

	// 新来一行、还取不到前复权价：保持未知
	r.DB.Create(&database.EtfBar{EtfCode: code, TradeDate: "2026-07-07", Close: 1.190})
	if err := r.syncEtfFactors(ctx, 1, code); err != nil {
		t.Fatal(err)
	}
	if got := factorsOf(t, r, code); !allNear(got, 1, 1, div, div, 0) {
		t.Fatalf("取不到前复权价的那天应保持未知: %v", got)
	}
	// 取到了：这天没有分红，沿用已有的因子（注意不是比值 1.0）
	fake.qfq["2026-07-07"] = 1.190
	if err := r.syncEtfFactors(ctx, 1, code); err != nil {
		t.Fatal(err)
	}
	if got := factorsOf(t, r, code); !allNear(got, 1, 1, div, div, div) {
		t.Fatalf("无分红的新行应沿用已有因子: %v", got)
	}

	// 又派一次分红：7-08 除息派 0.05（昨收 1.190）。前复权价里 7-07 那天也要减掉这笔（它的除息日在后）
	r.DB.Create(&database.EtfBar{EtfCode: code, TradeDate: "2026-07-08", Close: 1.160})
	fake.qfq["2026-07-07"] = 1.140
	fake.qfq["2026-07-08"] = 1.160
	if err := r.syncEtfFactors(ctx, 1, code); err != nil {
		t.Fatal(err)
	}
	second := div * 1.190 / 1.140
	if got := factorsOf(t, r, code); !allNear(got, 1, 1, div, div, div, second) {
		t.Fatalf("增量路径应识别新的分红: %v", got)
	}

	// 拆分 1:2：原始价腰斩，窗口里出现超过涨跌停的跳变 → 整段重算（基准变了，全部因子重写）
	for _, b := range []database.EtfBar{{EtfCode: code, TradeDate: "2026-07-09", Close: 0.580}} {
		if err := r.DB.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
	}
	after := map[string]float64{"2026-07-01": 0.560, "2026-07-02": 0.570, "2026-07-03": 0.575, "2026-07-06": 0.585,
		"2026-07-07": 0.570, "2026-07-08": 0.580, "2026-07-09": 0.580}
	fake.qfq = after
	if err := r.syncEtfFactors(ctx, 1, code); err != nil {
		t.Fatal(err)
	}
	if got := factorsOf(t, r, code); !allNear(got, 1, 1, div, div, div, second, 2*second) {
		t.Fatalf("拆分后应整段重算: %v", got)
	}
}
