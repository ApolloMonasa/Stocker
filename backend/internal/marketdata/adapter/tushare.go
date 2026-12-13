package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
	"log/slog"
)

// Tushare Pro 官方数据接口（https://tushare.pro）。
// Token 制，官方服务端按账号权限及接口限频。
// 这是东财/腾讯网页接口被封时的稳定替代源。
//
// 接口能力与本项目口径的对应：
//   - daily         → 不复权日线（vol 手→股，amount 千元→元）；按 trade_date 取全市场、带 pre_close
//   - daily_basic   → 每日指标（股息率 / 市值 / 估值；免费档 1 次/分钟，单次可返回全市场）
//   - adj_factor    → 复权因子（后复权口径，与 docs/data-conventions.md 第 1 节一致，
//     可直接入库，无需从 hfq/raw 推导）
//   - stock_basic   → 股票列表
//   - index_daily   → 指数日线
//   - fina_indicator→ 财务指标（含公告日；积分门槛较高，失败自动回退其他源）
const tsMaxRows = 5000 // 单次返回上限

// tsAPI 官方接口地址；测试中可替换。
var tsAPI = "https://api.tushare.pro"

func setTSAPI(u string) { tsAPI = u }

// Tushare 数据源。
type Tushare struct {
	token string
	http  *http.Client
	lim   *rate.Limiter
	log   *slog.Logger
}

func NewTushare(log *slog.Logger, token string, qps float64) *Tushare {
	return &Tushare{
		token: token,
		http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // 不向重定向地址转发含凭证的请求体
		}},
		lim: rate.NewLimiter(rate.Limit(qps), 1),
		log: log,
	}
}

// tsCode 本项目代码 → tushare ts_code（600519 → 600519.SH）。
func tsCode(market int, code string) string {
	if strings.HasPrefix(code, "6") {
		return code + ".SH"
	}
	if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
		return code + ".BJ"
	}
	return code + ".SZ"
}

// tsIndexCode 指数：000001（上证）/000300（沪深300）→ .SH。
func tsIndexCode(indexCode string) string {
	return indexCode + ".SH"
}

type tsRequest struct {
	APIName string         `json:"api_name"`
	Token   string         `json:"token"`
	Params  map[string]any `json:"params"`
	Fields  string         `json:"fields,omitempty"`
}

type tsResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Fields []string `json:"fields"`
		Items  [][]any  `json:"items"`
	} `json:"data"`
}

