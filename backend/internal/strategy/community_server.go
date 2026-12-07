package strategy

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/etfs"
	pb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/quota"
)

// 社区策略相关的 gRPC 接口：策略注册表、ETF 策略详情、网格计划、涨停监测。

// strategyInfo 把 strategies 表的一行 + 代码内注册表拼成对外的策略信息。
func (s *Server) strategyInfo(ctx context.Context, st database.Strategy, hasBasics bool) *pb.StrategyInfo {
	def := StockStrategyByCode(st.Code)
	// basics_ready 默认为 true：不依赖每日指标的策略（多因子、机器学习、ETF、事件类）所需数据一直是齐的，
	// 页面据此决定「运行策略」里能不能选；只有依赖每日指标的社区策略才在下面按截面是否入库改写。
	// 漏掉这一初值时，机器学习策略会在弹窗里被置灰。
	info := &pb.StrategyInfo{
		Code: st.Code, Name: st.Name, Kind: st.Kind, Category: st.Category,
		CategoryLabel: CategoryLabel[st.Category], Description: st.Description, Source: st.Source,
		Rule: st.Rule, Risk: st.Risk, Rebalance: st.Rebalance, Enabled: st.Enabled, BasicsReady: true,
	}
	if st.Kind == "stock" {
		if IsMLStrategy(st.Code) {
			info.Scheduled = false
		} else if def != nil {
			info.Scheduled = def.Scheduled
			info.NeedsBasics = def.NeedsBasics
			info.BasicsReady = !def.NeedsBasics || hasBasics
			for _, m := range def.Metrics {
				info.Metrics = append(info.Metrics, &pb.MetricDef{Key: m.Key, Label: m.Label, Unit: m.Unit})
			}
			info.Primary = def.Primary
		} else {
			info.Scheduled = true // multi_factor：自始随定时任务运行
		}
		var lastWeek string
		s.DB.WithContext(ctx).Model(&database.Recommendation{}).
			Where("strategy_id = ?", st.ID).Order("week DESC").Limit(1).Pluck("week", &lastWeek)
		var n int64
		if lastWeek != "" {
			s.DB.WithContext(ctx).Model(&database.Recommendation{}).
				Where("strategy_id = ? AND week = ?", st.ID, lastWeek).Count(&n)
		}
		info.LastWeek, info.LastCount = lastWeek, int32(n)
	}
	return info
}

// etfSignalToPB ETF 目标持仓 → proto（标的按权重降序）。
func etfSignalToPB(sig etfTarget, date string) *pb.EtfSignal {
	out := &pb.EtfSignal{Date: date, Kind: sig.Kind, Note: sig.Note, Metrics: sig.Metrics}
	for code, w := range sig.Weights {
		if w > 0 {
			out.Assets = append(out.Assets, &pb.EtfHolding{Code: code, Name: etfs.Name(code), Weight: w})
		}
	}
	sort.Slice(out.Assets, func(i, j int) bool { return out.Assets[i].Weight > out.Assets[j].Weight })
	if out.Metrics == nil {
		out.Metrics = map[string]float64{}
	}
	return out
}

// sanAll 把一组数值里的 NaN / Inf 归零（proto 的 JSON 装不下）。
func sanAll(xs []float64) []float64 {
	out := make([]float64, 0, len(xs))
	for _, x := range xs {
		out = append(out, finite(x))
	}
	return out
}

func summaryOf(res *BacktestResult, start, end string) *pb.BacktestSummary {
	if res == nil {
		return nil
	}
	san := func(f float64) float64 {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return f
	}
	return &pb.BacktestSummary{
		Ok: res.OK, Message: res.Message, StartDate: start, EndDate: end,
		TotalReturn: san(res.TotalReturn), AnnualReturn: san(res.AnnualReturn),
		MaxDrawdown: san(res.MaxDrawdown), WinRate: san(res.WinRate),
		BenchmarkReturn: san(res.BenchmarkReturn), Sharpe: san(res.Sharpe),
		PhaseReturns: sanAll(res.PhaseReturns),
	}
}

