// Package strategy 实现 StrategyService：多因子打分、周度推荐生成、绩效跟踪与回测。
// 因子与撮合口径见 docs/data-conventions.md。
package strategy

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	pb "stocker/backend/pkg/proto/strategy/v1"
)

type Server struct {
	pb.UnimplementedStrategyServiceServer
	Log *slog.Logger
	DB  *gorm.DB
	Cfg config.Strategy

	// Now 当前时间（nil = time.Now）。连库测试拨快它来重现"今天是交易日、行情还没到"这样的时刻。
	Now func() time.Time
}

// now 当前时间（见 Server.Now）。
func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func New(log *slog.Logger, db *gorm.DB, cfg config.Strategy) *Server {
	return &Server{Log: log, DB: db, Cfg: cfg}
}

func (s *Server) HealthCheck(ctx context.Context, _ *pb.HealthCheckRequest) (*pb.HealthCheckResponse, error) {
	if err := s.DB.WithContext(ctx).Exec("SELECT 1").Error; err != nil {
		return nil, status.Errorf(codes.Unavailable, "database: %v", err)
	}
	return &pb.HealthCheckResponse{Status: "ok"}, nil
}

// RunStrategy 生成一周推荐（幂等）。同步执行：全市场打分耗时约数十秒。
func (s *Server) RunStrategy(ctx context.Context, req *pb.RunStrategyRequest) (*pb.RunStrategyResponse, error) {
	res, err := s.RunStrategyInternal(ctx, req.GetStrategyCode())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.RunStrategyResponse{
		RunId:       res.RunID,
		Week:        res.Week,
		Recommended: int32(res.Recommended),
		Message:     res.Skipped + res.Note, // 两者不会同时有值：Skipped 是没跑，Note 是跑了但有提醒
	}, nil
}

// 首页、策略概览和绩效统计只读取来自正式决策日的推荐，运行历史保留原记录。
func (s *Server) visibleRecommendations(ctx context.Context, st *database.Strategy) *gorm.DB {
	db := s.DB.WithContext(ctx)
	now := s.now().In(shanghai)
	// 收盘前只认昨天及以前的决策。日期用北京时间，索引中的交易日按 YYYY-MM-DD 排序。
	cutoff := now
	if now.Hour() < 15 {
		cutoff = now.AddDate(0, 0, -1)
	}
	periods := db.Table("recommendation_periods p").Select("1").
		Where("p.run_id = recommendations.run_id AND p.week = recommendations.week AND p.strategy_id = recommendations.strategy_id").
		Where("p.decision_date <= ?", cutoff.Format(time.DateOnly))
	if st.Rebalance != RebalanceMonthly {
		periods = periods.Where("p.final_week_day")
	}
	return db.Model(&database.Recommendation{}).Where("strategy_id = ? AND EXISTS (?)", st.ID, periods).Session(&gorm.Session{})
}

