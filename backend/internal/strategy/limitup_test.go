package strategy

import (
	"context"
	"math"
	"testing"
)

func TestLimitPctOf(t *testing.T) {
	cases := []struct {
		code string
		st   bool
		want float64
	}{
		{"600519", false, 0.10}, {"000001", false, 0.10}, {"300750", false, 0.20}, {"301001", false, 0.20},
		{"688981", false, 0.20}, {"830799", false, 0.30}, {"600519", true, 0.05}, {"300750", true, 0.20},
	}
	for _, c := range cases {
		if got := limitPctOf(c.code, c.st); got != c.want {
			t.Errorf("%s isST=%v: 幅度 %v，期望 %v", c.code, c.st, got, c.want)
		}
	}
}

func TestLimitPriceRoundsHalfUpToCent(t *testing.T) {
	if got := limitPrice(10.05, 0.10, true); math.Abs(got-11.06) > 1e-12 { // 11.055 进位
		t.Fatalf("10.05 的涨停价应为 11.06，实际 %v", got)
	}
	if got := limitPrice(9.95, 0.10, false); math.Abs(got-8.96) > 1e-12 { // 8.955 进位
		t.Fatalf("9.95 的跌停价应为 8.96，实际 %v", got)
	}
	if got := limitPrice(20, 0.10, true); math.Abs(got-22) > 1e-12 {
		t.Fatalf("20 的涨停价应为 22，实际 %v", got)
	}
}

func TestSealOfClassifiesBoardShape(t *testing.T) {
	const pc = 10.0 // 涨停价 11
	if st := sealOf("600000", false, 11, 11, 11, pc); !st.sealed || st.kind != "yizi" {
		t.Fatalf("开低收都在涨停价应为一字板: %+v", st)
	}
	if st := sealOf("600000", false, 11, 10.5, 11, pc); !st.sealed || st.kind != "t" {
		t.Fatalf("开盘即涨停、盘中破板回封应为 T 字板: %+v", st)
	}
	if st := sealOf("600000", false, 10.2, 10.1, 11, pc); !st.sealed || st.kind != "normal" {
		t.Fatalf("盘中封板应为普通板: %+v", st)
	}
	if st := sealOf("600000", false, 10.2, 10.1, 10.99, pc); st.sealed {
		t.Fatalf("差一分钱没封住不算涨停: %+v", st)
	}
	if st := sealOf("600000", false, 5.5, 5.5, 5.5, 0); st.sealed {
		t.Fatalf("没有昨收无从判断: %+v", st)
	}
	// ST 主板 5%：10.5 封板
	if st := sealOf("600000", true, 10.2, 10.1, 10.5, pc); !st.sealed {
		t.Fatalf("ST 5%% 涨停应识别: %+v", st)
	}
}

func TestLuPickVariants(t *testing.T) {
	first, relay, yizi := sealState{sealed: true, kind: "normal"}, sealState{sealed: true, kind: "normal"}, sealState{sealed: true, kind: "yizi"}
	cases := []struct {
		variant  string
		st       sealState
		streak   int
		limitPct float64
		gap      float64
		want     bool
	}{
		{"all", yizi, 3, 0.1, 0.09, true},
		{"first", first, 1, 0.1, 0.01, true},
		{"first", first, 2, 0.1, 0.01, false},
		{"first", yizi, 1, 0.1, 0.09, false},
		{"first_main", first, 1, 0.2, 0.01, false},
		{"first_main", first, 1, 0.1, 0.01, true},
		{"relay", relay, 2, 0.1, 0.01, true},
		{"relay", relay, 1, 0.1, 0.01, false},
		{"first_lowgap", first, 1, 0.1, 0.02, true},
		{"first_lowgap", first, 1, 0.1, 0.04, false},
		{"first_highgap", first, 1, 0.1, 0.05, true},
		{"first_highgap", first, 1, 0.1, 0.03, false},
	}
	for _, c := range cases {
		if got := luPick(c.variant, c.st, c.streak, c.limitPct, c.gap); got != c.want {
			t.Errorf("%s streak=%d pct=%v gap=%v: 得到 %v，期望 %v", c.variant, c.streak, c.limitPct, c.gap, got, c.want)
		}
	}
}

func TestFillPrevClose(t *testing.T) {
	rows := []barLU{
		{StockCode: "A", Close: 10}, {StockCode: "A", PreClose: 10.5, Close: 11}, {StockCode: "A", Close: 12},
		{StockCode: "B", Close: 5}, {StockCode: "B", Close: 5.5},
	}
	fillPrevClose(rows)
	if rows[0].PreClose != 0 || rows[1].PreClose != 10.5 || rows[2].PreClose != 11 {
		t.Fatalf("A 的昨收: %v %v %v", rows[0].PreClose, rows[1].PreClose, rows[2].PreClose)
	}
	if rows[3].PreClose != 0 || rows[4].PreClose != 5 {
		t.Fatalf("B 的昨收: %v %v", rows[3].PreClose, rows[4].PreClose)
	}
}

// 两笔交易之间有空档。起点和末点都缺指数报价，末点要用空档中的最新收盘。
func TestLimitUpCurveOnSellDate(t *testing.T) {
	s, rollback := openTestTx(t)
	defer rollback()
	for _, table := range []string{"trade_calendar", "daily_bars", "index_bars", "stocks"} {
		if err := s.DB.Exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM " + table + " WITH NO DATA").Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{
		`INSERT INTO trade_calendar (date, is_open) VALUES ('2024-01-05',true),('2024-01-08',true),
		 ('2024-01-09',true),('2024-01-10',true),('2024-01-11',true)`,
		`INSERT INTO daily_bars (stock_code,trade_date,open,low,close,pre_close) VALUES
		 ('600001','2024-01-05',10,10,11,10), ('600001','2024-01-08',11,11,11,11),
		 ('600001','2024-01-09',12,12,12.1,11), ('600001','2024-01-10',12,12,12,12.1),
		 ('600001','2024-01-11',12.6,12.6,12.6,12)`,
		`INSERT INTO index_bars (index_code,trade_date,close) VALUES ('000300','2024-01-04',100),
		 ('000300','2024-01-09',105), ('000300','2024-01-10',110)`,
	} {
		if err := s.DB.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.LimitUpBacktestNow(context.Background(), "first", "2024-01-05", "2024-01-11", 5)
	if err != nil || !res.OK || res.Trades != 2 || res.Days != 2 || len(res.Curve) != 3 {
		t.Fatalf("首板回测结果有误：%+v %v", res, err)
	}
	firstSale := 12.0/11 - 0.001
	want := []EquityPoint{
		{Date: "2024-01-08", Strategy: 1, Benchmark: 1},
		{Date: "2024-01-09", Strategy: firstSale, Benchmark: 1.05},
		{Date: "2024-01-11", Strategy: firstSale * (12.6/12 - 0.001), Benchmark: 1.10},
	}
	for i, pt := range res.Curve {
		if pt.Date != want[i].Date || math.Abs(pt.Strategy-want[i].Strategy) > 1e-10 || pt.Benchmark != want[i].Benchmark {
			t.Fatalf("曲线第 %d 点为 %+v，期望 %+v", i, pt, want[i])
		}
	}
	if math.Abs(res.BenchmarkReturn-10) > 1e-10 {
		t.Fatalf("同期沪深300为 %v，期望 10%%", res.BenchmarkReturn)
	}
}
