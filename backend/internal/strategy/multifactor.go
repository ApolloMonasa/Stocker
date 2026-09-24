package strategy

import (
	"encoding/json"
	"math"
	"sort"

	"time"

	"gorm.io/datatypes"
)

// MFParams 多因子策略参数（strategies.params）。
type MFParams struct {
	TopN        int                `json:"top_n"`
	IndustryCap int                `json:"industry_cap"`
	Weights     map[string]float64 `json:"weights"`
}

func defaultMFParams(raw json.RawMessage) MFParams {
	p := MFParams{TopN: 10, IndustryCap: 3, Weights: map[string]float64{
		"momentum_20": 0.13, "momentum_60": 0.13, "value": 0.18,
		"quality": 0.18, "growth": 0.13, "low_vol": 0.13, "reversal": 0.12,
	}}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	if p.TopN <= 0 {
		p.TopN = 10
	}
	if p.IndustryCap <= 0 {
		p.IndustryCap = 3
	}
	return p
}

// Candidate 打分后的候选。
type Candidate struct {
	Code       string
	Name       string
	Industry   string
	Score      float64
	Factors    map[string]float64
	PriceAtRec float64 // 前复权收盘
}

// ScoreMultiFactor 多因子打分与选股。
//
// 标准化：组内指标先取行业内分位（行业样本 < 5 时用全市场分位），
// 组间按 params.weights 合成；任一组因子缺失的股票被剔除（严格口径，避免幸存加权偏差）。
func (s *Server) ScoreMultiFactor(series map[string]*StockSeries, reports map[string][]Report,
	dataDate string, params MFParams) []Candidate {

	bench := s.loadBenchDailyRets(dateMinusDays(dataDate, 500), dataDate)
	fields := s.computeFactorFields(series, reports, dataDate, bench)

	// 合成：等权分位加权（行业内口径）
	candidates := make([]Candidate, 0, len(fields.Pool))
	for code, ss := range fields.Pool {
		if _, ok := fields.Raw[code]; !ok {
			continue
		}
		groups := map[string]float64{
			"momentum_20": fields.Ind[code]["momentum_20"],
			"momentum_60": fields.Ind[code]["momentum_60"],
			"value":       fields.Ind[code]["value"],
			"quality":     fields.Ind[code]["quality"],
			"growth":      fields.Ind[code]["growth"],
			"low_vol":     fields.Ind[code]["low_vol"],
			"reversal":    fields.Ind[code]["reversal"],
			"idio_vol":    fields.Ind[code]["idio_vol"],
			"turnover":    fields.Ind[code]["turnover"],
		}
		totalW, score := 0.0, 0.0
		complete := true
		for _, g := range factorGroups {
			v := groups[g]
			w := params.Weights[g]
			if w <= 0 {
				continue
			}
			if math.IsNaN(v) {
				complete = false
				break
			}
			score += v * w
			totalW += w
		}
		if !complete || totalW == 0 {
			continue
		}
		candidates = append(candidates, Candidate{
			Code:       code,
			Name:       ss.Stock.Name,
			Industry:   ss.Stock.Industry,
			Score:      score / totalW,
			Factors:    groups,
			PriceAtRec: ss.Closes[len(ss.Closes)-1],
		})
	}

	// 排序 + 行业限额
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Score > candidates[j].Score })
	industryCount := make(map[string]int)
	selected := make([]Candidate, 0, params.TopN)
	for _, c := range candidates {
		if len(selected) >= params.TopN {
			break
		}
		if industryCount[c.Industry] >= params.IndustryCap {
			continue
		}
		industryCount[c.Industry]++
		selected = append(selected, c)
	}
	return selected
}

// groupCodes 按行业分组（返回行业的 code 列表）。
func groupCodes(pool map[string]*StockSeries) [][]string {
	byInd := make(map[string][]string)
	for code, ss := range pool {
		ind := ss.Stock.Industry
		if ind == "" {
			ind = "未知"
		}
		byInd[ind] = append(byInd[ind], code)
	}
	out := make([][]string, 0, len(byInd))
	for _, codes := range byInd {
		out = append(out, codes)
	}
	return out
}

// passPoolFilter 股票池过滤（口径文档第 6 节）。
func (s *Server) passPoolFilter(ss *StockSeries, dataDate string) bool {
	st := ss.Stock
	if st.IsST || st.Delisted {
		return false
	}
	switch {
	case st.Exchange == "BJ":
		if !s.Cfg.IncludeBSE {
			return false
		}
	case st.Exchange == "SH" && len(st.Code) == 6 && st.Code[:3] == "688":
		if !s.Cfg.IncludeSTAR {
			return false
		}
	}
	if st.ListDate == "" || st.ListDate > dateMinusDays(dataDate, s.Cfg.MinListDays) {
		return false
	}
	// 数据充分性：60 日动量 + 波动率窗口
	if len(ss.Closes) < 120 {
		return false
	}
	// 近 20 日日均成交额
	n := len(ss.Amount)
	if n < 20 {
		return false
	}
	sum := 0.0
	for _, a := range ss.Amount[n-20:] {
		sum += a
	}
	return sum/20 >= s.Cfg.MinAvgAmount
}

func dateMinusDays(date string, days int) string {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, -days).Format("2006-01-02")
}

// fmtFactorJSON 因子明细存 jsonb。
func fmtFactorJSON(f map[string]float64) datatypes.JSON {
	b, _ := json.Marshal(f)
	return b
}