// GetRecommendations 查询推荐（week 空 = 最新一期）。
func (s *Server) GetRecommendations(ctx context.Context, req *pb.GetRecommendationsRequest) (*pb.GetRecommendationsResponse, error) {
	strategyCode := req.GetStrategyCode()
	if strategyCode == "" {
		strategyCode = "multi_factor"
	}
	var st database.Strategy
	if err := s.DB.WithContext(ctx).Where("code = ?", strategyCode).First(&st).Error; err != nil {
		return nil, status.Errorf(codes.NotFound, "strategy: %v", err)
	}

	q := s.visibleRecommendations(ctx, &st)
	week := req.GetWeek()
	if week == "" {
		if err := q.Order("week DESC").Limit(1).Pluck("week", &week).Error; err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		if week == "" {
			return &pb.GetRecommendationsResponse{}, nil
		}
	}

	var recs []database.Recommendation
	if err := q.Where("week = ?", week).
		Order("score DESC, stock_code ASC").Find(&recs).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	// 名称与行业
	names := make(map[string]database.Stock, len(recs))
	codesList := make([]string, 0, len(recs))
	for _, r := range recs {
		codesList = append(codesList, r.StockCode)
	}
	if len(codesList) > 0 {
		var stocks []database.Stock
		s.DB.WithContext(ctx).Where("code IN ?", codesList).Find(&stocks)
		for _, stk := range stocks {
			names[stk.Code] = stk
		}
	}

	out := &pb.GetRecommendationsResponse{Week: week}
	if len(recs) > 0 {
		// 行情日期取自这份名单对应的运行记录；开盘基准与 TrackRecommendationsNow 同口径。
		var dates struct{ DecisionDate, BuyDate string }
		err := s.DB.WithContext(ctx).Raw(`
			SELECT decision_date, COALESCE(buy_date, '') AS buy_date
            FROM recommendation_periods WHERE run_id = ?`, recs[0].RunID).Scan(&dates).Error
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		out.DecisionDate, out.BuyDate = dates.DecisionDate, dates.BuyDate
	}
	for _, r := range recs {
		item := &pb.Recommendation{
			StockCode:  r.StockCode,
			Score:      r.Score,
			PriceAtRec: r.PriceAtRec,
			RetWeek:    r.Ret1W, RetMonth: r.Ret1M, RetToDate: r.RetToDate,
			Tracked: r.Ret1W != nil || r.Ret1M != nil || r.RetToDate != nil,
		}
		if stk, ok := names[r.StockCode]; ok {
			item.StockName = stk.Name
			item.Industry = stk.Industry
		}
		if len(r.Factors) > 0 {
			var fm map[string]float64
			if json.Unmarshal(r.Factors, &fm) == nil {
				for name, v := range fm {
					item.Factors = append(item.Factors, &pb.FactorScore{Name: name, Score: v})
				}
			}
		}
		out.Recommendations = append(out.Recommendations, item)
	}
	return out, nil
}

func (s *Server) GetStrategyRuns(ctx context.Context, req *pb.GetStrategyRunsRequest) (*pb.GetStrategyRunsResponse, error) {
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 20
	}
	var runs []database.StrategyRun
	if err := s.DB.WithContext(ctx).Order("id DESC").Limit(limit).
		Find(&runs).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	ids := make([]int64, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.StrategyID)
	}
	codeOf := make(map[int64]string)
	if len(ids) > 0 {
		var sts []database.Strategy
		s.DB.WithContext(ctx).Where("id IN ?", ids).Find(&sts)
		for _, st := range sts {
			codeOf[st.ID] = st.Code
		}
	}

	out := &pb.GetStrategyRunsResponse{Runs: make([]*pb.StrategyRun, 0, len(runs))}
	for _, r := range runs {
		pbRun := &pb.StrategyRun{
			Id:           r.ID,
			StrategyCode: codeOf[r.StrategyID],
			Week:         r.Week,
			Status:       r.Status,
			Detail:       string(r.Detail),
			StartedAt:    fmtLocal(r.StartedAt),
		}
		if r.FinishedAt != nil {
			pbRun.FinishedAt = fmtLocal(*r.FinishedAt)
		}
		out.Runs = append(out.Runs, pbRun)
	}
	return out, nil
}

func fmtLocal(t time.Time) string {
	return t.In(time.Local).Format("2006-01-02 15:04:05")
}

func (s *Server) GetPerformanceSummary(ctx context.Context, req *pb.GetPerformanceSummaryRequest) (*pb.GetPerformanceSummaryResponse, error) {
	sum, err := s.GetPerformanceSummaryNow(ctx, req.GetStrategyCode())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	// NaN 会令 JSON 序列化失败，统一归 0（前端以 tracked/weeks 判断有无数据）
	san := func(f float64) float64 {
		if math.IsNaN(f) {
			return 0
		}
		return f
	}
	out := &pb.GetPerformanceSummaryResponse{
		OverallAvgRetWeek:  san(sum.OverallAvgRetWeek),
		OverallWinRateWeek: san(sum.OverallWinRateWeek),
	}
	for _, w := range sum.Weeks {
		out.Weeks = append(out.Weeks, &pb.WeekPerformance{
			Week: w.Week, Total: int32(w.Total), Tracked: int32(w.Tracked),
			AvgRetWeek: san(w.AvgRetWeek), WinRateWeek: san(w.WinRateWeek),
			AvgRetMonth: san(w.AvgRetMonth), WinRateMonth: san(w.WinRateMonth),
		})
	}
	return out, nil
}

