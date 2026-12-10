package strategy

import (
	"context"
	"time"
)

// TrackRecommendationsNow 用最新收盘更新至今收益，按买入后第 5、20 个交易日的收盘计算周、月收益。
// 三个收益都用「收盘价 × 当日因子」除以「买入日开盘价 × 买入日因子」，不受之后除权影响。
func (s *Server) TrackRecommendationsNow(ctx context.Context) (int, error) {
	var updated int
	err := s.DB.WithContext(ctx).Raw("SELECT refresh_recommendation_returns(?, false)", s.now().In(shanghai).Format(time.DateOnly)).Scan(&updated).Error
	return updated, err
}

// nextTradeDate 严格大于 date 的第一个交易日（二分）。
func nextTradeDate(openDates []string, date string) (string, bool) {
	if date == "" {
		return "", false
	}
	lo, hi := 0, len(openDates)
	for lo < hi {
		mid := (lo + hi) / 2
		if openDates[mid] <= date {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(openDates) {
		return openDates[lo], true
	}
	return "", false
}
