package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fixture 取自 Tushare Pro HTTP API 的响应格式（fields/items 二维数组）。

func TestTushareStockKlines(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			APIName string `json:"api_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.APIName {
		case "daily":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "",
				"data": map[string]any{
					"fields": []string{"trade_date", "open", "high", "low", "close", "vol", "amount"},
					"items": [][]any{
						{"20260916", 1273.93, 1274.98, 1254.1, 1258.0, 26235.42, 3301000.5},
						{"20260917", 1257.98, 1267.6, 1254.0, 1266.98, 17554.47, 2217338.283},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "msg": "api not mocked: " + req.APIName})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTushare(nil, "test-token", 1000)
	// 测试服务器替换官方地址
	old := tsAPI
	setTSAPI(srv.URL)
	defer setTSAPI(old)

	rows, err := ts.StockKlines(context.Background(), 1, "600519", "2026-09-16", "2026-09-17")
	if err != nil {
		t.Fatalf("StockKlines: %v", err)
	}
	if len(rows) != 2 || rows[0].Date != "2026-09-16" {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[1]
	if r.Open != 1257.98 || r.Close != 1266.98 || r.High != 1267.6 || r.Low != 1254 {
		t.Errorf("ohlc: %+v", r)
	}
	if r.Volume != 1755447 { // 手 → 股
		t.Errorf("volume: %d", r.Volume)
	}
	if r.Amount != 2217338283 { // 千元 → 元
		t.Errorf("amount: %v", r.Amount)
	}
}

func TestTushareAdjFactors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"fields": []string{"ts_code", "trade_date", "adj_factor"},
				"items":  [][]any{{"600519.SH", "20260917", 7.1532}},
			},
		})
	})
	srv := htthttptestServer(mux)
	defer srv.Close()
	ts := NewTushare(nil, "t", 1000)
	old := tsAPI
	setTSAPI(srv.URL)
	defer setTSAPI(old)

	f, err := ts.AdjFactors(context.Background(), 1, "600519", "2026-09-17", "2026-09-17")
	if err != nil {
		t.Fatal(err)
	}
	if f["2026-09-17"] != 7.1532 {
		t.Fatalf("adj_factor: %v", f)
	}
}

func TestTushareErrorCode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 401, "msg": "抱歉，您没有访问该接口的权限",
			"data": map[string]any{"fields": []string{}, "items": [][]any{}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ts := NewTushare(nil, "bad", 1000)
	old := tsAPI
	setTSAPI(srv.URL)
	defer setTSAPI(old)

	if _, err := ts.StockKlines(context.Background(), 1, "600519", "", ""); err == nil {
		t.Fatal("should fail with permission error")
	}
}

func TestTushareCodeConversion(t *testing.T) {
	cases := map[[2]any]string{
		{1, "600519"}: "600519.SH",
		{0, "000001"}: "000001.SZ",
		{0, "300750"}: "300750.SZ",
		{0, "830001"}: "830001.BJ",
	}
	for in, want := range cases {
		got := tsCode(in[0].(int), in[1].(string))
		if got != want {
			t.Fatalf("tsCode(%v) = %s, want %s", in, got, want)
		}
	}
	if tsIndexCode("000300") != "000300.SH" {
		t.Fatal("index code")
	}
}

func htthttptestServer(mux *http.ServeMux) *httptest.Server { return httptest.NewServer(mux) }
