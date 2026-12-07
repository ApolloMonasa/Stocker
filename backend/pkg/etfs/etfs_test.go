package etfs

import "testing"

// 涨跌停幅度按 ETF 的身份定：跟踪创业板、科创板指数的是 20%，其余是 10%。
func TestPriceLimit(t *testing.T) {
	for code, want := range map[string]float64{"159915": 0.205, "159949": 0.205, "510300": 0.105, "510500": 0.105, "513100": 0.105, "511010": 0.105} {
		if got := PriceLimit(code); got != want {
			t.Fatalf("%s 的涨跌停幅度应为 %v，实际 %v", code, want, got)
		}
	}
	if PriceLimit("599999") != 0.105 {
		t.Fatal("不在标的池里的代码按 10% 处理")
	}
}

// 回测判断"开盘封板"用的是名义幅度：创业板 / 科创板 / 双创类 20%，其余 10%。
func TestLimitPct(t *testing.T) {
	for code, want := range map[string]float64{"159915": 0.20, "159949": 0.20, "510300": 0.10, "513100": 0.10, "511880": 0.10, "512480": 0.10} {
		if got := LimitPct(code); got != want {
			t.Errorf("%s 的涨跌幅限制应为 %v，实际 %v", code, want, got)
		}
	}
	if LimitPct("000000") != 0.10 {
		t.Fatal("不在池内的代码按 10% 算")
	}
}
