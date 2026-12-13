package sync

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gorm.io/gorm/clause"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/etfs"
)

// EtfBars 单独刷新 ETF 标的池日线（带 sync_runs 记录；日常随「指数与日历」同步一并执行）。
func (r *Runner) EtfBars() Task {
	return r.task(taskKey{kind: "etf_bars"}, func(ctx context.Context) (any, error) {
		n, err := r.syncEtfBars(ctx)
		return map[string]any{"rows": n, "etfs": len(etfs.List)}, err
	})
}

// syncEtfBars 刷新 ETF 标的池日线，并入「指数与日历」同步（同一 K 线接口，标的池见 pkg/etfs）。
// 每只从已入库的最后一根重拉：未收盘时抓到的当日行会在下次同步被覆盖为最终值。
func (r *Runner) syncEtfBars(ctx context.Context) (int, error) {
	total := 0
	for i, e := range etfs.List {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		var last string
		if err := r.DB.WithContext(ctx).Model(&database.EtfBar{}).
			Where("etf_code = ?", e.Code).
			Select("COALESCE(MAX(trade_date), '')").Scan(&last).Error; err != nil {
			return total, err
		}
		beg := r.backfillBeg()
		if last != "" {
			beg = last
		}
		market := etfs.Market(e.Code)
		rows, err := r.Src.EtfKlines(ctx, market, e.Code, beg, "")
		if err != nil {
			return total, fmt.Errorf("etf %s: %w", e.Code, err)
		}
		if len(rows) > 0 {
			bars := make([]database.EtfBar, 0, len(rows))
			for _, k := range rows {
				bars = append(bars, database.EtfBar{
					EtfCode: e.Code, TradeDate: k.Date,
					Open: k.Open, High: k.High, Low: k.Low, Close: k.Close,
					Volume: k.Volume, Amount: k.Amount,
				})
			}
			// 新入库的行复权因子先记 0（未知），下面统一回填；已有的行不覆盖它的因子
			if err := r.DB.WithContext(ctx).Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "etf_code"}, {Name: "trade_date"}},
				DoUpdates: clause.AssignmentColumns([]string{"open", "high", "low", "close", "volume", "amount"}),
			}).CreateInBatches(bars, 1000).Error; err != nil {
				return total, err
			}
			total += len(bars)
		}
		if err := r.syncEtfFactors(ctx, market, e.Code); err != nil {
			return total, fmt.Errorf("etf %s 复权因子: %w", e.Code, err)
		}
		r.progress(ctx, i+1, len(etfs.List), "只 ETF")
	}
	return total, nil
}

const (
	etfSplitMin = 0.30  // 前复权收益与不复权收益之比偏离超过它：拆分 / 折算 / 合并
	etfDivMin   = 0.003 // 每份分红低于它分不出来（两边价格各舍入到 0.001，差值的噪声最多 ±0.002）
)

