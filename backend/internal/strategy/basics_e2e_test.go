package strategy

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"os"
	"sort"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

// 依赖每日指标的策略端到端（连库；合成截面写在事务里，结束回滚，不留数据）：
// 走真实路径——从 stock_basics 读"决策日当时可知"的截面 → 选股 → 落库推荐；回测逐决策日取截面——
// 与这里另写的选股逻辑对照。行情、财务、股票池都是开发库里的真实数据，只有股息率 / 市值是合成的
// （真实的每日指标受 Tushare 限频，一天只有几次调用额度）。未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestBasicsStrategiesEndToEnd(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	tx := s.DB
	ctx := context.Background()

	const dataDate, snapDate = "2026-12-04", "2026-11-27" // 最新交易日；上周五的决策日（11-30 开盘执行）
	s.Now = func() time.Time { return time.Date(2026, 12, 4, 18, 0, 0, 0, shanghai) }
	var latest string
	tx.Model(&database.DailyBar{}).Select("COALESCE(MAX(trade_date), '')").Scan(&latest)
	if latest != dataDate {
		t.Skipf("本测试按行情截至 %s 的开发库写的，当前库里最新交易日是 %s", dataDate, latest)
	}
	var codes []string
	tx.Model(&database.DailyBar{}).Where("trade_date = ?", dataDate).Order("stock_code").Pluck("stock_code", &codes)
	if len(codes) < 1000 {
		t.Skip("行情不足")
	}

	// 真实的每日指标已经在逐日入库（Tushare 滴灌）：区间内若有真实截面，先在事务里清掉（结束会回滚），
	// 否则合成截面与真实截面撞主键；月度策略在 11-30 决策时也会用到真实截面而不是合成的 11-27 这一期
	// （2026-11-30 的截面被滴灌进来之后，高股息、红利低波的参照就对不上了）。区间之外的截面不影响本测试，留着。
	for _, m := range []any{&database.StockBasic{}, &database.StockBasicDay{}} {
		if err := tx.Where("trade_date <= ?", dataDate).Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}

	// ---- 合成两期截面：市值与股息率都由代码散列出来（两期取值不同，用来确认决策日用的是哪一期） ----
	circ := map[string]map[string]float64{} // 日期 → 代码 → 流通市值（元）
	dv := map[string]map[string]float64{}   // 日期 → 代码 → 股息率 TTM（%）
	rows := make([]database.StockBasic, 0, 2*len(codes))
	for di, date := range []string{snapDate, dataDate} {
		circ[date], dv[date] = map[string]float64{}, map[string]float64{}
		for _, c := range codes {
			h := fnv.New64a()
			h.Write([]byte(c))
			u := (h.Sum64() + uint64(di)*7919) % 1_000_000_000
			circ[date][c] = 2e8 + float64(u)*2000                    // 2 亿 ~ 2000 亿
			dv[date][c] = 0.5 + float64(u%99_999_973)/99_999_973*7.9 // 0.5% ~ 8.4%
			rows = append(rows, database.StockBasic{StockCode: c, TradeDate: date, Close: 10, PETtm: 15, PB: 1.5,
				DVRatio: dv[date][c], DVTtm: dv[date][c], TotalShare: 1e9, FloatShare: 8e8,
				TotalMV: circ[date][c] * 1.25, CircMV: circ[date][c], TurnoverRate: 1})
		}
		tx.Create(&database.StockBasicDay{TradeDate: date, Rows: len(codes), Complete: true, FetchedAt: time.Now()})
	}
	if err := tx.CreateInBatches(rows, 2000).Error; err != nil {
		t.Fatal(err)
	}
	byCode := func(m map[string]float64) func(string) float64 { return func(c string) float64 { return m[c] } }

	// ctxAt 决策日的"原料"：股票池与各股的原始指标，取引擎的上下文（与回测引擎同口径）；选股逻辑在下面另写。
	ctxAt := func(date string) (pool []string, rawOf func(string) RawFactors) {
		series, reports, err := s.loadSeriesRange(ctx, dateMinusDays(date, 400), date)
		if err != nil {
			t.Fatal(err)
		}
		sc := s.newScoreCtx(series, reports, date, nil, nil)
		return sc.pool, sc.rawOf
	}

	// ---- 推荐路径：小市值（周度）。今天不是月末，月度策略应当拒绝生成 ----
	var st database.Strategy
	if err := tx.Where("code = ?", "small_cap").First(&st).Error; err != nil {
		t.Fatal(err)
	}
	tx.Where("strategy_id = ? AND week = ?", st.ID, weekOf(dataDate)).Delete(&database.Recommendation{})
	res, err := s.RunStrategyInternal(ctx, "small_cap")
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "" || res.Recommended != 10 || res.Week != weekOf(dataDate) {
		t.Fatalf("小市值推荐: %+v", res)
	}
	if res.Note != "" {
		t.Fatalf("决策日当天就有截面，不应提示用了旧截面: %q", res.Note)
	}
	poolNow, _ := ctxAt(dataDate)
	// 市值从小到大。股票池是引擎的（文档约定的公共过滤），选股逻辑在这里另写
	want := firstN(sortAsc(poolNow, byCode(circ[dataDate])), 10)
	var got []database.Recommendation
	tx.Where("strategy_id = ? AND week = ?", st.ID, weekOf(dataDate)).Order("score DESC").Find(&got)
	if !eq(recCodes(got), want) {
		t.Fatalf("小市值推荐与参照不一致:\n 得到 %v\n 期望 %v", recCodes(got), want)
	}
	var f map[string]float64
	json.Unmarshal(got[0].Factors, &f)
	if f["rank"] != 1 || math.Abs(f["circ_mv"]-circ[dataDate][got[0].StockCode]/1e8) > 1e-4 {
		t.Fatalf("第一名应记 rank=1 与原始市值（亿元）: %+v %v", got[0], f)
	}
	for _, code := range []string{"div_lowvol", "high_div"} {
		r, err := s.RunStrategyInternal(ctx, code)
		if err != nil || r == nil || r.Skipped == "" || r.Recommended != 0 {
			t.Fatalf("%s 是月度策略，非月末不应生成: %+v %v", code, r, err)
		}
	}

	// ---- 回测路径：区间里只有 11-27 有截面，此前空仓；在决策日的下一个交易日开盘等权买入，持有到 12-04 ----
	// 周度策略的决策日是 11-27（周五）；月度策略的决策日是 11-30（11 月最后一个交易日），用的是"不晚于决策日的
	// 最近一期"截面，也就是 11-27 这一期。股票池与波动率、财务取各自决策日的；股息率 / 市值取 11-27 的截面。
	hasRow := func(c string) bool { // 只有 12-04 有行情的股票才有合成截面；参照必须按同一范围选
		_, ok := circ[dataDate][c]
		return ok
	}
	const monthEnd = "2026-11-30"
	type pickCtx struct {
		pool  []string
		rawOf func(string) RawFactors
	}
	at := func(date string) pickCtx { // 决策日的股票池与原始指标
		pool, rawOf := ctxAt(date)
		return pickCtx{pool: keep(pool, hasRow), rawOf: rawOf}
	}
	weekly, monthly := at(snapDate), at(monthEnd)
	cases := []struct {
		code string
		pickCtx
		decision string   // 决策日
		pick     []string // 决策日的选股（另写的逻辑）
	}{
		{"small_cap", weekly, snapDate, firstN(sortAsc(weekly.pool, byCode(circ[snapDate])), 10)},
		// 高增长：净利同比 > 30 且营收同比 > 0，按流通市值从大到小
		{"high_growth", weekly, snapDate, firstN(sortDesc(keep(weekly.pool, func(c string) bool {
			x := weekly.rawOf(c)
			return x.Prof > 30 && x.Rev > 0
		}), byCode(circ[snapDate])), 10)},
		{"high_div", monthly, monthEnd, firstN(sortDesc(monthly.pool, byCode(dv[snapDate])), 10)},
		// 红利低波：股息率前 50 里 60 日波动最低的 10 只
		{"div_lowvol", monthly, monthEnd, firstN(sortAsc(firstN(sortDesc(monthly.pool, byCode(dv[snapDate])), 50),
			func(c string) float64 { return monthly.rawOf(c).Vol }), 10)},
	}
	for _, c := range cases {
		res, err := s.RunBacktestNow(context.Background(), BacktestParams{StrategyCode: c.code, StartDate: "2026-10-22", EndDate: dataDate})
		if err != nil {
			t.Fatalf("%s: %v", c.code, err)
		}
		if !res.OK {
			t.Fatalf("%s 回测失败: %s", c.code, res.Message)
		}
		if res.Message == "" {
			t.Fatalf("%s：区间前面几个决策日没有截面，应当带说明", c.code)
		}
		want, blocked := onePeriodReturn(tx, c.pick, c.decision, dataDate, s.Cfg.FeeBps/10000)
		if res.BlockedBuys != blocked || res.DeferredSells != 0 {
			t.Errorf("%s：参照里有 %d 只执行日开盘涨停买不进，产品回测记的是买不进 %d 笔、延迟卖出 %d 笔", c.code, blocked, res.BlockedBuys, res.DeferredSells)
		}
		if math.Abs(res.TotalReturn-want) > 0.01 { // 百分点
			t.Errorf("%s：产品回测 %.4f%%，参照 %.4f%%（差 %.4f 个百分点）", c.code, res.TotalReturn, want, res.TotalReturn-want)
		} else {
			t.Logf("%s：产品回测 %.4f%%，参照 %.4f%%（买不进 %d 笔）", c.code, res.TotalReturn, want, blocked)
		}
	}

	// ---- 没有任何截面：推荐与回测都要明确报错，而不是换一种口径硬选 ----
	tx.Where("1 = 1").Delete(&database.StockBasic{})
	tx.Where("strategy_id = ?", st.ID).Delete(&database.Recommendation{}) // 否则"本周推荐已存在"会先返回
	if _, err := s.RunStrategyInternal(ctx, "small_cap"); err == nil || err.Error() != basicsMissing {
		t.Fatalf("没有截面时推荐应报「缺少每日指标」: %v", err)
	}
	res2, err := s.RunBacktestNow(ctx, BacktestParams{StrategyCode: "small_cap", StartDate: "2026-10-22", EndDate: dataDate})
	if err != nil || res2.OK || res2.Message != basicsMissing {
		t.Fatalf("没有截面时回测应失败并说明原因: %+v %v", res2, err)
	}
}

