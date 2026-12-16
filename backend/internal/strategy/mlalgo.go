// ML 策略：逻辑回归 / 梯度提升树。
// 训练样本：历史每周截面因子分位特征（14 维，行业中性），
// 标签：下一周相对沪深300 的超额收益是否为正（防前视：特征只用决策日可知数据）。
package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"stocker/backend/internal/strategy/ml"
	"stocker/backend/pkg/database"
)

// mlFeatureNames 18 维特征（顺序固定，模型与推理必须一致）。
var mlFeatureNames = []string{
	"ind_mom20", "ind_mom60", "ind_value", "ind_quality", "ind_growth", "ind_lowvol", "ind_reversal",
	"mkt_mom20", "mkt_mom60", "mkt_value", "mkt_quality", "mkt_growth", "mkt_lowvol", "mkt_reversal",
	"mkt_amount", "mkt_vol", "mkt_idio_vol", "mkt_turn_trend",
}

func mlFeatureRow(fields *FactorFields, code string) []float64 {
	const neutral = 0.5 // NaN → 中性分位
	get := func(m map[string]float64, k string) float64 {
		v, ok := m[k]
		if !ok || isNaN(v) {
			return neutral
		}
		return v
	}
	ind, mkt := fields.Ind[code], fields.Mkt[code]
	row := []float64{
		get(ind, "momentum_20"), get(ind, "momentum_60"), get(ind, "value"),
		get(ind, "quality"), get(ind, "growth"), get(ind, "low_vol"), get(ind, "reversal"),
		get(mkt, "momentum_20"), get(mkt, "momentum_60"), get(mkt, "value"),
		get(mkt, "quality"), get(mkt, "growth"), get(mkt, "low_vol"), get(mkt, "reversal"),
	}
	row = append(row, get(fields.MktAmount, code))
	// mkt_lowvol 为“低波动高分位”（反转），还原为正向波动分位
	row = append(row, 1-get(mkt, "low_vol"))
	row = append(row, get(fields.MktIdioVol, code))
	row = append(row, get(fields.MktTurnTrend, code))
	return row
}

func isNaN(f float64) bool { return f != f }

