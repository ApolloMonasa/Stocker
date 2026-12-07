package strategy

import (
	"context"
	"math"

	"stocker/backend/pkg/database"
)

// PerformanceSummary 历史推荐命中统计。
type PerformanceSummary struct {
	Weeks              []WeekPerf
	OverallAvgRetWeek  float64
	OverallWinRateWeek float64
}

type WeekPerf struct {
	Week         string
	Total        int
	Tracked      int
	AvgRetWeek   float64
	WinRateWeek  float64
	AvgRetMonth  float64
	WinRateMonth float64
}

// GetPerformanceSummaryNow 按周聚合某个策略的推荐表现（已跟踪的推荐才计入收益统计）。
// strategyCode 为空时取 multi_factor（与默认推荐列表一致）。
func (s *Server) GetPerformanceSummaryNow(ctx context.Context, strategyCode string) (*PerformanceSummary, error) {
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	var st database.Strategy
	if err := s.DB.WithContext(ctx).Where("code = ?", strategyCode).First(&st).Error; err != nil {
		return nil, err
	}
	var recs []database.Recommendation
	if err := s.DB.WithContext(ctx).
		Where("strategy_id = ?", st.ID).
		Order("week DESC").Find(&recs).Error; err != nil {
		return nil, err
	}

	byWeek := make(map[string]*WeekPerf)
	var order []string
	for _, r := range recs {
		w, ok := byWeek[r.Week]
		if !ok {
			w = &WeekPerf{Week: r.Week}
			byWeek[r.Week] = w
			order = append(order, r.Week)
		}
		w.Total++
		if r.Ret1W != nil {
			w.Tracked++
			w.AvgRetWeek += *r.Ret1W
			if *r.Ret1W > 0 {
				w.WinRateWeek++
			}
		}
		if r.Ret1M != nil {
			w.AvgRetMonth += *r.Ret1M
			if *r.Ret1M > 0 {
				w.WinRateMonth++
			}
		}
	}

	sum := newStats()
	out := &PerformanceSummary{}
	for _, wk := range order {
		w := byWeek[wk]
		if w.Tracked > 0 {
			w.AvgRetWeek /= float64(w.Tracked)
			w.WinRateWeek /= float64(w.Tracked)
		} else {
			w.AvgRetWeek, w.WinRateWeek = math.NaN(), math.NaN()
		}
		if cnt := countRet1M(recs, wk); cnt > 0 {
			w.AvgRetMonth /= float64(cnt)
			w.WinRateMonth /= float64(cnt)
		} else {
			w.AvgRetMonth, w.WinRateMonth = math.NaN(), math.NaN()
		}
		out.Weeks = append(out.Weeks, *w)
		for _, r := range recs {
			if r.Week == wk && r.Ret1W != nil {
				sum.add(*r.Ret1W)
			}
		}
	}
	out.OverallAvgRetWeek, out.OverallWinRateWeek = sum.result()
	return out, nil
}

func countRet1M(recs []database.Recommendation, week string) int {
	n := 0
	for _, r := range recs {
		if r.Week == week && r.Ret1M != nil {
			n++
		}
	}
	return n
}

type retStats struct {
	sum   float64
	win   int
	total int
}

func newStats() *retStats { return &retStats{} }

func (s *retStats) add(v float64) {
	s.sum += v
	s.total++
	if v > 0 {
		s.win++
	}
}

func (s *retStats) result() (avg, winRate float64) {
	if s.total == 0 {
		return math.NaN(), math.NaN()
	}
	return s.sum / float64(s.total), float64(s.win) / float64(s.total)
}
