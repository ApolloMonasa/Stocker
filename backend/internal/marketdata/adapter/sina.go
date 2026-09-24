package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	sinaKlineBase = "https://quotes.sina.cn/cn/api/jsonp_v2.php/var%20_=/CN_MarketDataService.getKLineData"
	sinaHqBase    = "https://hq.sinajs.cn/list="
	sinaReferer   = "https://finance.sina.com.cn"
	sinaMaxBars   = 1023 // 单次上限（约 4 年日线）
	sinaBatch     = 60   // 实时行情单次批量上限
)

// Sina 新浪财经：日K（不复权，无成交额，约 4 年深度）+ 批量实时行情。
// 实时行情是新浪独有能力（东财/腾讯源未实现），给推荐页现价刷新用。
type Sina struct {
	http  *http.Client
	lim   *rate.Limiter
	log   *slog.Logger
	sleep func(ctx context.Context, d time.Duration) error
}

func NewSina(log *slog.Logger, qps float64) *Sina {
	return &Sina{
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

func (s *Sina) get(ctx context.Context, url string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := s.sleep(ctx, time.Duration(1<<uint(attempt-1))*time.Second); err != nil {
				return nil, err
			}
			s.log.Warn("sina retry", "attempt", attempt, "error", lastErr)
		}
		if err := s.lim.Wait(ctx); err != nil {
			return nil, err
		}
		if err := s.sleep(ctx, jitterPause()); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", emUserAgent)
		req.Header.Set("Referer", sinaReferer)
		resp, err := s.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("http %d: %.200s", resp.StatusCode, body)
		}
		// 新浪返回 GBK，代码与数字均为 ASCII，直接按字节处理即可
		return body, nil
	}
	return nil, fmt.Errorf("sina get failed: %w", lastErr)
}

func sinaSymbol(market int, code string) string {
	if market == 1 || strings.HasPrefix(code, "6") {
		return "sh" + code
	}
	if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
		return "bj" + code
	}
	return "sz" + code
}

type sinaKlineRow struct {
	Day    string `json:"day"`
	Open   string `json:"open"`
	High   string `json:"high"`
	Low    string `json:"low"`
	Close  string `json:"close"`
	Volume string `json:"volume"`
}

// StockKlines 日K（不复权）。新浪仅约 4 年深度且无成交额（Amount 以 close×volume 近似），
// 定位为第三兜底源。beg 早于可用范围时返回能取到的部分。
func (s *Sina) StockKlines(ctx context.Context, market int, code, beg, _ string) ([]KlineRow, error) {
	u := fmt.Sprintf("%s?symbol=%s&scale=240&ma=no&datalen=%d", sinaKlineBase, sinaSymbol(market, code), sinaMaxBars)
	body, err := s.get(ctx, u)
	if err != nil {
		return nil, err
	}
	rows, err := parseSinaKlines(body)
	if err != nil {
		return nil, err
	}
	if beg != "" {
		out := rows[:0]
		for _, r := range rows {
			if r.Date >= beg {
				out = append(out, r)
			}
		}
		rows = out
	}
	return rows, nil
}

// parseSinaKlines 解析 jsonp 包裹的日K数组：var _=([{...},{...}]);
func parseSinaKlines(body []byte) ([]KlineRow, error) {
	text := string(body)
	l := strings.IndexByte(text, '[')
	r := strings.LastIndexByte(text, ']')
	if l < 0 || r < l {
		return nil, fmt.Errorf("sina kline: no json array in %.120s", text)
	}
	var raw []sinaKlineRow
	if err := json.Unmarshal(body[l:r+1], &raw); err != nil {
		return nil, fmt.Errorf("sina kline decode: %w", err)
	}
	out := make([]KlineRow, 0, len(raw))
	for _, x := range raw {
		vol := parseF(x.Volume)
		out = append(out, KlineRow{
			Date:   x.Day,
			Open:   parseF(x.Open),
			High:   parseF(x.High),
			Low:    parseF(x.Low),
			Close:  parseF(x.Close),
			Volume: int64(vol), // 新浪 volume 单位为股
			Amount: parseF(x.Close) * vol,
		})
	}
	return out, nil
}

// IndexKlines 指数日K（新浪同样支持 sh000001 等指数符号）。
func (s *Sina) IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error) {
	return s.StockKlines(ctx, 1, indexCode, beg, end)
}

// RealtimeQuotes 批量实时行情（新浪独有；一次最多 sinaBatch 只，自动分批）。
func (s *Sina) RealtimeQuotes(ctx context.Context, marketOf func(code string) int, codes []string) (map[string]Quote, error) {
	out := make(map[string]Quote, len(codes))
	for i := 0; i < len(codes); i += sinaBatch {
		end := i + sinaBatch
		if end > len(codes) {
			end = len(codes)
		}
		batch := codes[i:end]
		var sb strings.Builder
		for _, c := range batch {
			sb.WriteString(",")
			sb.WriteString(sinaSymbol(marketOf(c), c))
		}
		body, err := s.get(ctx, sinaHqBase+sb.String()[1:])
		if err != nil {
			return nil, err
		}
		parseSinaQuotes(string(body), out)
	}
	return out, nil
}

// parseSinaQuotes 解析 hq.sinajs.cn 批量返回（GBK；中文名可能乱码但字段定位不受影响）。
// 字段序：0名称 1开 2昨收 3现价 4高 5低 6买一 7卖一 8成交量(股) 9成交额 ... 30日期 31时间
func parseSinaQuotes(text string, out map[string]Quote) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 || !strings.HasPrefix(line, "var hq_str_") {
			continue
		}
		sym := strings.TrimPrefix(line[:eq], "var hq_str_") // sh600519
		code := sym[len(sym)-6:]
		quote := strings.Trim(line[eq+1:], `";`)
		f := strings.Split(quote, ",")
		if len(f) < 32 {
			continue
		}
		out[code] = Quote{
			Code:      code,
			Name:      f[0], // GBK 未转码，中文名可能乱码；展示名以 stocks 表为准
			Open:      parseF(f[1]),
			PrevClose: parseF(f[2]),
			Price:     parseF(f[3]),
			High:      parseF(f[4]),
			Low:       parseF(f[5]),
			Volume:    parseF(f[8]),
			Amount:    parseF(f[9]),
			Time:      f[30] + " " + f[31],
		}
	}
}