// syncEtfFactors 回填一只 ETF 的复权因子，使"原始价 × 当日因子 ÷ 最新因子"成为连续的前复权价。
//
// 为什么要它：ETF 份额拆分在不复权价上就是"腰斩"（2026 年通信 ETF 拆了两次、半导体 ETF 拆了一次），
// 分红、份额折算也会留下缺口；不换算的话回测会把这些记成真实亏损（行业轮动曾被算成近一年 −60%）。
//
// 因子不直接取"复权价 ÷ 原始价"：腾讯（东财同理）给 ETF 的复权价是加性口径——前复权 = 原始价 − 之后的累计
// 每份分红，后复权 = 原始价 × 拆分因子 + 之前的累计分红——两者之比随价格水平漂移，逐日当因子会造出
// ±1% 的假涨跌（酒ETF 2024 年 9 月底的后复权甚至把连续涨停记成每天 6%）。但公司行为的信息在里面是完整的，
// 所以由 etfAdjFactors 还原出每一次拆分与分红，再按交易所口径（昨收 ÷（昨收 − 每份分红））构造乘法因子。
//
// 日常只处理库里最后一个已知因子之后的新行（见下）；窗口里出现超过涨跌停幅度的跳变（拆分 / 折算）则整段重算。
// 前复权价除拆分外不会随时间变化，所以不必每次重取历史。
func (r *Runner) syncEtfFactors(ctx context.Context, market int, code string) error {
	var lastKnown struct {
		Date   string
		Factor float64
	}
	if err := r.DB.WithContext(ctx).Model(&database.EtfBar{}).
		Select("trade_date AS date, adj_factor AS factor").Where("etf_code = ? AND adj_factor > 0", code).
		Order("trade_date DESC").Limit(1).Scan(&lastKnown).Error; err != nil {
		return err
	}
	if lastKnown.Date == "" {
		return r.etfFactorsFull(ctx, market, code) // 还没有任何因子：从头算
	}
	// 已有因子之前还有未知的行（比如上次取不到前复权价，后面的却补上了）：中间缺一段，整段重算
	var gaps int64
	if err := r.DB.WithContext(ctx).Model(&database.EtfBar{}).
		Where("etf_code = ? AND adj_factor <= 0 AND trade_date < ?", code, lastKnown.Date).
		Count(&gaps).Error; err != nil {
		return err
	}
	if gaps > 0 {
		return r.etfFactorsFull(ctx, market, code)
	}

	var bars []database.EtfBar
	if err := r.DB.WithContext(ctx).Where("etf_code = ? AND trade_date >= ?", code, lastKnown.Date).
		Order("trade_date ASC").Find(&bars).Error; err != nil || len(bars) == 0 {
		return err
	}
	qfq, err := r.Src.EtfAdjCloses(ctx, market, code, lastKnown.Date, "")
	if err != nil {
		return err
	}
	prevQ, ok := qfq[bars[0].TradeDate]
	if !ok || prevQ <= 0 {
		return r.etfFactorsFull(ctx, market, code) // 锚点这天取不到前复权价，接不上
	}
	// 最新一段里前复权价 = 原始价 − 此后每份分红，所以相邻两天"（原始价 − 前复权价）"的减少额就是当天派的现金。
	// 从锚点起逐日往后推；哪天取不到前复权价，链就断在那里，之后的保持未知、下次再试
	dates := make([]string, 0, len(bars))
	factors := make([]float64, 0, len(bars))
	prevRaw, prevF := bars[0].Close, bars[0].AdjFactor
	for _, b := range bars[1:] {
		q, ok := qfq[b.TradeDate]
		if !ok || q <= 0 || b.Close <= 0 {
			break
		}
		if math.Abs(b.Close/prevRaw-1) > etfs.PriceLimit(code) {
			return r.etfFactorsFull(ctx, market, code) // 拆分 / 折算：所有历史因子的基准都变了
		}
		f := prevF * etfDivMult(prevRaw, (prevRaw-prevQ)-(b.Close-q), etfDivMin)
		dates = append(dates, b.TradeDate)
		factors = append(factors, f)
		prevRaw, prevQ, prevF = b.Close, q, f
	}
	return r.writeEtfFactors(ctx, code, dates, factors)
}

// etfFactorsFull 取整段历史，还原全部公司行为后重写这只 ETF 的因子。
func (r *Runner) etfFactorsFull(ctx context.Context, market int, code string) error {
	var bars []database.EtfBar
	if err := r.DB.WithContext(ctx).Where("etf_code = ?", code).
		Order("trade_date ASC").Find(&bars).Error; err != nil || len(bars) == 0 {
		return err
	}
	qfq, err := r.Src.EtfAdjCloses(ctx, market, code, bars[0].TradeDate, "")
	if err != nil {
		return err
	}
	raw, adj := make([]float64, len(bars)), make([]float64, len(bars))
	for i, b := range bars {
		q, ok := qfq[b.TradeDate]
		if !ok || q <= 0 || b.Close <= 0 {
			return fmt.Errorf("%s 缺少 %s 的前复权价", code, b.TradeDate)
		}
		raw[i], adj[i] = b.Close, q
	}
	factors, err := etfAdjFactors(raw, adj, etfs.PriceLimit(code))
	if err != nil {
		return fmt.Errorf("%s: %w", code, err)
	}
	dates := make([]string, len(bars))
	for i := range bars {
		dates[i] = bars[i].TradeDate
	}
	return r.writeEtfFactors(ctx, code, dates, factors)
}

// writeEtfFactors 批量回写因子。日期与因子各拼成一个逗号分隔的字符串在 SQL 里拆开对齐——
// gorm 会把切片参数展开成 (?,?,…) 列表，不能直接传数组。
func (r *Runner) writeEtfFactors(ctx context.Context, code string, dates []string, factors []float64) error {
	if len(dates) == 0 {
		return nil
	}
	ds := make([]string, len(dates))
	fs := make([]string, len(factors))
	for i := range dates {
		ds[i] = dates[i]
		fs[i] = strconv.FormatFloat(factors[i], 'g', 12, 64)
	}
	return r.DB.WithContext(ctx).Exec(`UPDATE etf_bars e SET adj_factor = v.f::float8
		FROM unnest(string_to_array(?, ','), string_to_array(?, ',')) AS v(d, f)
		WHERE e.etf_code = ? AND e.trade_date = v.d`, strings.Join(ds, ","), strings.Join(fs, ","), code).Error
}

