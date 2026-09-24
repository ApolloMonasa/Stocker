package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fixture 取自 2026-09-17 对东财线上接口的真实采样，离线验证解析逻辑。

func TestParseKlineLinesFull(t *testing.T) {
	lines := []string{
		"2025-09-05,1471.00,1483.00,1486.97,1464.00,37388,5519312163.00",
		"2025-09-08,1483.00,1501.23,1506.44,1477.50,51383,7682065696.00",
	}
	rows := parseKlineLines(lines, true)
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	r := rows[0]
	if r.Date != "2025-09-05" || r.Open != 1471.00 || r.Close != 1483.00 || r.High != 1486.97 || r.Low != 1464.00 {
		t.Errorf("OHLC mismatch: %+v", r)
	}
	// 东财量单位为手，需 ×100 换算为股
	if r.Volume != 3738800 {
		t.Errorf("volume want 3738800, got %d", r.Volume)
	}
	if r.Amount != 5519312163.00 {
		t.Errorf("amount mismatch: %v", r.Amount)
	}
}

func TestParseKlineLinesCloseOnly(t *testing.T) {
	rows := parseKlineLines([]string{"2025-09-05,1483.00", "bad-line"}, false)
	if len(rows) != 1 || rows[0].Close != 1483.00 {
		t.Fatalf("close-only parse failed: %+v", rows)
	}
}

func TestYMD8AndCompactDate(t *testing.T) {
	if got := ymd8(20201029); got != "2020-10-29" {
		t.Errorf("ymd8: %s", got)
	}
	if got := ymd8(0); got != "" {
		t.Errorf("ymd8 zero: %s", got)
	}
	if got := compactDate("2025-01-02", "x"); got != "20250102" {
		t.Errorf("compactDate: %s", got)
	}
	if got := compactDate("", "def"); got != "def" {
		t.Errorf("compactDate empty: %s", got)
	}
}

func TestListStocksAndFinancialsViaTestServer(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/qt/clist/get", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"total": 2,
				"diff": []map[string]any{
					{"f12": "600519", "f13": 1, "f14": "贵州茅台", "f26": 20010827, "f100": "白酒"},
					{"f12": "000001", "f13": 0, "f14": "平安银行", "f26": 19910403, "f100": "银行"},
				},
			},
		})
	})
	mux.HandleFunc("/api/data/v1/get", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": map[string]any{
				"pages": 1,
				"data": []map[string]any{
					{
						"SECURITY_CODE": "600519", "REPORTDATE": "2026-06-30 00:00:00",
						"NOTICE_DATE": "2026-08-15 00:00:00", "BASIC_EPS": 35.57,
						"BPS": 200.99, "WEIGHTAVG_ROE": 16.75, "YSTZ": 1.3,
						"SJLTZ": -1.95, "XSMLL": 89.56,
					},
				},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e := NewEastmoney(nil, 1000)
	e.base, e.dataCenter = srv.URL, srv.URL

	stocks, err := e.ListStocks(context.Background())
	if err != nil {
		t.Fatalf("ListStocks: %v", err)
	}
	if len(stocks) != 2 {
		t.Fatalf("want 2 stocks, got %d", len(stocks))
	}
	if stocks[0].Code != "600519" || stocks[0].Name != "贵州茅台" ||
		stocks[0].ListDate != "2001-08-27" || stocks[0].Industry != "白酒" || stocks[0].Market != 1 {
		t.Errorf("stock field mismatch: %+v", stocks[0])
	}

	fins, err := e.Financials(context.Background(), "600519", 4)
	if err != nil {
		t.Fatalf("Financials: %v", err)
	}
	if len(fins) != 1 {
		t.Fatalf("want 1 fin row, got %d", len(fins))
	}
	f := fins[0]
	if f.ReportPeriod != "2026-06-30" || f.AnnounceDate != "2026-08-15" {
		t.Errorf("date mapping mismatch: %+v", f)
	}
	if f.EPS != 35.57 || f.BPS != 200.99 || f.ROE != 16.75 || f.RevenueYoY != 1.3 ||
		f.ProfitYoY != -1.95 || f.GrossMargin != 89.56 {
		t.Errorf("financial field mismatch: %+v", f)
	}
}
