package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	txBase     = "https://web.ifzq.gtimg.cn"
	txPageSize = 800 // 单次请求上限（按年分页，一年交易日 < 250）
)

// Tencent 腾讯行情 K 线源（东财 K 线主机不可用时的兜底）。
// 注意：腾讯 K 线无成交额列，Amount 以 close × volume(股) 近似（池过滤用，误差通常 <2%）。
type Tencent struct {
	base  string
	http  *http.Client
	lim   *rate.Limiter
	log   *slog.Logger
	sleep func(ctx context.Context, d time.Duration) error
}

func NewTencent(log *slog.Logger, qps float64) *Tencent {
	return &Tencent{
		base: txBase,
		http: &http.Client{Timeout: 15 * time.Second},
		lim:  rate.NewLimiter(rate.Limit(qps), 1),
		log:  log,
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

// txSymbol 东财市场号 → 腾讯前缀。
func txSymbol(market int, code string) string {
	if market == 1 || strings.HasPrefix(code, "6") {
		return "sh" + code
	}
	if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
		return "bj" + code
	}
	return "sz" + code
}

type txKlineResp struct {
	Code int                                   `json:"code"`
	Msg  string                                `json:"msg"`
	Data map[string]map[string]json.RawMessage `json:"data"`
}

// getJSON 限流 + 退避重试（仅网络/5xx；解析错误不重试）。
func (t *Tencent) getJSON(ctx context.Context, rawURL string, out any) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := t.sleep(ctx, time.Duration(1<<uint(attempt-1))*time.Second); err != nil {
				return err
			}
			t.log.Warn("tencent retry", "attempt", attempt, "error", lastErr)
		}
		if err := t.lim.Wait(ctx); err != nil {
			return err
		}
		if err := t.sleep(ctx, jitterPause()); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", emUserAgent)
		req.Header.Set("Referer", "https://gu.qq.com/")
		resp, err := t.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			continue
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s: %w", truncate(body, 200), err)
		}
		return nil
	}
	return fmt.Errorf("tencent get failed: %w", lastErr)
}

// fetchKlines 按年分页拉取。fq="" 不复权（kline 端点），"qfq"/"hfq" 复权（fqkline 端点）。
func (t *Tencent) fetchKlines(ctx context.Context, symbol, beg, end, fq string) ([]KlineRow, error) {
	if beg == "" {
		beg = "1990-12-19"
	}
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}
	startYear, _ := strconv.Atoi(beg[:4])
	endYear, _ := strconv.Atoi(end[:4])

	var all []KlineRow
	seen := map[string]bool{}
	for y := startYear; y <= endYear; y++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		yb := fmt.Sprintf("%d-01-01", y)
		ye := fmt.Sprintf("%d-12-31", y)
		if yb < beg {
			yb = beg
		}
		if ye > end {
			ye = end
		}

		// 端点：raw 用 web 版 kline；复权优先 App 域名 proxy.finance.qq.com
		// （与 web 版同数据、独立限流池，web 501 时通常仍可用），失败回退 web。
		var urls []string
		if fq == "" {
			urls = []string{fmt.Sprintf("%s/appstock/app/kline/kline?param=%s,day,%s,%s,%d",
				t.base, symbol, yb, ye, txPageSize)}
		} else {
			urls = []string{
				fmt.Sprintf("https://proxy.finance.qq.com/ifzqgtimg/appstock/app/newfqkline/get?param=%s,day,%s,%s,%d,%s",
					symbol, yb, ye, txPageSize, fq),
				fmt.Sprintf("%s/appstock/app/fqkline/get?param=%s,day,%s,%s,%d,%s",
					t.base, symbol, yb, ye, txPageSize, fq),
			}
		}

		var rows [][]string
		var lastErr error
		parsed := false
		for _, u := range urls {
			var resp txKlineResp
			if err := t.getJSON(ctx, u, &resp); err != nil {
				lastErr = err
				continue
			}
			sym, ok := resp.Data[symbol]
			if !ok {
				continue
			}
			// 指数即使带 qfq 参数也返回原始 "day" 键，做键回退
			keys := []string{"day"}
			if fq != "" {
				keys = []string{fq + "day", "day"}
			}
			var raw json.RawMessage
			for _, k := range keys {
				if r, exist := sym[k]; exist {
					raw, ok = r, true
					break
				}
			}
			if !ok {
				continue
			}
			var rawRows []json.RawMessage
			if err := json.Unmarshal(raw, &rawRows); err != nil {
				lastErr = fmt.Errorf("decode %s rows: %w", symbol, err)
				continue
			}
			for _, rr := range rawRows {
				// 列级解析：App 端（proxy 域名）的行内嵌空对象 {} 等非字符串列，逐列取字符串
				var cells []json.RawMessage
				if err := json.Unmarshal(rr, &cells); err != nil {
					continue
				}
				r := make([]string, 0, len(cells))
				for _, c := range cells {
					var s string
					if json.Unmarshal(c, &s) == nil {
						r = append(r, s)
					}
				}
				if len(r) < 6 {
					continue
				}
				rows = append(rows, r)
			}
			parsed = true
			break
		}
		if !parsed && lastErr != nil {
			return nil, lastErr
		}

		for _, r := range rows {
			if len(r) < 6 || seen[r[0]] {
				continue
			}
			seen[r[0]] = true
			open, close_ := parseF(r[1]), parseF(r[2])
			high, low := parseF(r[3]), parseF(r[4])
			vol := parseF(r[5])
			all = append(all, KlineRow{
				Date:   r[0],
				Open:   open,
				Close:  close_,
				High:   high,
				Low:    low,
				Volume: int64(vol * 100),
				Amount: close_ * vol * 100, // 近似成交额（腾讯无此列）
			})
		}
	}
	return all, nil
}

func (t *Tencent) StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error) {
	return t.fetchKlines(ctx, txSymbol(market, code), beg, end, "")
}

func (t *Tencent) StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	rows, err := t.fetchKlines(ctx, txSymbol(market, code), beg, end, "hfq")
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(rows))
	for _, r := range rows {
		m[r.Date] = r.Close
	}
	return m, nil
}

// StockQfqCloses 前复权收盘价 map[date]close。
// 注意：场内基金（ETF）只能用前复权——腾讯给 ETF 的后复权带加性分量（像把累计现金分红直接加回价格），
// 酒ETF 2024 年 9 月底连续涨停时它的后复权每天只涨 6% 左右、而前复权与原始价一致（10%）。
func (t *Tencent) StockQfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	rows, err := t.fetchKlines(ctx, txSymbol(market, code), beg, end, "qfq")
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(rows))
	for _, r := range rows {
		m[r.Date] = r.Close
	}
	return m, nil
}

// IndexKlines 指数（sh 前缀，fq 参数仅为满足接口格式，返回即原始价）。
func (t *Tencent) IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error) {
	return t.fetchKlines(ctx, "sh"+indexCode, beg, end, "qfq")
}