// etfDivMult 分红乘数：昨收 ÷（昨收 − 每份分红）；没有分红（或小到分不出来）返回 1。
// minD 是能分辨出来的最小分红额：两边价格各舍入到 0.001，差值的噪声最多 ±0.002，再乘上前复权价的缩放倍数
// （一份分红在前复权价里被拆分因子除过，认的时候要乘回去，舍入误差也跟着放大）。
func etfDivMult(prevClose, d, minD float64) float64 {
	if d > minD && d < prevClose*etfSplitMin {
		return prevClose / (prevClose - d)
	}
	return 1
}

// etfSeg 两次公司行为之间的一段：前复权价 = 原始价 × scale − 此后每份现金分红，段内 scale 与分红额都不变。
// 最后一段（之后没再拆分过）scale 精确为 1；更早的段由 etfSegScale 往前推。
type etfSeg struct {
	begin, end int // [begin, end)
	scale      float64
	res        []float64 // 各日"原始价 − 前权价 ÷ scale"：此后还要派的每份现金分红（当段价格口径）
}

// etfAdjFactors 由不复权收盘 raw 与前复权收盘 qfq（同一天序、升序）推出每一天的复权因子，
// 使 raw × 因子 成为连续的总回报价格；limit 为这只 ETF 的涨跌停幅度（etfs.PriceLimit）。
//
// 数据源给 ETF 的前复权价是加性口径：前复权 = 原始价 × scale − 此后每份现金分红。两次公司行为之间 scale 与
// "此后分红"都不变，所以按公司行为把序列切成若干段，从最后一段往前逐段求解：
//
//  1. 分段：不复权价跳出涨跌停幅度，或前复权收益与不复权收益相差 etfSplitMin 以上，那天是一次拆分 / 折算。
//     涨跌停幅度按 ETF 的身份定，不能从数据里猜：中证500ETF 折算那天的 −12.7%，对创业板 ETF 只是个普通交易日。
//  2. 每段的 scale：最后一段精确为 1；更早的段用回归估计（前复权价对原始价的斜率），再向简单比值靠拢——
//     纯派现（斜率不变）记 1，拆分记整数比。估不准的短段退回到"前复权收益 ÷ 不复权收益"。
//  3. 每段的残差"原始价 − 前复权价 ÷ scale"是此后还要派的每份现金分红：段内相邻两天的减少额是一次分红；
//     段与段的交界处，减少额（按拆分比换回交界前的份额口径）是当天的派现。
//
// 乘数按交易所口径：拆分为拆分比，分红为昨收 ÷（昨收 − 每份分红）。两次事件之间因子是常数，
// 价格的舍入噪声不会渗进收益里。
func etfAdjFactors(raw, qfq []float64, limit float64) ([]float64, error) {
	n := len(raw)
	if len(qfq) != n {
		return nil, fmt.Errorf("不复权 %d 天、前复权 %d 天，对不上", n, len(qfq))
	}
	for i := range raw {
		if raw[i] <= 0 || qfq[i] <= 0 {
			return nil, fmt.Errorf("第 %d 天的价格无效（不复权 %v，前复权 %v）", i+1, raw[i], qfq[i])
		}
	}
	f := make([]float64, n)
	if n == 0 {
		return f, nil
	}
	f[0] = 1
	if n == 1 {
		return f, nil
	}
	// 1. 分段
	boundary := make([]bool, n) // 当天是一次拆分 / 折算（段的起点）
	for t := 1; t < n; t++ {
		r := raw[t] / raw[t-1]
		if k := (qfq[t] / qfq[t-1]) / r; math.Abs(r-1) > limit || k-1 > etfSplitMin || 1-k > etfSplitMin {
			boundary[t] = true
		}
	}
	segs := make([]etfSeg, 0, 8)
	for begin, t := 0, 1; ; t++ {
		if t == n || boundary[t] {
			segs = append(segs, etfSeg{begin: begin, end: t})
			if t == n {
				break
			}
			begin = t
		}
	}
	// 2. 各段的 scale 与残差（从最后一段往前）
	segs[len(segs)-1].scale = 1
	for i := len(segs) - 1; i >= 0; i-- {
		seg := &segs[i]
		seg.res = make([]float64, seg.end-seg.begin)
		for t := seg.begin; t < seg.end; t++ {
			seg.res[t-seg.begin] = raw[t] - qfq[t]/seg.scale
		}
		if i > 0 {
			segs[i-1].scale = etfSegScale(raw, qfq, segs[i-1], seg.scale)
		}
	}
	// 3. 往后累计乘数
	factor, idx := 1.0, 0 // idx：当天所在的段
	for t := 1; t < n; t++ {
		if boundary[t] {
			prev, cur := &segs[idx], &segs[idx+1]
			idx++
			ratio := cur.scale / prev.scale // 拆分比：交界前的 1 份相当于交界后的 ratio 份
			cash := prev.res[len(prev.res)-1] - ratio*cur.res[0]
			factor *= ratio * etfDivMult(raw[t-1], cash, etfDivMin/prev.scale)
		} else {
			cur := &segs[idx]
			i := t - cur.begin
			factor *= etfDivMult(raw[t-1], cur.res[i-1]-cur.res[i], etfDivMin/cur.scale)
		}
		f[t] = factor
	}
	return f, nil
}

