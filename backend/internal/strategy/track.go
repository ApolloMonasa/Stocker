package strategy

import (
	"context"
	"fmt"
	"time"

	"stocker/backend/pkg/database"
)

// TrackRecommendationsNow 绩效跟踪（每日收盘后调用，也可手动触发）：
//  1. 为 buy_price=0 的推荐回填下一交易日开盘（前复权）；
//  2. 更新 ret_week（买入后 5 个交易日）/ ret_month（20 个交易日）/ ret_to_date（至今）。
//
// 口径见 docs/data-conventions.md 第 3 节。
func (s *Server) TrackRecommendationsNow(ctx context.Context) (int, error) {
	var openDates []string
	if err := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).
		Where("is_open = true").Order("date ASC").Pluck("date", &openDates).Error; err != nil {
		return 0, err
	}
	openIdx := make(map[string]int, len(openDates))
	for i, d := range openDates {
		openIdx[d] = i
	}
	today := time.Now().Format("2006-01-02")

	var recs []database.Recommendation
	if err := s.DB.WithContext(ctx).
		Where("buy_price = 0 OR ret_to_date IS NULL").
		Order("id ASC").Find(&recs).Error; err != nil {
		return 0, err
	}

	updated := 0
	for i := range recs {
		rec := recs[i]
		patch := map[string]any{}
		buyDate := ""

		if rec.BuyPrice == 0 {
			var ok bool
			buyDate, ok = nextTradeDate(openDates, fridayOfISOWeek(rec.Week))
			if !ok {
				continue // 本周新推荐，下一交易日尚未到来
			}
			buy, ok := s.qfqPriceAt(ctx, rec.StockCode, buyDate, "open")
			if !ok {
				continue
			}
			patch["buy_price"] = buy
			rec.BuyPrice = buy
		} else {
			buyDate, _ = nextTradeDate(openDates, fridayOfISOWeek(rec.Week))
		}

		idx, ok := openIdx[buyDate]
		if rec.BuyPrice > 0 && ok {
			if d := openDates[min(idx+5, len(openDates)-1)]; d <= today {
				if c, ok := s.qfqPriceAt(ctx, rec.StockCode, d, "close"); ok {
					patch["ret_week"] = pct(c, rec.BuyPrice)
				}
			}
			if d := openDates[min(idx+20, len(openDates)-1)]; d <= today {
				if c, ok := s.qfqPriceAt(ctx, rec.StockCode, d, "close"); ok {
					patch["ret_month"] = pct(c, rec.BuyPrice)
				}
			}
			if c, ok := s.latestClose(ctx, rec.StockCode); ok && c > 0 {
				patch["ret_to_date"] = pct(c, rec.BuyPrice)
			}
		}

		if len(patch) > 0 {
			if err := s.DB.WithContext(ctx).Model(&database.Recommendation{}).
				Where("id = ?", rec.ID).Updates(patch).Error; err != nil {
				s.Log.Warn("track update failed", "id", rec.ID, "error", err)
				continue
			}
			updated++
		}
	}
	return updated, nil
}

// qfqPriceAt 某日某字段（open/close）的前复权价：raw × adj(t) / adj(latest)。
func (s *Server) qfqPriceAt(ctx context.Context, code, date, field string) (float64, bool) {
	if field != "open" && field != "close" && field != "high" && field != "low" {
		return 0, false
	}
	var row struct {
		V   float64
		Adj float64
	}
	err := s.DB.WithContext(ctx).Raw(
		fmt.Sprintf("SELECT %s AS v, adj_factor AS adj FROM daily_bars WHERE stock_code = ? AND trade_date = ?", field),
		code, date).Scan(&row).Error
	if err != nil || row.Adj <= 0 || row.V <= 0 {
		return 0, false
	}
	latest, ok := s.latestFactor(ctx, code)
	if !ok || latest <= 0 {
		latest = row.Adj
	}
	return row.V * row.Adj / latest, true
}

func (s *Server) latestFactor(ctx context.Context, code string) (float64, bool) {
	var f float64
	err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Where("stock_code = ?", code).Order("trade_date DESC").Limit(1).
		Pluck("adj_factor", &f).Error
	return f, err == nil && f > 0
}

// latestClose 最新收盘（即前复权现价：最新日 adj/adj=1）。
func (s *Server) latestClose(ctx context.Context, code string) (float64, bool) {
	var c float64
	err := s.DB.WithContext(ctx).Model(&database.DailyBar{}).
		Where("stock_code = ?", code).Order("trade_date DESC").Limit(1).
		Pluck("close", &c).Error
	return c, err == nil && c > 0
}

func pct(now, base float64) float64 {
	if base == 0 {
		return 0
	}
	return (now - base) / base * 100
}

// fridayOfISOWeek "2026-W38" -> "2026-09-18"（该周周五）。
func fridayOfISOWeek(week string) string {
	var year, wk int
	if _, err := fmt.Sscanf(week, "%d-W%d", &year, &wk); err != nil {
		return ""
	}
	// 1 月 4 日恒在第 1 周
	jan4 := time.Date(year, 1, 4, 0, 0, 0, 0, time.Local)
	_, w1 := jan4.ISOWeek()
	monday := jan4.AddDate(0, 0, -int(jan4.Weekday())+1)
	if jan4.Weekday() == time.Sunday {
		monday = jan4.AddDate(0, 0, -6)
	}
	monday = monday.AddDate(0, 0, (wk-w1)*7)
	return monday.AddDate(0, 0, 4).Format("2006-01-02")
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