func (s *Server) TrackRecommendations(ctx context.Context, _ *pb.TrackRecommendationsRequest) (*pb.TrackRecommendationsResponse, error) {
	n, err := s.TrackRecommendationsNow(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.TrackRecommendationsResponse{Updated: int32(n)}, nil
}

func (s *Server) RunBacktest(ctx context.Context, req *pb.RunBacktestRequest) (*pb.RunBacktestResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := s.RunBacktestNow(ctx, BacktestParams{
		StartDate:    req.GetStartDate(),
		EndDate:      req.GetEndDate(),
		TopN:         int(req.GetTopN()),
		FeeBps:       req.GetFeeBps(),
		StrategyCode: req.GetStrategyCode(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return backtestToPB(res), nil
}

// finite NaN / Inf 归零。统计量在退化情形下会是 NaN（全程空仓的净值是一条水平线，夏普的分母为 0），
// 而 JSON 无法序列化 NaN——网关写出状态码后序列化失败，页面只会拿到一个空响应。
func finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// backtestToPB 回测结果 → proto（数值先净化）。
func backtestToPB(res *BacktestResult) *pb.RunBacktestResponse {
	out := &pb.RunBacktestResponse{
		Ok:              res.OK,
		Message:         res.Message,
		TotalReturn:     finite(res.TotalReturn),
		AnnualReturn:    finite(res.AnnualReturn),
		MaxDrawdown:     finite(res.MaxDrawdown),
		WinRate:         finite(res.WinRate),
		BenchmarkReturn: finite(res.BenchmarkReturn),
		Sharpe:          finite(res.Sharpe),
	}
	for _, p := range res.Curve {
		out.EquityCurve = append(out.EquityCurve, &pb.EquityPoint{
			Date: p.Date, Strategy: finite(p.Strategy), Benchmark: finite(p.Benchmark)})
	}
	for _, r := range res.PhaseReturns {
		out.PhaseReturns = append(out.PhaseReturns, finite(r))
	}
	for _, r := range res.RandomReturns {
		out.RandomReturns = append(out.RandomReturns, finite(r))
	}
	out.RandomCandidates = int32(res.RandomCandidates)
	out.BlockedBuys, out.DeferredSells = int32(res.BlockedBuys), int32(res.DeferredSells)
	return out
}

// OptimizePortfolio 最优夏普组合优化（同步执行，候选 ≤10 只时秒级完成）。
func (s *Server) OptimizePortfolio(ctx context.Context, req *pb.OptimizePortfolioRequest) (*pb.OptimizePortfolioResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := s.OptimizePortfolioNow(ctx, OptimizeParams{
		Codes:         req.GetCodes(),
		Budget:        req.GetBudget(),
		LookbackWeeks: int(req.GetLookbackWeeks()),
		MaxWeight:     req.GetMaxWeight(),
		AutoPick:      req.GetAutoPick(),
	})
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	out := &pb.OptimizePortfolioResponse{
		Sharpe:            res.Sharpe,
		ExpRetAnnual:      res.ExpRetAnnual,
		VolAnnual:         res.VolAnnual,
		EqualWeightSharpe: res.EqualSharpe,
		CashLeft:          res.CashLeft,
		WeeksUsed:         int32(res.WeeksUsed),
		SubsetsEvaluated:  int32(res.SubsetsEvaluated),
	}
	for _, a := range res.Assets {
		out.Assets = append(out.Assets, &pb.PortfolioAsset{
			Code: a.Code, Name: a.Name, Industry: a.Industry,
			Weight: a.Weight, Price: a.Price, Shares: a.Shares, Amount: a.Amount,
			ActualWeight: a.ActualWeight, ExpRetWeek: a.ExpRetWeek, ShortSample: a.ShortSample,
		})
	}
	return out, nil
}