// etfSegScale 估计一段的 scale：前复权价对原始价的斜率。nextScale 是它右边那一段的 scale。
//
// 先检验是不是纯派现（两段斜率相同）。不是的话有两个估计：整段最小二乘的斜率（点越多、价格跨度越大越准），
// 和交界那天的"前复权收益 ÷ 不复权收益"（只用一天，误差约 0.5%）。段太短或价格几乎没变时回归不可靠，
// 以交界那天的比值为准。
// 再把"右边 ÷ 本段"这个拆分比向简单比值靠拢：离 1（纯派现，两段斜率相同）或整数比不到 1.5% 就用它，
// 免得把回归误差当成一次拆分；折算这类不是整数的比只能用估计值。
func etfSegScale(raw, qfq []float64, seg etfSeg, nextScale float64) float64 {
	// 纯派现：两段斜率相同。把本段的前复权价按右边一段的 scale 还原，"原始价 − 前复权价"应当是一段常数
	// （酒ETF 上市当年的那次就是每份派 0.35 元现金，不是份额拆分）
	if n := seg.end - seg.begin; n >= 2 && nextScale > 0 {
		lo, hi, pLo, pHi := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
		for t := seg.begin; t < seg.end; t++ {
			r := raw[t] - qfq[t]/nextScale
			lo, hi, pLo, pHi = math.Min(lo, r), math.Max(hi, r), math.Min(pLo, raw[t]), math.Max(pHi, raw[t])
		}
		// 斜率差四分之一以上时残差会随价格明显起伏；价格跨度太小的段分辨不出来，不能下结论
		if (pHi-pLo)*0.25 > 0.004/nextScale && hi-lo <= 0.004/nextScale {
			return nextScale
		}
	}
	slope, rel := diffSlope(raw, qfq, seg)
	ratio := nextScale / slope // 拆分比 = 右边一段的斜率 ÷ 本段的斜率
	if !(rel < 0.003) || slope <= 0 {
		ratio = (qfq[seg.end] / qfq[seg.end-1]) / (raw[seg.end] / raw[seg.end-1])
	}
	if r := snapRatio(ratio); r > 0 {
		ratio = r
	}
	return nextScale / ratio
}

// diffSlope 用相邻两天的差分估计一段的斜率：Δ前复权 = 斜率 × Δ不复权。
// 不用普通的最小二乘回归——段内只要有分红（截距跳变），再叠上价格的涨跌，回归斜率就会被带偏
// （煤炭ETF 一次拆分前的那一段估出 0.517，真值是 0.5）。带分红的差分对是离群点，先粗估、剔除后重估。
// 同时返回斜率的相对标准误；差分对太少或价格几乎没变时为 +Inf。
func diffSlope(raw, qfq []float64, seg etfSeg) (slope, rel float64) {
	// 过原点的最小二乘：只用"Δ前复权 与 斜率 × Δ不复权 对得上"的差分对；tol 无穷大时不剔除
	fit := func(s, tol float64) (slope, se float64, m int) {
		var num, den, rss float64
		for t := seg.begin + 1; t < seg.end; t++ {
			dr, dq := raw[t]-raw[t-1], qfq[t]-qfq[t-1]
			if math.Abs(dq-s*dr) > tol {
				continue // 这两天之间有分红，或者数据异常
			}
			num, den, m = num+dr*dq, den+dr*dr, m+1
		}
		if den <= 1e-10 {
			return 0, 0, 0
		}
		slope = num / den
		for t := seg.begin + 1; t < seg.end; t++ {
			dr, dq := raw[t]-raw[t-1], qfq[t]-qfq[t-1]
			if math.Abs(dq-s*dr) <= tol {
				rss += (dq - slope*dr) * (dq - slope*dr)
			}
		}
		return slope, math.Sqrt(rss/float64(m)) / math.Sqrt(den), m
	}
	rough, _, m := fit(1, math.Inf(1))
	if m == 0 {
		return 0, math.Inf(1)
	}
	slope, se, m := fit(rough, 0.004)
	if m < 3 || slope <= 0 {
		return 0, math.Inf(1)
	}
	return slope, se / slope
}

// snapRatio 把估计出来的拆分比向简单比值靠拢：1（纯派现）或 2~12 的整数倍；离得远返回 0。
func snapRatio(r float64) float64 {
	for _, c := range []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 12} {
		if math.Abs(r/c-1) <= 0.015 {
			return c
		}
	}
	return 0
}