// call 调用 Tushare Pro 接口并返回行列表（field->value 的 map 数组）。
func (t *Tushare) call(ctx context.Context, api string, params map[string]any, fields string) ([]map[string]any, error) {
	body, err := json.Marshal(tsRequest{APIName: api, Token: t.token, Params: params, Fields: fields})
	if err != nil {
		return nil, err
	}
	if err := t.lim.Wait(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tsAPI, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tushare %s: HTTP %d", api, resp.StatusCode)
	}
	var out tsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("tushare %s: 数据源响应格式异常", api)
	}
	if out.Code != 0 {
		if t.token != "" {
			out.Msg = strings.ReplaceAll(out.Msg, t.token, "[已隐藏]")
		}
		return nil, fmt.Errorf("tushare %s: %s", api, out.Msg)
	}
	rows := make([]map[string]any, 0, len(out.Data.Items))
	for _, item := range out.Data.Items {
		row := make(map[string]any, len(out.Data.Fields))
		for i, f := range out.Data.Fields {
			if i < len(item) {
				row[f] = item[i]
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Verify 只请求一次普通日线，不消耗 daily_basic、stock_basic 等单独限额。
// 不把第三方的原始响应传给用户，避免凭证被回显。
func (t *Tushare) Verify(ctx context.Context, now time.Time) error {
	rows, err := t.StockKlines(ctx, 1, "600519", now.AddDate(0, 0, -30).Format(time.DateOnly), now.Format(time.DateOnly))
	if err != nil {
		msg := strings.ToLower(err.Error())
		switch {
		case strings.Contains(msg, "频率") || strings.Contains(msg, "超限") || strings.Contains(msg, "429"):
			return errors.New("Tushare 暂时限流，请稍后再验证，避免连续重试")
		case strings.Contains(msg, "token") || strings.Contains(msg, "401"):
			return errors.New("当前 Token 无效或已失效，请到 Tushare 个人中心重新复制完整的 Token")
		case strings.Contains(msg, "权限") || strings.Contains(msg, "积分") || strings.Contains(msg, "403"):
			return errors.New("此账号无法访问 Tushare 日线（daily），请在官网查看接口权限")
		default:
			return errors.New("暂时无法验证，请检查 Stocker 所在设备能否连接 Tushare，再重试")
		}
	}
	for _, row := range rows {
		if row.Close > 0 {
			return nil
		}
	}
	return errors.New("Tushare 没有返回可用的日线，请稍后再试")
}

func tsStr(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

func tsF(v any) float64 {
	s := tsStr(v)
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

// tsYmd8 "2006-01-02" → "20060102"
func tsYmd8(date string) string {
	if len(date) == 10 && date[4] == '-' {
		return date[:4] + date[5:7] + date[8:10]
	}
	return date
}

func tsYmdDash(date string) string {
	if len(date) == 8 {
		return date[:4] + "-" + date[4:6] + "-" + date[6:8]
	}
	return date
}

// ---- Source 能力实现 ----

// ListStocks 股票列表（stock_basic）。
func (t *Tushare) ListStocks(ctx context.Context) ([]StockInfo, error) {
	rows, err := t.call(ctx, "stock_basic", map[string]any{
		"list_status": "L", "exchange": "", "is_hs": "",
	}, "ts_code,symbol,name,area,industry,list_date,market")
	if err != nil {
		return nil, err
	}
	out := make([]StockInfo, 0, len(rows))
	for _, r := range rows {
		code := tsStr(r["symbol"])
		market := 0
		if strings.HasSuffix(tsStr(r["ts_code"]), ".SH") {
			market = 1
		}
		out = append(out, StockInfo{
			Code:     code,
			Name:     tsStr(r["name"]),
			Industry: tsStr(r["industry"]),
			ListDate: tsYmdDash(tsStr(r["list_date"])),
			Market:   market,
		})
	}
	return out, nil
}

// StockKlines 不复权日线（daily）。
func (t *Tushare) StockKlines(ctx context.Context, market int, code, beg, end string) ([]KlineRow, error) {
	params := map[string]any{"ts_code": tsCode(market, code)}
	if beg != "" {
		params["start_date"] = tsYmd8(beg)
	}
	if end != "" {
		params["end_date"] = tsYmd8(end)
	}
	rows, err := t.call(ctx, "daily", params, "trade_date,open,high,low,close,pre_close,vol,amount")
	if err != nil {
		return nil, err
	}
	out := make([]KlineRow, 0, len(rows))
	for _, r := range rows {
		d := tsYmdDash(tsStr(r["trade_date"]))
		if d == "" {
			continue
		}
		out = append(out, KlineRow{
			Date:     d,
			Open:     tsF(r["open"]),
			High:     tsF(r["high"]),
			Low:      tsF(r["low"]),
			Close:    tsF(r["close"]),
			PreClose: tsF(r["pre_close"]),
			Volume:   int64(tsF(r["vol"]) * 100), // 手 → 股
			Amount:   tsF(r["amount"]) * 1000,    // 千元 → 元
		})
	}
	sortKlinesByDate(out)
	return out, nil
}

// DailyByDate 按交易日一次拉取全市场日线（自动 offset 分页，单页 tsMaxRows 行）。
// 免费档 daily 可高频调用：全市场一天约 2 次请求，是增量同步与复权因子重算的批量路径。
func (t *Tushare) DailyByDate(ctx context.Context, date string) ([]KlineRow, error) {
	var out []KlineRow
	seen := map[string]bool{}
	for offset := 0; ; offset += tsMaxRows {
		rows, err := t.call(ctx, "daily", map[string]any{
			"trade_date": tsYmd8(date), "offset": offset, "limit": tsMaxRows,
		}, "ts_code,trade_date,open,high,low,close,pre_close,vol,amount")
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			// ts_code → 本项目 6 位代码（去掉 .SH/.SZ/.BJ 后缀）
			code := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(tsStr(r["ts_code"]), ".SH"), ".SZ"), ".BJ")
			d := tsYmdDash(tsStr(r["trade_date"]))
			if code == "" || d == "" || seen[code+d] {
				continue
			}
			seen[code+d] = true
			out = append(out, KlineRow{
				Code:     code,
				Date:     d,
				Open:     tsF(r["open"]),
				High:     tsF(r["high"]),
				Low:      tsF(r["low"]),
				Close:    tsF(r["close"]),
				PreClose: tsF(r["pre_close"]),
				Volume:   int64(tsF(r["vol"]) * 100), // 手 → 股
				Amount:   tsF(r["amount"]) * 1000,    // 千元 → 元
			})
		}
		if len(rows) < tsMaxRows {
			break
		}
	}
	return out, nil
}

// BasicsByDate 按交易日拉取全市场每日指标的一页（daily_basic；市值与股本换算为元 / 股）。
// 只发起一次调用：该接口每天只有几次额度，翻页由调用方按额度决定。
func (t *Tushare) BasicsByDate(ctx context.Context, date string, offset, limit int) ([]BasicRow, error) {
	if limit <= 0 || limit > 6000 {
		limit = 6000 // 接口单次返回上限
	}
	rows, err := t.call(ctx, "daily_basic", map[string]any{
		"trade_date": tsYmd8(date), "offset": offset, "limit": limit,
	}, "ts_code,trade_date,close,pe_ttm,pb,dv_ratio,dv_ttm,total_share,float_share,total_mv,circ_mv,turnover_rate")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rows))
	out := make([]BasicRow, 0, len(rows))
	for _, r := range rows {
		code := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(tsStr(r["ts_code"]), ".SH"), ".SZ"), ".BJ")
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, BasicRow{
			Code:         code,
			Close:        tsF(r["close"]),
			PETtm:        tsF(r["pe_ttm"]),
			PB:           tsF(r["pb"]),
			DVRatio:      tsF(r["dv_ratio"]),
			DVTtm:        tsF(r["dv_ttm"]),
			TotalShare:   tsF(r["total_share"]) * 10000, // 万股 → 股
			FloatShare:   tsF(r["float_share"]) * 10000, // 万股 → 股
			TotalMV:      tsF(r["total_mv"]) * 10000,    // 万元 → 元
			CircMV:       tsF(r["circ_mv"]) * 10000,     // 万元 → 元
			TurnoverRate: tsF(r["turnover_rate"]),
		})
	}
	return out, nil
}

