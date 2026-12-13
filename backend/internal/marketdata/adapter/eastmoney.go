package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	emBase         = "https://push2.eastmoney.com"
	emListFallback = "https://push2delay.eastmoney.com" // 列表主机不可达时的延时行情兜底
	emHisBase      = "https://push2his.eastmoney.com"
	emDataCenter   = "https://datacenter-web.eastmoney.com"
	emPageSize     = 100
	emMaxRetries   = 3
	emUserAgent    = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"
	// 沪深主板+创业板+科创板+北交所；范围开关在 sync 层做，adapter 拉全集
	emListFS = "m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23,m:0+t:81+s:2048"
)

// Eastmoney 东方财富公开接口实现。base URL 为字段以便测试替换。
type Eastmoney struct {
	base       string
	hisBase    string
	dataCenter string
	http       *http.Client
	lim        *rate.Limiter
	log        *slog.Logger
	sleep      func(ctx context.Context, d time.Duration) error
	// 列表分约 60 页，连接中断后保留本次已经取到的整页，不能把它作为完整名单入库。
	listMu     sync.Mutex
	listDate   string
	listTotal  int
	listPrefix []StockInfo
}

func NewEastmoney(log *slog.Logger, qps float64) *Eastmoney {
	return &Eastmoney{
		base:       emBase,
		hisBase:    emHisBase,
		dataCenter: emDataCenter,
		http:       &http.Client{Timeout: 15 * time.Second},
		lim:        rate.NewLimiter(rate.Limit(qps), 1),
		log:        log,
		sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
	}
}

// getJSON 带限流与指数退避重试的 GET。
// 只对“瞬时性”错误重试（网络错误、429、5xx）；200 但解析失败视为接口变更，
// 立即返回错误——重试只会造成请求风暴触发封禁。
func (e *Eastmoney) getJSON(ctx context.Context, rawURL string, out any) error {
	var lastErr error
	for attempt := 0; attempt < emMaxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second
			if err := e.sleep(ctx, backoff); err != nil {
				return err
			}
			e.log.Warn("eastmoney retry", "attempt", attempt, "url", rawURL, "error", lastErr)
		}
		if err := e.lim.Wait(ctx); err != nil {
			return err
		}
		if err := e.sleep(ctx, jitterPause()); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", emUserAgent)
		req.Header.Set("Referer", "https://quote.eastmoney.com/")
		resp, err := e.http.Do(req)
		if err != nil {
			lastErr = err // 网络错误：可重试
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			continue // 瞬时：可重试
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("http %d: %.200s", resp.StatusCode, body)
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s: %w", truncate(body, 200), err) // 接口变更：不重试
		}
		return nil
	}
	return fmt.Errorf("eastmoney get failed after %d tries: %w", emMaxRetries, lastErr)
}

// getJSONAnyHost 依次尝试多个主机（每个主机内部含退避重试）。
func (e *Eastmoney) getJSONAnyHost(ctx context.Context, hosts []string, path string, out any) error {
	var lastErr error
	for i, h := range hosts {
		if err := e.getJSON(ctx, h+path, out); err != nil {
			lastErr = err
			continue
		}
		// 当页成功的主机优先用于下一页，避免对断开的主机每页再次重试。
		hosts[0], hosts[i] = hosts[i], hosts[0]
		return nil
	}
	return lastErr
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}

// ---- 股票列表 ----

type emListResp struct {
	Data struct {
		Total int            `json:"total"`
		Diff  []emStockField `json:"diff"`
	} `json:"data"`
}

// emFlexNum 兼容东财返回的数字/字符串数字/"-" 三种形态（如上市日期 f26）。
type emFlexNum struct {
	n int64
}

func (f *emFlexNum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "-" || s == "null" {
		f.n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// 容忍小数形态
		ff, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			f.n = 0
			return nil
		}
		f.n = int64(ff)
	}
	f.n = v
	return nil
}

type emStockField struct {
	F12  string    `json:"f12"`  // 代码
	F13  int       `json:"f13"`  // 市场：1=沪 0=深/北
	F14  string    `json:"f14"`  // 名称
	F26  emFlexNum `json:"f26"`  // 上市日期 YYYYMMDD，未上市为 "-"
	F100 string    `json:"f100"` // 行业
}

