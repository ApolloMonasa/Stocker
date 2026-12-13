package marketdata

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"stocker/backend/internal/marketdata/sync"
	"stocker/backend/pkg/etfs"
	pb "stocker/backend/pkg/proto/marketdata/v1"
)

// 按每只股票的联合主键查最后一条记录，避免状态页轮询全表扫描数百万根 K 线。
func (s *Server) GetSetupStatus(ctx context.Context, _ *pb.GetSetupStatusRequest) (*pb.GetSetupStatusResponse, error) {
	today := time.Now().Format(time.DateOnly)
	codesInPool := make([]string, 0, len(etfs.List))
	for _, e := range etfs.List {
		codesInPool = append(codesInPool, e.Code)
	}
	var ready struct {
		Stocks, BarsStocks, BarsCurrent, FinancialStocks, Etfs int32
		BarsDate, IndexDate, CalendarDate, BasicsDate          string
	}
	err := s.DB.WithContext(ctx).Raw(`
        WITH indexes AS (
            SELECT index_code,max(trade_date) AS d FROM index_bars
            WHERE index_code IN ('000001','000300') AND trade_date <= ? AND close > 0 GROUP BY index_code
        )
        SELECT count(*) AS stocks, count(b.trade_date) AS bars_stocks, coalesce(max(b.trade_date),'') AS bars_date,
            count(*) FILTER (WHERE b.trade_date >= (SELECT min(d) FROM indexes)) AS bars_current,
            count(f.stock_code) AS financial_stocks,
            (SELECT CASE WHEN count(*)=2 THEN min(d) ELSE '' END FROM indexes) AS index_date,
            (SELECT coalesce(max(date),'') FROM trade_calendar WHERE is_open AND date <= ?) AS calendar_date,
            (SELECT count(DISTINCT etf_code) FROM etf_bars WHERE etf_code IN ? AND trade_date <= ? AND adj_factor > 0) AS etfs,
            (SELECT coalesce(max(trade_date),'') FROM stock_basic_days WHERE complete AND rows>0 AND trade_date <= ?) AS basics_date
        FROM stocks s
        LEFT JOIN LATERAL (SELECT trade_date FROM daily_bars WHERE stock_code=s.code AND trade_date<=? AND close>0 ORDER BY trade_date DESC LIMIT 1) b ON true
        LEFT JOIN LATERAL (SELECT stock_code FROM financial_metrics WHERE stock_code=s.code LIMIT 1) f ON true
        WHERE NOT s.delisted AND (s.list_date IS NULL OR s.list_date <= ?)`, today, today, codesInPool, today, today, today, today).Scan(&ready).Error
	if err != nil {
		return nil, status.Error(codes.Internal, "读取行情进度失败，请检查数据库连接")
	}
	source, syncing := s.Runner.ProviderState()
	return &pb.GetSetupStatusResponse{
		TokenSource: source, Stocks: ready.Stocks, BarsStocks: ready.BarsStocks, FinancialStocks: ready.FinancialStocks,
		IndexDate: ready.IndexDate, CalendarDate: ready.CalendarDate, BarsDate: ready.BarsDate, BarsCurrent: ready.BarsCurrent,
		BasicsDate: ready.BasicsDate, Etfs: ready.Etfs, EtfTotal: int32(len(codesInPool)),
		HistoryYears: int32(s.Runner.Cfg.HistoryYears), Syncing: syncing,
	}, nil
}

func (s *Server) ConfigureTushare(ctx context.Context, req *pb.ConfigureTushareRequest) (*pb.ConfigureTushareResponse, error) {
	message, err := s.Runner.ConfigureTushare(ctx, req.Action, req.Token)
	if errors.Is(err, sync.ErrProviderBusy) || errors.Is(err, sync.ErrManagedToken) {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &pb.ConfigureTushareResponse{Message: message}, nil
}