// ListStrategies 策略注册表。ETF 类附带当前信号与近一年回测概览（秒级）；
// 选股类的回测较慢，由「策略回测」页按需运行。
func (s *Server) ListStrategies(ctx context.Context, _ *pb.ListStrategiesRequest) (*pb.ListStrategiesResponse, error) {
	var sts []database.Strategy
	if err := s.DB.WithContext(ctx).Order("id ASC").Find(&sts).Error; err != nil {
		return nil, err
	}
	var n int64
	if err := s.DB.WithContext(ctx).Model(&database.StockBasic{}).Count(&n).Error; err != nil {
		return nil, err
	}
	end := time.Now().Format("2006-01-02")
	out := &pb.ListStrategiesResponse{Basics: s.basicsStatus(ctx)}
	for _, st := range sts {
		info := s.strategyInfo(ctx, st, n > 0)
		if def := EtfStrategyByCode(st.Code); def != nil {
			sig, date, err := s.EtfSignalNow(ctx, st.Code)
			if err == nil {
				info.Signal = etfSignalToPB(sig, date)
				start := dateMinusDays(end, 365)
				if res, _, _, err := s.etfBacktestFull(ctx, def, BacktestParams{StartDate: start, EndDate: end, FeeBps: s.Cfg.FeeBps}); err == nil {
					info.BacktestYear = summaryOf(res, start, end)
				}
			} else {
				info.BacktestYear = &pb.BacktestSummary{Ok: false, Message: err.Error()}
			}
		}
		out.Strategies = append(out.Strategies, info)
	}
	return out, nil
}

// basicsStatus 每日指标的覆盖进度与接口额度：页面据此说明"为什么红利类策略要等"以及"补到哪了"。
func (s *Server) basicsStatus(ctx context.Context) *pb.BasicsStatus {
	st := &pb.BasicsStatus{}
	prog, err := database.LoadBasicsProgress(ctx, s.DB, "", time.Now())
	if err != nil {
		return st
	}
	st.Latest, st.Snapshots, st.Candidates, st.Have = prog.Latest, int32(prog.Snapshots), int32(prog.Candidates), int32(prog.Have)
	now := time.Now()
	calls, err := database.BasicsCalls(ctx, s.DB, now)
	if err != nil {
		return st
	}
	lim := s.Cfg.BasicsQuota()
	st.RecentCalls, st.MaxPerDay = int32(len(calls)), int32(lim.MaxPerDay)
	if wait, _, err := database.BasicsGate(ctx, s.DB, now, lim, 0); err == nil && wait > 0 {
		st.NextCallAt = quota.NextCallText(now, wait)
	}
	return st
}

// GetEtfStrategy ETF 策略详情：当前目标 + 区间回测 + 目标变化记录（网格策略附带网格计划）。
func (s *Server) GetEtfStrategy(ctx context.Context, req *pb.GetEtfStrategyRequest) (*pb.GetEtfStrategyResponse, error) {
	def := EtfStrategyByCode(req.GetCode())
	if def == nil {
		return nil, fmt.Errorf("未知 ETF 策略: %s", req.GetCode())
	}
	end := req.GetEndDate()
	if end == "" {
		end = time.Now().Format("2006-01-02")
	}
	start := req.GetStartDate()
	if start == "" {
		start = dateMinusDays(end, 365)
	}
	var st database.Strategy
	if err := s.DB.WithContext(ctx).Where("code = ?", def.Code).First(&st).Error; err != nil {
		return nil, err
	}
	var n int64
	_ = s.DB.WithContext(ctx).Model(&database.StockBasic{}).Count(&n).Error
	out := &pb.GetEtfStrategyResponse{Strategy: s.strategyInfo(ctx, st, n > 0)}

	sig, date, err := s.EtfSignalNow(ctx, def.Code)
	if err != nil {
		return nil, err
	}
	out.Signal = etfSignalToPB(sig, date)

	res, switches, _, err := s.etfBacktestFull(ctx, def, BacktestParams{StartDate: start, EndDate: end, FeeBps: s.Cfg.FeeBps})
	if err != nil {
		return nil, err
	}
	out.Backtest = backtestToPB(res)          // 数值已净化（NaN 不能序列化成 JSON）
	for i := len(switches) - 1; i >= 0; i-- { // 最近的在前
		sw := switches[i]
		out.Switches = append(out.Switches, &pb.EtfSwitch{Date: sw.Date, Target: etfSignalToPB(sw.Target, sw.Date)})
	}
	if def.kind == etfKindGrid {
		plan, err := s.GridPlanNow(ctx, def.Code, defaultGridBudget, 0)
		if err != nil {
			return nil, err
		}
		out.GridPlan = gridPlanToPB(plan)
	}
	return out, nil
}

