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
	DecisionDate string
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
	// 全部历史周次都可选，只取按周汇总用到的字段，避免加载每只股票的因子明细。
	var rows []struct {
		Week, DecisionDate string
		Ret1W              *float64 `gorm:"column:ret_1w"`
		Ret1M              *float64 `gorm:"column:ret_1m"`
	}
	if err := s.visibleRecommendations(ctx, &st).
		Select("week, p.decision_date, ret_1w, ret_1m").
		Order("week DESC, stock_code ASC").Scan(&rows).Error; err != nil {
		return nil, err
	}

	out := &PerformanceSummary{}
	var overall retStats
	for len(rows) > 0 {
		w := WeekPerf{Week: rows[0].Week, DecisionDate: rows[0].DecisionDate}
		var weekly, monthly retStats
		for len(rows) > 0 && rows[0].Week == w.Week {
			r := rows[0]
			rows = rows[1:]
			w.Total++
			if r.Ret1W != nil {
				weekly.add(*r.Ret1W)
				overall.add(*r.Ret1W)
			}
			if r.Ret1M != nil {
				monthly.add(*r.Ret1M)
			}
		}
		w.Tracked = weekly.total
		w.AvgRetWeek, w.WinRateWeek = weekly.result()
		w.AvgRetMonth, w.WinRateMonth = monthly.result()
		out.Weeks = append(out.Weeks, w)
	}
	out.OverallAvgRetWeek, out.OverallWinRateWeek = overall.result()
	return out, nil
}

type retStats struct {
	sum   float64
	win   int
	total int
}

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
