package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTushareVerificationScopeAndRedaction(t *testing.T) {
	const token = "fixture-private"
	var calls int
	var reply string
	ts := NewTushare(slog.Default(), token, 1000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req tsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token != token || req.APIName != "daily" || req.Params["ts_code"] == nil || r.URL.RawQuery != "" {
			t.Error("验证应只提交一次普通日线请求，凭证不能放进 URL")
		}
		fmt.Fprint(w, reply)
	}))
	defer server.Close()
	old := tsAPI
	setTSAPI(server.URL)
	defer setTSAPI(old)
	cases := []struct{ body, want string }{
		{`{"code":0,"data":{"fields":["trade_date","close"],"items":[["20261211",8.8]]}}`, ""},
		{`{"code":0,"data":{"fields":["trade_date"],"items":[["20261211"]]}}`, "没有返回可用"},
		{`{"code":-1,"msg":"token不对 fixture-private"}`, "无效"},
		{`{"code":-1,"msg":"权限不足 fixture-private"}`, "权限"},
		{`{"code":-1,"msg":"频率超限(1次/小时) fixture-private"}`, "限流"},
		{"unparseable " + token, "暂时无法验证"},
	}
	for i, c := range cases {
		reply = c.body
		err := ts.Verify(context.Background(), time.Now())
		if calls != 2*i+1 || (c.want == "") != (err == nil) || (err != nil && (!strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token))) {
			t.Fatalf("第 %d 个响应分类或调用次数不符", i)
		}
		_, err = ts.StockKlines(context.Background(), 1, "600519", "", "")
		if err != nil && strings.Contains(err.Error(), token) {
			t.Fatalf("第 %d 个原始错误包含凭证", i)
		}
	}
}

func TestEastmoneyContinuesOnlyConsistentPages(t *testing.T) {
	for _, scenario := range []string{"same", "new-day", "changed"} {
		t.Run(scenario, func(t *testing.T) {
			em := NewEastmoney(slog.Default(), 3)
			var calls []int
			first := true
			fetch := func(pn int) (emListResp, error) {
				calls = append(calls, pn)
				var result emListResp
				if first && pn == 3 {
					return result, errors.New("临时断网")
				}
				result.Data.Total = 201
				for i := (pn - 1) * 100; i < min(pn*100, 201); i++ {
					code := fmt.Sprintf("%06d", 600000+i)
					if !first && scenario == "changed" {
						code = fmt.Sprintf("%06d", 601000+i)
					}
					result.Data.Diff = append(result.Data.Diff, emStockField{F12: code})
				}
				return result, nil
			}
			if rows, err := em.readList("2026-12-11", fetch); err == nil || len(rows) != 0 || !strings.Contains(err.Error(), "第 3 页") {
				t.Fatal("中途断网不能交付部分名单")
			}
			calls = nil
			first = false
			date := "2026-12-11"
			if scenario == "new-day" {
				date = "2026-12-12"
			}
			rows, err := em.readList(date, fetch)
			expected := map[string][]int{"same": {2, 3}, "new-day": {1, 2, 3}, "changed": {2, 1, 2, 3}}
			if err != nil || len(rows) != 201 || !slices.Equal(calls, expected[scenario]) {
				t.Fatal("恢复页码异常", err, len(rows), calls)
			}
			if scenario == "changed" && rows[0].Code != "601000" {
				t.Error("名单变化后混用了旧页面")
			}
			if len(em.listPrefix) > 0 {
				t.Error("成功后应该清空临时列表")
			}
		})
	}
}

func TestPublicProvidersAreIndependent(t *testing.T) {
	c := NewSource(slog.Default(), 3, "auto", "demo-for-routing", 0.8).(*Composite)
	for _, e := range c.rawChain {
		for range healthFails {
			e.recordFail()
		}
	}
	if c.etfChain[0].name != "tencent" {
		t.Fatal("自动模式 ETF 应优先使用腾讯")
	}
	for _, chain := range [][]*srcEntry{c.finChain, c.listChain} {
		for _, e := range chain {
			if !e.available() {
				t.Fatal("行情接口冷却不应使财务或股票列表不可用")
			}
		}
	}
}

func TestEastmoneyRejectsTruncatedStockList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":{"total":321,"diff":[{"f12":"600519","f14":"样本","f13":1}]}}`)
	}))
	defer srv.Close()
	em := NewEastmoney(slog.Default(), 1000)
	em.base = srv.URL
	if _, err := em.ListStocks(context.Background()); err == nil || !strings.Contains(err.Error(), "不完整") {
		t.Fatal("缺页响应不应用于全量更新")
	}
}

func TestStockListFallsBackToCompleteSelectionOnly(t *testing.T) {
	const sh = `{"SECUCODE":"600519.SH","SECURITY_CODE":"600519","SECURITY_NAME_ABBR":"样本沪","LISTING_DATE":"2001-08-27","INDUSTRY":"饮料"}`
	const sz = `{"SECUCODE":"000001.SZ","SECURITY_CODE":"000001","SECURITY_NAME_ABBR":"样本深","LISTING_DATE":"1991-04-03","INDUSTRY":"银行"}`
	const bj = `{"SECUCODE":"920001.BJ","SECURITY_CODE":"920001","SECURITY_NAME_ABBR":"样本北","LISTING_DATE":"2024-01-02","INDUSTRY":"设备"}`
	for _, tc := range []struct {
		name  string
		count int
		last  string
	}{
		{"正常", 3, bj},
		{"缺页", 4, bj},
		{"重复", 3, sh},
		{"上市日缺失", 3, strings.ReplaceAll(bj, "2024-01-02", "")},
		{"漏市场", 3, strings.ReplaceAll(bj, ".BJ", ".SH")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/qt/clist/get", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"data":{"total":321,"diff":[]}}`)
			})
			mux.HandleFunc("/selection", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("p") == "1" {
					fmt.Fprintf(w, `{"success":true,"result":{"currentpage":1,"nextpage":true,"count":%d,"data":[%s,%s]}}`, tc.count, sz, sh)
				} else {
					fmt.Fprintf(w, `{"success":true,"result":{"currentpage":2,"nextpage":false,"count":%d,"data":[%s]}}`, tc.count, tc.last)
				}
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			c := NewSource(slog.Default(), 1000, "auto", "fixture", 0.8).(*Composite)
			c.listChain = c.listChain[1:] // 不访问外网
			c.em.base = server.URL
			c.em.sleep = func(context.Context, time.Duration) error { return nil }
			c.listChain[1].impl.(*selectionList).endpoint = server.URL + "/selection"
			rows, err := c.ListStocks(t.Context())
			if tc.name != "正常" {
				if err == nil || len(rows) != 0 {
					t.Fatal("不能使用残缺的备用名单")
				}
				return
			}
			if err != nil || len(rows) != 3 || !rows[0].Supplemental || rows[1].Market != 1 || rows[2].Code != "920001" || rows[2].ListDate != "2024-01-02" {
				t.Fatal("备用名单未正确映射", rows, err)
			}
		})
	}
}