// gridPlanToPB 网格计划 → proto（各档按价格从高到低）。
func gridPlanToPB(p *GridPlan) *pb.GridPlan {
	out := &pb.GridPlan{
		Code: p.Code, Name: etfs.Name(p.Code), AnchorDate: p.AnchorDate, AnchorPrice: p.AnchorPrice,
		BasePrice: p.BasePrice, StepPct: p.StepPct, BasePct: p.BasePct, UnitAmount: p.UnitAmount,
		PositionPct: p.PositionPct, Nav: p.Nav, NextBuyPrice: p.NextBuyPrice, NextSellPrice: p.NextSellPrice,
		Buys: int32(p.Buys), Sells: int32(p.Sells),
	}
	levels := append([]GridLevel(nil), p.Levels...)
	sort.SliceStable(levels, func(i, j int) bool { return levels[i].Price > levels[j].Price })
	for _, lv := range levels {
		out.Levels = append(out.Levels, &pb.GridLevel{Side: lv.Side, Price: lv.Price, Shares: lv.Shares, Amount: lv.Amount})
	}
	return out
}

// GetGridPlan 网格计划。
func (s *Server) GetGridPlan(ctx context.Context, req *pb.GetGridPlanRequest) (*pb.GetGridPlanResponse, error) {
	plan, err := s.GridPlanNow(ctx, req.GetCode(), req.GetBudget(), int(req.GetAnchorDays()))
	if err != nil {
		return nil, err
	}
	return &pb.GetGridPlanResponse{Plan: gridPlanToPB(plan)}, nil
}

// GetLimitUps 某日收盘封板名单（按连板数、成交额倒序）。
func (s *Server) GetLimitUps(ctx context.Context, req *pb.GetLimitUpsRequest) (*pb.GetLimitUpsResponse, error) {
	items, date, err := s.LimitUps(ctx, req.GetDate())
	if err != nil {
		return nil, err
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Streak != items[j].Streak {
			return items[i].Streak > items[j].Streak
		}
		return items[i].Amount > items[j].Amount
	})
	out := &pb.GetLimitUpsResponse{Date: date}
	for _, it := range items {
		out.Items = append(out.Items, &pb.LimitUpItem{
			Code: it.Code, Name: it.Name, Industry: it.Industry, Close: it.Close, PrevClose: it.PrevClose,
			PctChg: it.PctChg, LimitPct: it.LimitPct, Streak: int32(it.Streak), Kind: it.Kind, Amount: it.Amount,
		})
	}
	for _, v := range limitUpVariants {
		out.Variants = append(out.Variants, &pb.LimitUpVariant{Code: v.Code, Name: v.Name, Rule: v.Rule})
	}
	return out, nil
}

// RunLimitUpBacktest 打板「次日开盘买」可执行口径回测。
func (s *Server) RunLimitUpBacktest(ctx context.Context, req *pb.RunLimitUpBacktestRequest) (*pb.RunLimitUpBacktestResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res, err := s.LimitUpBacktestNow(ctx, req.GetVariant(), req.GetStartDate(), req.GetEndDate(), 0)
	if err != nil {
		return nil, err
	}
	san := func(f float64) float64 {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return f
	}
	out := &pb.RunLimitUpBacktestResponse{
		Ok: res.OK, Message: res.Message, Variant: req.GetVariant(),
		Trades: int32(res.Trades), Days: int32(res.Days), AvgRet: san(res.AvgRet), WinRate: san(res.WinRate),
		TotalReturn: san(res.TotalReturn), AnnualReturn: san(res.AnnualReturn), MaxDrawdown: san(res.MaxDrawdown),
		BenchmarkReturn: san(res.BenchmarkReturn), Sharpe: san(res.Sharpe),
		SkippedBuy: int32(res.SkippedBuy), SkippedSell: int32(res.SkippedSell),
	}
	for _, p := range res.Curve {
		out.EquityCurve = append(out.EquityCurve, &pb.EquityPoint{Date: p.Date, Strategy: p.Strategy, Benchmark: p.Benchmark})
	}
	return out, nil
}