func (e *Eastmoney) ListStocks(ctx context.Context) ([]StockInfo, error) {
	hosts := []string{e.base, emListFallback}
	return e.readList(time.Now().Format(time.DateOnly), func(pn int) (emListResp, error) {
		path := fmt.Sprintf("/api/qt/clist/get?pn=%d&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f12&fs=%s&fields=f12,f13,f14,f26,f100",
			pn, emPageSize, url.QueryEscape(emListFS))
		var resp emListResp
		err := e.getJSONAnyHost(ctx, hosts, path, &resp)
		if err != nil && ctx.Err() == nil && e.log != nil {
			e.log.Warn("股票列表请求失败", "page", pn, "error", err)
		}
		return resp, err
	})
}

func (e *Eastmoney) readList(today string, page func(int) (emListResp, error)) ([]StockInfo, error) {
	e.listMu.Lock()
	defer e.listMu.Unlock()
	// 只允许同一天续抓。重读交界的一页核对代码和总数，名单发生变化就从头开始。
	var all []StockInfo
	if e.listDate == today {
		all = e.listPrefix
	}
	e.listPrefix = nil
	start := max(1, len(all)/emPageSize)
	for pn := start; ; pn++ {
		resp, err := page(pn)
		if err != nil {
			e.listDate, e.listPrefix = today, all
			return nil, fmt.Errorf("东方财富股票列表第 %d 页下载中断，请稍后重试", pn)
		}
		if pn == start && len(all) > 0 {
			match := resp.Data.Total == e.listTotal && len(resp.Data.Diff) == emPageSize
			for i, d := range resp.Data.Diff {
				if !match || d.F12 != all[(pn-1)*emPageSize+i].Code {
					match = false
					break
				}
			}
			if !match {
				all = nil
				start = 0
				pn = 0
				continue
			}
			all = all[:(pn-1)*emPageSize]
		}
		if pn == 1 {
			e.listTotal = resp.Data.Total
		}
		if resp.Data.Total != e.listTotal {
			return nil, fmt.Errorf("股票列表总数发生变化，请稍后重试")
		}
		for _, d := range resp.Data.Diff {
			all = append(all, StockInfo{
				Code:     d.F12,
				Name:     d.F14,
				Industry: d.F100,
				ListDate: ymd8(d.F26.n),
				Market:   d.F13,
			})
		}
		if len(resp.Data.Diff) > emPageSize || (resp.Data.Total > 0 && len(all) > resp.Data.Total) {
			return nil, fmt.Errorf("股票列表分页数量不一致，请稍后重试")
		}
		if len(resp.Data.Diff) < emPageSize && len(all) < resp.Data.Total {
			return nil, fmt.Errorf("股票列表不完整，只收到 %d / %d 只，请稍后重试", len(all), resp.Data.Total)
		}
		if len(resp.Data.Diff) < emPageSize || (resp.Data.Total > 0 && len(all) >= resp.Data.Total) {
			break
		}
	}
	return all, nil
}

func ymd8(v int64) string {
	if v <= 19000101 {
		return ""
	}
	s := strconv.FormatInt(v, 10)
	if len(s) != 8 {
		return ""
	}
	return s[:4] + "-" + s[4:6] + "-" + s[6:8]
}

// ---- K 线 ----

type emKlineResp struct {
	Data struct {
		Code   string   `json:"code"`
		Market int      `json:"market"`
		Name   string   `json:"name"`
		Total  int      `json:"dktotal"`
		Klines []string `json:"klines"`
	} `json:"data"`
}

// emKlines 拉取 K 线并按 fields2 解析。full=true 解析 7 列（OHLCV），
// 否则只解析 2 列（日期,收盘）。
func (e *Eastmoney) emKlines(ctx context.Context, secid, beg, end string, fqt int, full bool) ([]KlineRow, error) {
	begD := compactDate(beg, "0")
	endD := compactDate(end, "20500101")
	fields2 := "f51,f53"
	if full {
		fields2 = "f51,f52,f53,f54,f55,f56,f57"
	}
	u := fmt.Sprintf("%s/api/qt/stock/kline/get?secid=%s&klt=101&fqt=%d&beg=%s&end=%s&fields1=f1,f2,f3,f4,f5,f6&fields2=%s",
		e.hisBase, secid, fqt, begD, endD, fields2)
	var resp emKlineResp
	if err := e.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	return parseKlineLines(resp.Data.Klines, full), nil
}