// openTestTx 连库并开一个事务，测试结束回滚（不留数据）；未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func openTestTx(t *testing.T) (*Server, func()) {
	t.Helper()
	dsn := os.Getenv("STOCKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("设置 STOCKER_TEST_DATABASE_URL（PostgreSQL 连接串）才运行")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	// 空库（CI、新装的机器）上先建表：不依赖别的包的测试先跑过；已有表的库上是幂等的
	if err := database.Migrate(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), db); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	return &Server{DB: tx, Cfg: config.LoadStrategy(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		func() { tx.Rollback() }
}

// sortAsc / sortDesc 按指标升序 / 降序，同值按代码升序（与引擎的并列规则一致），NaN 排在最后。
func sortAsc(codes []string, metric func(string) float64) []string {
	return sorted(codes, metric, false)
}

func sortDesc(codes []string, metric func(string) float64) []string {
	return sorted(codes, metric, true)
}

func sorted(codes []string, metric func(string) float64, desc bool) []string {
	out := append([]string(nil), codes...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := metric(out[i]), metric(out[j])
		switch {
		case math.IsNaN(a) || math.IsNaN(b):
			return !math.IsNaN(a)
		case a == b:
			return out[i] < out[j]
		case desc:
			return a > b
		}
		return a < b
	})
	return out
}

