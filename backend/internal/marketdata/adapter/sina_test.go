package adapter

import (
	"context"
	"testing"
)

// fixture 取自 2026-09-18 新浪线上接口真实采样。

func TestParseSinaKlines(t *testing.T) {
	body := []byte(`/*<script>location.href='//sina.com';</script>*/
var t=([{"day":"2026-09-16","open":"1273.930","high":"1274.980","low":"1254.100","close":"1258.000","volume":"2623542"},{"day":"2026-09-17","open":"1257.980","high":"1267.600","low":"1254.000","close":"1266.980","volume":"1755447"}]);`)
	rows, err := parseSinaKlines(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	r := rows[1]
	if r.Date != "2026-09-17" || r.Open != 1257.98 || r.Close != 1266.98 || r.High != 1267.6 || r.Low != 1254 {
		t.Errorf("ohlc mismatch: %+v", r)
	}
	if r.Volume != 1755447 { // 新浪 volume 单位为股
		t.Errorf("volume want 1755447, got %d", r.Volume)
	}
	if r.Amount < 1266.98*1755447*0.999 || r.Amount > 1266.98*1755447*1.001 {
		t.Errorf("amount approx mismatch: %v", r.Amount)
	}
}

func TestParseSinaKlinesBadBody(t *testing.T) {
	if _, err := parseSinaKlines([]byte("garbage")); err == nil {
		t.Fatal("should error on body without array")
	}
}

func TestParseSinaQuotes(t *testing.T) {
	// 字段序：0名称 1开 2昨收 3现价 4高 5低 6买一 7卖一 8量(股) 9额 30日期 31时间
	text := `var hq_str_sh600519="GZMT,1257.980,1258.000,1266.980,1267.600,1254.000,1266.980,1266.990,1755380,2217338283.000,315,1266.980,100,1266.970,900,1266.950,200,1266.910,600,1266.880,1400,1266.990,2900,1267.000,100,1267.080,100,1267.120,100,1267.140,2026-09-17,15:34:58,00";
var hq_str_sz000001="PAYH,11.680,11.700,11.610,11.740,11.570,11.610,11.620,69192535,806153129.940,79005,11.610,250600,11.600,139000,11.590,650700,11.580,437800,11.570,10200,11.620,61000,11.630,351800,11.640,783500,11.650,90029,11.660,2026-09-17,15:36:00,00";`
	out := map[string]Quote{}
	parseSinaQuotes(text, out)
	q, ok := out["600519"]
	if !ok {
		t.Fatalf("600519 not parsed: %v", out)
	}
	if q.Price != 1266.98 || q.PrevClose != 1258 || q.Open != 1257.98 || q.High != 1267.6 || q.Low != 1254 {
		t.Errorf("quote mismatch: %+v", q)
	}
	if q.Volume != 1755380 || q.Amount != 2217338283 {
		t.Errorf("vol/amount mismatch: %+v", q)
	}
	if q.Time != "2026-09-17 15:34:58" {
		t.Errorf("time mismatch: %s", q.Time)
	}
	if _, ok := out["000001"]; !ok {
		t.Fatal("000001 not parsed")
	}
}

func TestTryChainCapabilitySkipAndFallback(t *testing.T) {
	// A 源不支持该能力 → B 源失败 → C 源成功
	a := &srcEntry{name: "a", impl: struct{}{}}
	b := &srcEntry{name: "b", impl: fakeKlines{err: true}}
	c := &srcEntry{name: "c", impl: fakeKlines{rows: []KlineRow{{Date: "2026-01-01"}}}}
	got, err := tryChain([]*srcEntry{a, b, c}, func(impl any) ([]KlineRow, bool, error) {
		p, ok := impl.(klinesProvider)
		if !ok {
			return nil, false, nil
		}
		if p.(fakeKlines).err {
			return nil, true, errBoom
		}
		rows, err := p.StockKlines(context.Background(), 0, "", "", "")
		return rows, true, err
	})
	if err != nil || len(got) != 1 || got[0].Date != "2026-01-01" {
		t.Fatalf("fallback failed: %v %v", got, err)
	}
	if b.fails != 1 {
		t.Fatalf("b should record 1 fail, got %d", b.fails)
	}
	if c.fails != 0 {
		t.Fatalf("c should be healthy")
	}
}

var errBoom = &boomErr{}

type boomErr struct{}

func (*boomErr) Error() string { return "boom" }

type fakeKlines struct {
	rows []KlineRow
	err  bool
}

func (f fakeKlines) StockKlines(_ context.Context, _ int, _, _, _ string) ([]KlineRow, error) {
	return f.rows, nil
}
