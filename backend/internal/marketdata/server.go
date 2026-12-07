// Package marketdata 实现 MarketDataService。
// 同步引擎在 internal/marketdata/sync，外部接口适配在 internal/marketdata/adapter。
package marketdata

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/internal/marketdata/sync"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	pb "stocker/backend/pkg/proto/marketdata/v1"
)

type Server struct {
	pb.UnimplementedMarketDataServiceServer
	Log    *slog.Logger
	DB     *gorm.DB
	Cfg    config.MarketData
	Runner *sync.Runner
}

func New(log *slog.Logger, db *gorm.DB, cfg config.MarketData) *Server {
	return &Server{
		Log:    log,
		DB:     db,
		Cfg:    cfg,
		Runner: &sync.Runner{DB: db, Src: adapter.NewSource(log, cfg.RateLimitRPS, cfg.BarsSource, cfg.TushareToken, cfg.TushareQPS), Cfg: cfg, Log: log},
	}
}

func (s *Server) HealthCheck(ctx context.Context, _ *pb.HealthCheckRequest) (*pb.HealthCheckResponse, error) {
	if err := s.DB.WithContext(ctx).Exec("SELECT 1").Error; err != nil {
		return nil, status.Errorf(codes.Unavailable, "database: %v", err)
	}
	return &pb.HealthCheckResponse{Status: "ok"}, nil
}

// ---- 触发类（异步） ----