func firstN(codes []string, n int) []string {
	if len(codes) > n {
		return codes[:n]
	}
	return codes
}

func keep(codes []string, ok func(string) bool) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if ok(c) {
			out = append(out, c)
		}
	}
	return out
}

func recCodes(recs []database.Recommendation) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.StockCode
	}
	return out
}

// onePeriodReturn 决策日的 picks 在下一交易日开盘等权买入、持有到 end 的组合收益（%），单边费率 fee。
// 价格按前复权：原始价 × 当日复权因子 ÷ end 当天的因子；引擎的买入是 每只 = 资金 × (1 − 费率) ÷ 开盘价。
//
// 可成交性与引擎的规则一致、但判断另写（纯 SQL + 交易所规则，不复权价）：执行日没有 K 线的停牌买不进；
// 开盘价到了涨停价的买不进（主板 10%、创业板 / 科创板 20%，昨收取 pre_close）。买不进的那份资金空置，
// 不摊给买得到的股票。第二个返回值是开盘涨停买不进的只数。
func onePeriodReturn(tx *gorm.DB, picks []string, decision, end string, fee float64) (float64, int) {
	var exec string
	tx.Model(&database.TradeCalendar{}).Where("is_open = true AND date > ?", decision).
		Order("date").Limit(1).Pluck("date", &exec)
	type bar struct {
		StockCode string
		TradeDate string
		Open      float64
		Close     float64
		AdjFactor float64
		PreClose  float64
	}
	var bars []bar
	tx.Raw(`SELECT stock_code, trade_date, open, close, adj_factor, pre_close FROM daily_bars
		WHERE stock_code IN ? AND trade_date IN (?, ?)`, picks, exec, end).Scan(&bars)
	atExec, atEnd := map[string]bar{}, map[string]bar{}
	for _, b := range bars {
		if b.TradeDate == exec {
			atExec[b.StockCode] = b
		} else {
			atEnd[b.StockCode] = b
		}
	}
	// 昨收缺失时取前一根 K 线的收盘（引擎同样兜底）
	var prev []bar
	tx.Raw(`SELECT stock_code, trade_date, close, pre_close FROM daily_bars d
		WHERE stock_code IN ? AND trade_date < ?
			AND trade_date = (SELECT max(trade_date) FROM daily_bars x WHERE x.stock_code = d.stock_code AND x.trade_date < ?)`, picks, exec, exec).Scan(&prev)
	prevClose := map[string]float64{}
	for _, b := range prev {
		prevClose[b.StockCode] = b.Close
	}
	sum, bought, blocked := 0.0, 0, 0
	for _, c := range picks {
		x, y := atExec[c], atEnd[c]
		if x.Open <= 0 || x.AdjFactor <= 0 || y.AdjFactor <= 0 {
			continue // 执行日停牌买不进
		}
		pre := x.PreClose
		if pre <= 0 {
			pre = prevClose[c]
		}
		if pre > 0 && x.Open >= limitPrice(pre, limitPctOf(c, false), true)-0.005 {
			blocked++ // 开盘涨停买不进
			continue
		}
		sum += y.Close / (x.Open * x.AdjFactor / y.AdjFactor)
		bought++
	}
	// 买到的每只占 1/N（N = 名单只数），买不进的那份资金空置
	return ((1-fee)*sum/float64(len(picks)) + float64(len(picks)-bought)/float64(len(picks)) - 1) * 100, blocked
}