// TradeCalendar 交易所开休市安排（trade_cal，上交所口径，全市场通用），按日期升序。
// 包含未来日期：交易所年底公布下一年的休市安排后，就能一直延伸到明年年底。
func (t *Tushare) TradeCalendar(ctx context.Context, beg, end string) ([]CalendarDay, error) {
	rows, err := t.call(ctx, "trade_cal", map[string]any{
		"exchange": "SSE", "start_date": tsYmd8(beg), "end_date": tsYmd8(end),
	}, "cal_date,is_open")
	if err != nil {
		return nil, err
	}
	out := make([]CalendarDay, 0, len(rows))
	for _, r := range rows {
		d := tsStr(r["cal_date"])
		if len(d) != 8 {
			continue
		}
		out = append(out, CalendarDay{Date: d[:4] + "-" + d[4:6] + "-" + d[6:8], Open: tsF(r["is_open"]) == 1})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

// AdjFactors 直接获取复权因子（后复权口径，与本项目 adj_factor 定义一致）。
func (t *Tushare) AdjFactors(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	params := map[string]any{"ts_code": tsCode(market, code)}
	if beg != "" {
		params["start_date"] = tsYmd8(beg)
	}
	if end != "" {
		params["end_date"] = tsYmd8(end)
	}
	rows, err := t.call(ctx, "adj_factor", params, "trade_date,adj_factor")
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(rows))
	for _, r := range rows {
		d := tsYmdDash(tsStr(r["trade_date"]))
		if d != "" {
			m[d] = tsF(r["adj_factor"])
		}
	}
	return m, nil
}

// AdjFactorsByDate 按交易日一次拉取全市场当日复权因子（自动 offset 分页）。
// 免费档 adj_factor 限 1 次/分钟，但单次可返回全市场当日值——
// 这是该接口在免费档下唯一可行的批量用法（日常增量每天 1~2 次调用即完成）。
func (t *Tushare) AdjFactorsByDate(ctx context.Context, date string) (map[string]float64, error) {
	out := map[string]float64{}
	for offset := 0; ; offset += tsMaxRows {
		rows, err := t.call(ctx, "adj_factor", map[string]any{
			"trade_date": ymd8Dash(date), "offset": offset, "limit": tsMaxRows,
		}, "ts_code,adj_factor")
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			code := strings.TrimSuffix(tsStr(r["ts_code"]), ".SH")
			code = strings.TrimSuffix(code, ".SZ")
			code = strings.TrimSuffix(code, ".BJ")
			out[code] = tsF(r["adj_factor"])
		}
		if len(rows) < tsMaxRows {
			break
		}
	}
	return out, nil
}