func (s *Server) SyncStockList(ctx context.Context, req *pb.SyncStockListRequest) (*pb.SyncTriggerResponse, error) {
	runID, err := s.Runner.RunAsync("stock_list", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncStockList(ctx, req.GetFull())
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncDailyBars(ctx context.Context, req *pb.SyncDailyBarsRequest) (*pb.SyncTriggerResponse, error) {
	codes_ := req.GetCodes()
	mode := req.GetMode()
	var runID int64
	var err error
	switch mode {
	case pb.SyncDailyBarsRequest_MODE_BACKFILL:
		runID, err = s.Runner.RunAsync("daily_bars_backfill", func(ctx context.Context) (any, error) {
			return nil, s.Runner.SyncDailyBarsBackfill(ctx, codes_)
		})
	default: // UNSPECIFIED 视为增量
		runID, err = s.Runner.RunAsync("daily_bars_incremental", func(ctx context.Context) (any, error) {
			return nil, s.Runner.SyncDailyBarsIncremental(ctx, codes_)
		})
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncFinancials(ctx context.Context, req *pb.SyncFinancialsRequest) (*pb.SyncTriggerResponse, error) {
	runID, err := s.Runner.RunAsync("financials", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncFinancials(ctx, req.GetCodes())
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncIndexes(ctx context.Context, _ *pb.SyncIndexesRequest) (*pb.SyncTriggerResponse, error) {
	runID, err := s.Runner.RunAsync("indexes", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncIndexes(ctx)
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncEtfBars(ctx context.Context, _ *pb.SyncEtfBarsRequest) (*pb.SyncTriggerResponse, error) {
	runID, err := s.Runner.RunAsync("etf_bars", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncEtfBars(ctx)
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncBarsByDate(ctx context.Context, req *pb.SyncBarsByDateRequest) (*pb.SyncTriggerResponse, error) {
	beg, end := req.GetBeg(), req.GetEnd()
	runID, err := s.Runner.RunAsync("bars_by_date", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncDailyByDate(ctx, beg, end)
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

func (s *Server) SyncBasics(ctx context.Context, req *pb.SyncBasicsRequest) (*pb.SyncTriggerResponse, error) {
	maxDates, beg := int(req.GetMaxDates()), req.GetBeg()
	runID, err := s.Runner.RunAsync("basics", func(ctx context.Context) (any, error) {
		return nil, s.Runner.SyncBasics(ctx, maxDates, beg)
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &pb.SyncTriggerResponse{RunId: runID}, nil
}

// ---- 查询类 ----

func (s *Server) GetStock(ctx context.Context, req *pb.GetStockRequest) (*pb.GetStockResponse, error) {
	var st database.Stock
	if err := s.DB.WithContext(ctx).Where("code = ?", req.GetCode()).First(&st).Error; err != nil {
		return nil, status.Errorf(codes.NotFound, "stock %s: %v", req.GetCode(), err)
	}
	return &pb.GetStockResponse{
		Code:     st.Code,
		Name:     st.Name,
		Exchange: st.Exchange,
		Industry: st.Industry,
		ListDate: st.ListDate,
		IsSt:     st.IsST,
	}, nil
}

// GetBars 返回日K；adjusted=true 时按口径文档换算前复权价（因子归一）。
func (s *Server) GetBars(ctx context.Context, req *pb.GetBarsRequest) (*pb.GetBarsResponse, error) {
	where := func(q *gorm.DB) *gorm.DB {
		q = q.Where("stock_code = ?", req.GetCode())
		if req.GetStartDate() != "" {
			q = q.Where("trade_date >= ?", req.GetStartDate())
		}
		if req.GetEndDate() != "" {
			q = q.Where("trade_date <= ?", req.GetEndDate())
		}
		return q
	}
	if req.GetLimit() > 0 {
		// 取最近 N 根：倒序截断后反转为升序
		var desc []database.DailyBar
		if err := where(s.DB.WithContext(ctx).Model(&database.DailyBar{})).
			Order("trade_date DESC").Limit(int(req.GetLimit())).Find(&desc).Error; err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		for i, j := 0, len(desc)-1; i < j; i, j = i+1, j-1 {
			desc[i], desc[j] = desc[j], desc[i]
		}
		return barsToPB(desc, req.GetAdjusted()), nil
	}
	var bars []database.DailyBar
	if err := where(s.DB.WithContext(ctx).Model(&database.DailyBar{})).
		Order("trade_date ASC").Find(&bars).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return barsToPB(bars, req.GetAdjusted()), nil
}

// barsToPB 换算前复权：qfq(t) = raw(t) × adj(t) / adj(latest)。
func barsToPB(bars []database.DailyBar, adjusted bool) *pb.GetBarsResponse {
	out := &pb.GetBarsResponse{Bars: make([]*pb.Bar, 0, len(bars))}
	if len(bars) == 0 {
		return out
	}
	latest := bars[len(bars)-1].AdjFactor
	if latest <= 0 {
		latest = 1
	}
	for _, b := range bars {
		pbBar := &pb.Bar{
			TradeDate: b.TradeDate,
			Open:      b.Open,
			High:      b.High,
			Low:       b.Low,
			Close:     b.Close,
			Volume:    b.Volume,
			Amount:    b.Amount,
			AdjFactor: b.AdjFactor,
		}
		if adjusted {
			pbBar.Open = b.Open * b.AdjFactor / latest
			pbBar.High = b.High * b.AdjFactor / latest
			pbBar.Low = b.Low * b.AdjFactor / latest
			pbBar.Close = b.Close * b.AdjFactor / latest
			pbBar.AdjFactor = 1
		}
		out.Bars = append(out.Bars, pbBar)
	}
	return out
}

func (s *Server) GetFinancials(ctx context.Context, req *pb.GetFinancialsRequest) (*pb.GetFinancialsResponse, error) {
	q := s.DB.WithContext(ctx).Model(&database.FinancialMetric{}).
		Where("stock_code = ?", req.GetCode()).
		Order("report_period DESC")
	if req.GetLimit() > 0 {
		q = q.Limit(int(req.GetLimit()))
	}
	var fins []database.FinancialMetric
	if err := q.Find(&fins).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	out := &pb.GetFinancialsResponse{Financials: make([]*pb.Financial, 0, len(fins))}
	for _, f := range fins {
		out.Financials = append(out.Financials, &pb.Financial{
			StockCode:    f.StockCode,
			ReportPeriod: f.ReportPeriod,
			AnnounceDate: f.AnnounceDate,
			Eps:          f.EPS,
			Bps:          f.BPS,
			Roe:          f.ROE,
			RevenueYoy:   f.RevenueYoY,
			ProfitYoy:    f.ProfitYoY,
			GrossMargin:  f.GrossMargin,
		})
	}
	return out, nil
}

func (s *Server) GetIndexBars(ctx context.Context, req *pb.GetIndexBarsRequest) (*pb.GetIndexBarsResponse, error) {
	q := s.DB.WithContext(ctx).Model(&database.IndexBar{}).
		Where("index_code = ?", req.GetIndexCode()).
		Order("trade_date ASC")
	var bars []database.IndexBar
	if req.GetLimit() > 0 {
		if err := q.Order("trade_date DESC").Limit(int(req.GetLimit())).Find(&bars).Error; err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		for i, j := 0, len(bars)-1; i < j; i, j = i+1, j-1 {
			bars[i], bars[j] = bars[j], bars[i]
		}
	} else if err := q.Find(&bars).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	out := &pb.GetIndexBarsResponse{Bars: make([]*pb.Bar, 0, len(bars))}
	for _, b := range bars {
		out.Bars = append(out.Bars, &pb.Bar{
			TradeDate: b.TradeDate,
			Open:      b.Open,
			High:      b.High,
			Low:       b.Low,
			Close:     b.Close,
			Volume:    b.Volume,
			Amount:    b.Amount,
		})
	}
	return out, nil
}

func (s *Server) GetTradeCalendar(ctx context.Context, req *pb.GetTradeCalendarRequest) (*pb.GetTradeCalendarResponse, error) {
	q := s.DB.WithContext(ctx).Model(&database.TradeCalendar{}).Order("date ASC")
	if req.GetStartDate() != "" {
		q = q.Where("date >= ?", req.GetStartDate())
	}
	if req.GetEndDate() != "" {
		q = q.Where("date <= ?", req.GetEndDate())
	}
	var cal []database.TradeCalendar
	if err := q.Find(&cal).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	out := &pb.GetTradeCalendarResponse{Dates: make([]*pb.TradeDate, 0, len(cal))}
	for _, d := range cal {
		out.Dates = append(out.Dates, &pb.TradeDate{Date: d.Date, IsOpen: d.IsOpen})
	}
	return out, nil
}

func (s *Server) GetSyncRuns(ctx context.Context, req *pb.GetSyncRunsRequest) (*pb.GetSyncRunsResponse, error) {
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 20
	}
	var runs []database.SyncRun
	if err := s.DB.WithContext(ctx).Order("id DESC").Limit(limit).Find(&runs).Error; err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	out := &pb.GetSyncRunsResponse{Runs: make([]*pb.SyncRun, 0, len(runs))}
	for _, r := range runs {
		pbRun := &pb.SyncRun{
			Id:        r.ID,
			Kind:      r.Kind,
			Status:    r.Status,
			Detail:    string(r.Detail),
			StartedAt: fmtTime(r.StartedAt),
		}
		if r.FinishedAt != nil {
			pbRun.FinishedAt = fmtTime(*r.FinishedAt)
		}
		out.Runs = append(out.Runs, pbRun)
	}
	return out, nil
}

func fmtTime(t time.Time) string {
	return t.In(time.Local).Format("2006-01-02 15:04:05")
}