// sliceSeriesAt 把序列切片到 <= date（返回浅拷贝视图的独立结构，供截面计算）。
func sliceSeriesAt(ss *StockSeries, date string) *StockSeries {
	lo, hi := 0, len(ss.Dates)
	for lo < hi {
		mid := (lo + hi) / 2
		if ss.Dates[mid] <= date {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	n := lo
	if n == 0 {
		return nil
	}
	return &StockSeries{
		Stock:  ss.Stock,
		Dates:  ss.Dates[:n:n],
		Closes: ss.Closes[:n:n],
		Amount: ss.Amount[:n:n],
	}
}

// weekFeatures 单个决策日的截面样本（特征 + 可选标签 + 行业）。
type weekFeatures struct {
	Codes []string
	X     [][]float64
	Y     []float64 // 1=下周跑赢基准 0=跑输 -1=标签不可得（未来周/停牌/缺基准）
	Inds  []string  // 行业（TopN 行业限额用）
}

// buildWeekFeatures 逐决策日构造特征截面与标签（防前视：特征只用决策日可知数据，
// 标签用决策日→下一交易周的收益，二者严格时序分离）。
// 周频 ML 推荐与 walk-forward 回测共用。
func (s *Server) buildWeekFeatures(series map[string]*StockSeries, reports map[string][]Report,
	decisionDates, openDates []string, benchClose map[string]float64, fo FactorOptions) map[string]*weekFeatures {

	benchRets := benchRetsFromCloses(benchClose)
	openIdx := make(map[string]int, len(openDates))
	for i, d := range openDates {
		openIdx[d] = i
	}
	out := make(map[string]*weekFeatures, len(decisionDates))
	for _, d := range decisionDates {
		sliced := make(map[string]*StockSeries, len(series))
		for code, ss := range series {
			if sub := sliceSeriesAt(ss, d); sub != nil {
				sliced[code] = sub
			}
		}
		fields := s.computeFactorFields(sliced, reports, d, benchRets, fo)

		// 周基准收益（决策日 → +5 交易日）
		benchRet, hasBench := 0.0, false
		dNext := ""
		if di, ok := openIdx[d]; ok && di+5 < len(openDates) {
			dNext = openDates[di+5]
			baseB, bOK := benchClose[d]
			nextB, nOK := benchClose[dNext]
			if bOK && nOK && baseB > 0 {
				benchRet, hasBench = nextB/baseB-1, true
			}
		}

		// 样本顺序固定为代码升序。以前按 map 的遍历顺序追加，每次运行都不一样：逻辑回归的 mini-batch 是按下标打乱的，
		// 梯度提升树的行采样也按下标抽——同一区间、同一份数据，每次训练出的模型都不同，回测结果跟着变
		// （逻辑回归同一区间三次回测是 -1.2% / -8.8% / -10.5%）。
		codes := make([]string, 0, len(sliced))
		for code := range sliced {
			if _, ok := fields.Raw[code]; ok {
				codes = append(codes, code)
			}
		}
		sort.Strings(codes)

		wf := &weekFeatures{
			Codes: make([]string, 0, len(codes)),
			X:     make([][]float64, 0, len(codes)),
			Y:     make([]float64, 0, len(codes)),
			Inds:  make([]string, 0, len(codes)),
		}
		for _, code := range codes {
			ss := sliced[code]
			y := -1.0
			if hasBench {
				// 下周收盘在原始全序列上二分（切片只到决策日）
				full := series[code]
				lo, hi := 0, len(full.Dates)
				for lo < hi {
					mid := (lo + hi) / 2
					if full.Dates[mid] <= dNext {
						lo = mid + 1
					} else {
						hi = mid
					}
				}
				if lo > 0 && full.Dates[lo-1] == dNext {
					prevClose := ss.Closes[len(ss.Closes)-1]
					nextClose := full.Closes[lo-1]
					if prevClose > 0 {
						if nextClose/prevClose-1-benchRet > 0 {
							y = 1
						} else {
							y = 0
						}
					}
				}
			}
			wf.Codes = append(wf.Codes, code)
			wf.X = append(wf.X, mlFeatureRow(fields, code))
			wf.Y = append(wf.Y, y)
			wf.Inds = append(wf.Inds, ss.Stock.Industry)
		}
		out[d] = wf
	}
	return out
}

// mlTrainMeta 训练元数据（进 strategy_runs.detail，前端可见）。
type mlTrainMeta struct {
	Samples      int     `json:"samples"`
	TrainWeeks   int     `json:"train_weeks"`
	ValWeeks     int     `json:"val_weeks"`
	ValAUC       float64 `json:"val_auc"`
	ValLogloss   float64 `json:"val_logloss"`
	TrainLogloss float64 `json:"train_logloss"`
	ModelFile    string  `json:"model_file,omitempty"`
	PositiveRate float64 `json:"positive_rate"`
}

// mlHyperParams ML 超参（从 strategies.params 读取，键缺失或非法时回退默认值 = 既往写死值，行为兼容）。
type mlHyperParams struct {
	Epochs       int     // logreg
	LR           float64 // logreg / gbdt
	L2           float64 // logreg
	NTrees       int     // gbdt
	MaxDepth     int     // gbdt
	MinLeaf      int     // gbdt
	Subsample    float64 // gbdt
	Colsample    float64 // gbdt
	RetrainEvery int     // 周数：walk-forward 回测的模型重训间隔
}

func parseMLHyper(raw json.RawMessage) mlHyperParams {
	h := mlHyperParams{
		Epochs: 80, LR: 0.5, L2: 1e-4,
		NTrees: 300, MaxDepth: 5, MinLeaf: 40, Subsample: 0.8, Colsample: 0.8,
		RetrainEvery: 13,
	}
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return h
	}
	geti := func(k string) (int, bool) {
		if v, ok := m[k]; ok {
			if f, ok := v.(float64); ok {
				return int(f), true
			}
		}
		return 0, false
	}
	getf := func(k string) (float64, bool) {
		if v, ok := m[k]; ok {
			if f, ok := v.(float64); ok {
				return f, true
			}
		}
		return 0, false
	}
	if v, ok := geti("epochs"); ok && v > 0 {
		h.Epochs = v
	}
	if v, ok := getf("lr"); ok && v > 0 {
		h.LR = v
	}
	if v, ok := getf("l2"); ok && v >= 0 {
		h.L2 = v
	}
	if v, ok := geti("n_trees"); ok && v > 0 {
		h.NTrees = v
	}
	if v, ok := geti("max_depth"); ok && v > 0 {
		h.MaxDepth = v
	}
	if v, ok := geti("min_leaf"); ok && v > 0 {
		h.MinLeaf = v
	}
	if v, ok := getf("subsample"); ok && v > 0 && v <= 1 {
		h.Subsample = v
	}
	if v, ok := getf("colsample"); ok && v > 0 && v <= 1 {
		h.Colsample = v
	}
	if v, ok := geti("retrain_every"); ok && v > 0 {
		h.RetrainEvery = v
	}
	return h
}

// RunMLStrategy 训练并生成本周推荐（TopN + 行业限额与等权策略同规则）。algo: "logreg" | "gbdt"。
func (s *Server) RunMLStrategy(ctx context.Context, algo, week, dataDate string, rawParams json.RawMessage) ([]Candidate, *mlTrainMeta, error) {
	params := defaultMFParams(rawParams)
	hyper := parseMLHyper(rawParams)
	// 训练窗口随决策日固定，补算上周时也使用当时的 2.5 年截面和因子缓冲期。
	decision, err := time.ParseInLocation(time.DateOnly, dataDate, shanghai)
	if err != nil {
		return nil, nil, fmt.Errorf("选股日期无效: %w", err)
	}
	beg := decision.AddDate(-2, -6, 0).AddDate(0, 0, -400).Format(time.DateOnly)
	series, reports, err := s.loadSeriesRange(ctx, beg, dataDate)
	if err != nil {
		return nil, nil, fmt.Errorf("load series: %w", err)
	}

	// 交易日（窗口内）与周决策日
	var openDates []string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true AND date >= ? AND date <= ?", beg, dataDate).
		Order("date ASC").Pluck("date", &openDates).Error; err != nil {
		return nil, nil, err
	}
	decisionDates := lastOfDayWeek(openDates)

	// 沪深300 收盘（超额收益基准）
	bench := make(map[string]float64)
	var idxBars []database.IndexBar
	if err := s.DB.WithContext(ctx).
		Where("index_code = ? AND trade_date BETWEEN ? AND ?", adapterIndexCSI300, beg, dataDate).
		Find(&idxBars).Error; err != nil {
		return nil, nil, err
	}
	for _, b := range idxBars {
		bench[b.TradeDate] = b.Close
	}
	benchRets := benchRetsFromCloses(bench)

	// 逐周构造训练样本（历史决策日，特征与标签严格时序分离）
	featuresByDate := s.buildWeekFeatures(series, reports, decisionDates, openDates, bench, FactorOptions{Neutralize: params.Neutralize})
	var X [][]float64
	var Y []float64
	var weeks []string

	for _, d := range decisionDates {
		if d >= dataDate {
			break // 本周（或未来）不留作训练样本
		}
		wf := featuresByDate[d]
		if wf == nil {
			continue
		}
		for i, y := range wf.Y {
			if y < 0 {
				continue
			}
			X = append(X, wf.X[i])
			Y = append(Y, y)
			weeks = append(weeks, d)
		}
	}

	// 本周特征截面：以 dataDate 为时点（与等权策略同一数据截止日）
	slicedNow := make(map[string]*StockSeries, len(series))
	for code, ss := range series {
		if sub := sliceSeriesAt(ss, dataDate); sub != nil {
			slicedNow[code] = sub
		}
	}
	curFields := s.computeFactorFields(slicedNow, reports, dataDate, benchRets, FactorOptions{Neutralize: params.Neutralize})

	if len(X) < 5000 {
		return nil, nil, fmt.Errorf("训练样本不足（%d），先完成全市场回填与财务同步", len(X))
	}

	// 时间序列切分：最后 15% 周为验证
	splitWeek := decisionDates[int(float64(len(decisionDates))*0.85)]
	var trX, vX [][]float64
	var trY, vY []float64
	pos := 0.0
	for i, w := range weeks {
		if w < splitWeek {
			trX, trY = append(trX, X[i]), append(trY, Y[i])
			pos += Y[i]
		} else {
			vX, vY = append(vX, X[i]), append(vY, Y[i])
		}
	}

	meta := &mlTrainMeta{Samples: len(X), TrainWeeks: countBefore(weeks, splitWeek), ValWeeks: len(weeks) - countBefore(weeks, splitWeek)}
	meta.PositiveRate = pos / float64(len(trY))

	// 训练 + 本周推理（两个分支都会给 predict 赋值，未知算法走 default 直接返回）
	var predict func(row []float64) float64
	switch algo {
	case "logreg":
		m := ml.TrainLogistic(trX, trY, vX, vY, hyper.Epochs, hyper.LR, hyper.L2, 42)
		meta.ValAUC, meta.ValLogloss, meta.TrainLogloss = m.ValAUC, m.ValLogloss, m.TrainLogloss
		predict = m.PredictProb
		if data, err := json.Marshal(m); err == nil {
			meta.ModelFile = s.saveModelFile(algo, week, data)
		}
	case "gbdt":
		cfg := ml.DefaultGBDTConfig()
		cfg.NTrees, cfg.MaxDepth, cfg.MinLeaf = hyper.NTrees, hyper.MaxDepth, hyper.MinLeaf
		cfg.LR, cfg.Subsample, cfg.Colsample = hyper.LR, hyper.Subsample, hyper.Colsample
		m := ml.TrainGBDT(cfg, mlFeatureNames, trX, trY, vX, vY)
		meta.ValAUC, meta.ValLogloss, meta.TrainLogloss = m.ValAUC, m.ValLogloss, m.TrainLogloss
		predict = m.PredictProb
		if data, err := m.Save(); err == nil {
			meta.ModelFile = s.saveModelFile(algo, week, data)
		}
	default:
		return nil, nil, fmt.Errorf("未知 ML 算法: %s", algo)
	}

	// 本周截面打分
	candidates := make([]Candidate, 0, len(curFields.Raw))
	for code := range curFields.Raw {
		p := predict(mlFeatureRow(curFields, code))
		ss := curFields.Pool[code]
		if ss == nil {
			continue
		}
		// 展示因子：沿用 6 组行业分位（可解释）
		factors := map[string]float64{}
		for g, v := range curFields.Ind[code] {
			factors[g] = v
		}
		candidates = append(candidates, Candidate{
			Code:       code,
			Name:       ss.Stock.Name,
			Industry:   ss.Stock.Industry,
			Score:      p, // P(下周跑赢沪深300)
			Factors:    factors,
			PriceAtRec: ss.Closes[len(ss.Closes)-1],
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return lessCandidate(candidates[i], candidates[j]) })
	topN := params.TopN
	if topN <= 0 {
		topN = s.Cfg.DefaultTopN
	}
	cap_ := params.IndustryCap
	if cap_ <= 0 {
		cap_ = s.Cfg.IndustryCap
	}
	industryCount := make(map[string]int)
	selected := make([]Candidate, 0, topN)
	for _, c := range candidates {
		if len(selected) >= topN {
			break
		}
		if industryCount[c.Industry] >= cap_ {
			continue
		}
		industryCount[c.Industry]++
		selected = append(selected, c)
	}
	return selected, meta, nil
}

func countBefore(weeks []string, split string) int {
	n := 0
	for _, w := range weeks {
		if w < split {
			n++
		}
	}
	return n
}

// lessCandidate 候选排序：分数降序，同分按代码升序。只按分数排时不稳定的排序加上 map 的随机遍历顺序，
// 同分的股票谁排前面全看运气——梯度提升树的打分是若干棵树的叶子值之和，同分的很多，卡在前 10 名边界上的
// 那几只每周都可能不同。社区策略的并列规则（lessItems）也是同分按代码升序，两边一致。
func lessCandidate(a, b Candidate) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.Code < b.Code
}

// saveModelFile 模型存档到 data/models/。
func (s *Server) saveModelFile(algo, week string, data []byte) string {
	dir := "data/models"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	p := filepath.Join(dir, fmt.Sprintf("%s_%s.json", algo, week))
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return ""
	}
	return p
}

// adapterIndexCSI300 解耦常量（避免 marketdata 包依赖）。
const adapterIndexCSI300 = "000300"