func ymd8Dash(date string) string { return tsYmd8(date) }

// StockHfqCloses 用 adj_factor 推导后复权收盘（满足 hfq 能力接口）。
func (t *Tushare) StockHfqCloses(ctx context.Context, market int, code, beg, end string) (map[string]float64, error) {
	klines, err := t.StockKlines(ctx, market, code, beg, end)
	if err != nil {
		return nil, err
	}
	factors, err := t.AdjFactors(ctx, market, code, beg, end)
	if err != nil {
		return nil, err
	}
	m := make(map[string]float64, len(klines))
	for _, k := range klines {
		if f, ok := factors[k.Date]; ok {
			m[k.Date] = k.Close * f
		}
	}
	return m, nil
}

// IndexKlines 指数日线（index_daily）。
func (t *Tushare) IndexKlines(ctx context.Context, indexCode, beg, end string) ([]KlineRow, error) {
	params := map[string]any{"ts_code": tsIndexCode(indexCode)}
	if beg != "" {
		params["start_date"] = tsYmd8(beg)
	}
	if end != "" {
		params["end_date"] = tsYmd8(end)
	}
	rows, err := t.call(ctx, "index_daily", params, "trade_date,open,high,low,close,vol,amount")
	if err != nil {
		return nil, err
	}
	out := make([]KlineRow, 0, len(rows))
	for _, r := range rows {
		d := tsYmdDash(tsStr(r["trade_date"]))
		if d == "" {
			continue
		}
		out = append(out, KlineRow{
			Date:   d,
			Open:   tsF(r["open"]),
			High:   tsF(r["high"]),
			Low:    tsF(r["low"]),
			Close:  tsF(r["close"]),
			Volume: int64(tsF(r["vol"]) * 100),
			Amount: tsF(r["amount"]) * 1000,
		})
	}
	sortKlinesByDate(out)
	return out, nil
}

// Financials 财务指标（fina_indicator；积分门槛可能高于免费额度，失败由调用方回退）。
func (t *Tushare) Financials(ctx context.Context, code string, limit int) ([]FinRow, error) {
	rows, err := t.call(ctx, "fina_indicator", map[string]any{
		"ts_code": tsCode(0, code), "limit": limit,
	}, "ts_code,ann_date,end_date,eps,bps,roe,or_yoy,netprofit_yoy,grossprofit_margin")
	if err != nil {
		return nil, err
	}
	out := make([]FinRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, FinRow{
			ReportPeriod: tsYmdDash(tsStr(r["end_date"])),
			AnnounceDate: tsYmdDash(tsStr(r["ann_date"])),
			EPS:          tsF(r["eps"]),
			BPS:          tsF(r["bps"]),
			ROE:          tsF(r["roe"]),
			RevenueYoY:   tsF(r["or_yoy"]),
			ProfitYoY:    tsF(r["netprofit_yoy"]),
			GrossMargin:  tsF(r["grossprofit_margin"]),
		})
	}
	return out, nil
}

func sortKlinesByDate(rows []KlineRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && rows[j].Date < rows[j-1].Date; j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}