// parseKlineLines 解析东财 klines 数组。
// full=true：日期,开,收,高,低,量(手),额(元)；false：日期,收盘。
func parseKlineLines(lines []string, full bool) []KlineRow {
	rows := make([]KlineRow, 0, len(lines))
	for _, line := range lines {
		parts := strings.Split(line, ",")
		if full {
			if len(parts) < 7 {
				continue
			}
			var r KlineRow
			r.Date = parts[0]
			r.Open = parseF(parts[1])
			r.Close = parseF(parts[2])
			r.High = parseF(parts[3])
			r.Low = parseF(parts[4])
			r.Volume = int64(parseF(parts[5]) * 100)
			r.Amount = parseF(parts[6])
			rows = append(rows, r)
		} else {
			if len(parts) < 2 {
				continue
			}
			rows = append(rows, KlineRow{Date: parts[0], Close: parseF(parts[1])})
		}
	}
	return rows
}

func parseF(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// compactDate "2006-01-02" -> "20060102"；空串返回 def。
func compactDate(date, def string) string {
	if date == "" {
		return def
	}
	if len(date) == 10 && date[4] == '-' {
		return date[:4] + date[5:7] + date[8:10]
	}
	return def
}

func secid(market int, code string) string {
	return fmt.Sprintf("%d.%s", market, code)
}

func (e *Eastmoney) StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error) {
	return e.emKlines(ctx, secid(market, code), beg, end, 0, true)
}

func (e *Eastmoney) StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	rows, err := e.emKlines(ctx, secid(market, code), beg, end, 2, false)
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(rows))
	for _, r := range rows {
		m[r.Date] = r.Close
	}
	return m, nil
}

// StockQfqCloses 前复权收盘价（fqt=1）。
func (e *Eastmoney) StockQfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	rows, err := e.emKlines(ctx, secid(market, code), beg, end, 1, false)
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(rows))
	for _, r := range rows {
		m[r.Date] = r.Close
	}
	return m, nil
}

// IndexKlines 沪深指数 market=1。指数无复权（fqt=0）。
func (e *Eastmoney) IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error) {
	return e.emKlines(ctx, secid(1, indexCode), beg, end, 0, true)
}

// ---- 财务指标 ----

type emFinResp struct {
	Result struct {
		Pages int        `json:"pages"`
		Data  []emFinRow `json:"data"`
	} `json:"result"`
}

type emFinRow struct {
	SECURITY_CODE string   `json:"SECURITY_CODE"`
	REPORTDATE    string   `json:"REPORTDATE"` // 2026-06-30 00:00:00
	NOTICE_DATE   string   `json:"NOTICE_DATE"`
	BASIC_EPS     *float64 `json:"BASIC_EPS"`
	BPS           *float64 `json:"BPS"`
	WEIGHTAVG_ROE *float64 `json:"WEIGHTAVG_ROE"`
	YSTZ          *float64 `json:"YSTZ"`  // 营收同比 %
	SJLTZ         *float64 `json:"SJLTZ"` // 净利润同比 %
	XSMLL         *float64 `json:"XSMLL"` // 毛利率 %
}

func emDate(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return ""
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func (e *Eastmoney) Financials(ctx context.Context, code string, limit int) ([]FinRow, error) {
	u := fmt.Sprintf("%s/api/data/v1/get?reportName=RPT_LICO_FN_CPD&columns=ALL&filter=%s&pageNumber=1&pageSize=%d&sortColumns=REPORTDATE&sortTypes=-1",
		e.dataCenter, url.QueryEscape(fmt.Sprintf(`(SECURITY_CODE="%s")`, code)), limit)
	var resp emFinResp
	if err := e.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	rows := make([]FinRow, 0, len(resp.Result.Data))
	for _, d := range resp.Result.Data {
		rows = append(rows, FinRow{
			ReportPeriod: emDate(d.REPORTDATE),
			AnnounceDate: emDate(d.NOTICE_DATE),
			EPS:          deref(d.BASIC_EPS),
			BPS:          deref(d.BPS),
			ROE:          deref(d.WEIGHTAVG_ROE),
			RevenueYoY:   deref(d.YSTZ),
			ProfitYoY:    deref(d.SJLTZ),
			GrossMargin:  deref(d.XSMLL),
		})
	}
	return rows, nil
}
