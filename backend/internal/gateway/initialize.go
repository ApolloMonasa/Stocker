package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/status"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
)

type syncSummary struct {
	Error         string `json:"error"`
	Message       string `json:"message"`
	ETFError      string `json:"etf_error"`
	ETFBars       *int   `json:"etf_bars"`
	CalendarError string `json:"calendar_error"`
	Failed        int    `json:"failed"`
	FactorFailed  int    `json:"factor_failed"`
	Processed     int    `json:"processed"`
	Total         int    `json:"total"`
	Unit          string `json:"unit"`
}

func (run *initializationRun) unfinished(kind string) bool {
	if run != nil {
		for _, step := range run.Steps {
			if step.Kind == kind {
				return step.Status == "failed" || step.Status == "warning" || step.Status == "interrupted" || step.Status == "running"
			}
		}
	}
	return false
}

// 以实际入库的行情为准。停牌、新股和暂无财报的股票不应导致每次都全量重抓。
func available(kind string, d *mdpb.GetSetupStatusResponse) bool {
	switch kind {
	case "stock_list":
		return d.Stocks > 0
	case "indexes":
		return d.IndexDate != "" && d.CalendarDate != "" && d.IndexDate >= time.Now().AddDate(0, 0, -7).Format(time.DateOnly)
	case "etf":
		return d.EtfTotal > 0 && d.Etfs == d.EtfTotal
	case "incremental":
		return d.Stocks > 0 && d.IndexDate != "" && d.BarsCurrent*10 >= d.Stocks*9
	case "financials":
		return d.Stocks > 0 && d.FinancialStocks*10 >= d.Stocks*9
	case "basics":
		return d.BasicsDate != "" && d.BasicsDate >= d.CalendarDate
	}
	return false
}

func (s *setupController) initialize(ctx context.Context, run, previous *initializationRun) {
	outcome := "success"
	defer func() {
		if recover() != nil {
			s.log.Error("初始化异常终止", "run_id", run.ID)
			outcome = "failed"
		}
		for i := range run.Steps {
			step := &run.Steps[i]
			if step.Status == "running" {
				step.Status = "failed"
				step.Message = "任务中断，请继续初始化"
			}
			if step.Status == "failed" {
				outcome = "failed"
			} else if step.Status == "warning" && outcome == "success" {
				outcome = "partial"
			}
		}
		now := time.Now()
		run.FinishedAt = &now
		run.Status = outcome
		if err := s.save(run); err != nil {
			s.log.Error("无法保存初始化结果", "run_id", run.ID, "error", err)
		}
	}()
	data, err := s.readiness(ctx)
	if err != nil {
		run.Steps[0].Status = "failed"
		run.Steps[0].Message = "无法连接行情服务，请在服务恢复后继续初始化"
		outcome = "failed"
		return
	}
	var indexResult syncSummary
	listFailed := false
	for i := range run.Steps {
		step := &run.Steps[i]
		kind := step.Kind
		switch {
		case listFailed && kind != "indexes" && kind != "etf":
			step.Status, step.Message = "skipped", "等待股票列表同步成功后再继续"
			continue
		case kind == "basics" && data.TokenSource == "none":
			step.Status, step.Message = "skipped", "未配置 Tushare，已跳过每日指标。需要时可配置后单独补充"
			continue
		case kind == "etf" && indexResult.ETFError != "":
			// 指数任务刚尝试过 ETF，限流时不要立刻再次请求。
			step.Status, step.Message = "warning", indexResult.ETFError
			continue
		case kind == "etf" && indexResult.ETFBars != nil:
			// 即使上一次 ETF 步骤失败，只要本次指数任务已经带着同步过，就直接核对入库结果。
			finishSyncStep(step, data, syncSummary{})
			continue
		case available(kind, data) && !previous.unfinished(kind):
			step.Status, step.Message = "success", "已有数据，无需重复下载"
			continue
		}
		step.Status = "running"
		if err := s.save(run); err != nil {
			outcome = "failed"
			return
		}
		if kind == "recommendations" {
			s.recommend(ctx, step)
		} else {
			var result syncSummary
			result, err = s.syncStep(ctx, run, step)
			if err != nil {
				step.Status, step.Message = "failed", status.Convert(err).Message()
				// ETF 和每日指标都是可选步骤，不能阻止其他策略获得基础数据。
				if kind == "etf" || kind == "basics" {
					step.Status = "warning"
				}
			} else {
				data, err = s.readiness(ctx)
				if err != nil {
					step.Status, step.Message = "failed", "暂时无法核对入库结果，请在行情服务恢复后继续初始化"
					outcome = "failed"
					return
				}
				if kind == "indexes" {
					indexResult = result
				}
				finishSyncStep(step, data, result)
			}
		}
		if step.Status == "failed" {
			outcome = "failed"
			// 股票列表失败不应卡住两个可独立使用的数据集。继续准备指数、日历和 ETF。
			if kind == "stock_list" {
				listFailed = true
				continue
			}
			return
		}
	}
}

func finishSyncStep(step *setupStep, d *mdpb.GetSetupStatusResponse, result syncSummary) {
	step.Status, step.Message = "success", ""
	switch step.Kind {
	case "stock_list":
		step.Message = fmt.Sprintf("%d 只股票", d.Stocks)
		if result.Message != "" {
			step.Message += "。" + result.Message
		}
		if d.Stocks == 0 {
			step.Status, step.Message = "failed", "股票列表仍为空，请检查公开接口或配置 Tushare 后重试"
		}
	case "indexes":
		step.Message = "指数行情截至 " + d.IndexDate
		if d.IndexDate == "" || d.CalendarDate == "" {
			step.Status, step.Message = "failed", "指数或交易日历仍为空，请稍后重试"
		} else if result.CalendarError != "" {
			step.Status, step.Message = "warning", "已有指数行情，未来交易日历未能延伸。"+result.CalendarError
		}
	case "etf":
		step.Message = fmt.Sprintf("已获取 %d / %d 只 ETF", d.Etfs, d.EtfTotal)
		if !available("etf", d) {
			step.Status = "warning"
		}
	case "incremental":
		step.Message = fmt.Sprintf("%d 只股票有日线，最新至 %s", d.BarsStocks, d.BarsDate)
		if d.BarsStocks == 0 || d.BarsStocks*10 < d.Stocks*9 {
			step.Status, step.Message = "failed", fmt.Sprintf("仅 %d / %d 只股票有日线，请检查数据源后继续初始化", d.BarsStocks, d.Stocks)
		} else if !available("incremental", d) {
			step.Status, step.Message = "warning", fmt.Sprintf("仅 %d / %d 只股票的行情已更新至 %s，可稍后补充增量", d.BarsCurrent, d.Stocks, d.IndexDate)
		}
	case "financials":
		step.Message = fmt.Sprintf("%d 只股票有财报", d.FinancialStocks)
		if d.FinancialStocks == 0 {
			step.Status, step.Message = "failed", "财务数据仍为空，请稍后重试"
		} else if !available("financials", d) {
			step.Status = "warning"
		}
	case "basics":
		step.Message = result.Message
		if !available("basics", d) {
			step.Status = "waiting"
			if step.Message == "" {
				step.Message = "等待数据发布或接口额度恢复，服务运行时会定时续补"
			}
		}
	}
	if step.Status == "success" && (result.Failed > 0 || result.FactorFailed > 0) {
		step.Status = "warning"
		step.Message += fmt.Sprintf("，%d 只下载失败，%d 只复权失败，可稍后重试", result.Failed, result.FactorFailed)
	}
}

func (s *setupController) recommend(ctx context.Context, step *setupStep) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := s.cl.ST.RunStrategy(ctx, &stpb.RunStrategyRequest{StrategyCode: "multi_factor"})
	if err != nil {
		step.Status, step.Message = "warning", status.Convert(err).Message()
		return
	}
	step.RunID = res.RunId
	if res.Recommended == 0 {
		step.Status, step.Message = "waiting", res.Message
		if step.Message == "" {
			step.Message = "本期暂无符合条件的股票，可先查看回测"
		}
		return
	}
	step.Week = res.Week
	step.Status, step.Message = "success", fmt.Sprintf("%s · 多因子等权 %d 只", res.Week, res.Recommended)
	if res.Message != "" {
		step.Message = fmt.Sprintf("%s · 多因子等权 · %s", res.Week, res.Message)
	}
}

// 始终按确切的子任务编号等待，避免定时任务或其他账号挤掉最近记录后跑错下一步。
func (s *setupController) syncStep(ctx context.Context, run *initializationRun, step *setupStep) (syncSummary, error) {
	var summary syncSummary
	triggerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	resp, err := startSync(triggerCtx, s.cl, step.Kind, "", "", 0)
	cancel()
	if err != nil {
		return summary, err
	}
	if resp.RunId == 0 {
		if step.Kind == "basics" && resp.Message != "" {
			summary.Message = resp.Message
			return summary, nil
		}
		return summary, errors.New("未取得同步任务编号，请稍后重试")
	}
	step.RunID = resp.RunId
	step.Message = resp.Message
	if err := s.save(run); err != nil {
		return summary, errors.New("无法记录初始化步骤，请稍后继续")
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		pollCtx, stop := context.WithTimeout(ctx, 15*time.Second)
		res, err := s.cl.MD.GetSyncRuns(pollCtx, &mdpb.GetSyncRunsRequest{RunId: resp.RunId, Limit: 1})
		stop()
		if err != nil {
			return summary, errors.New("行情服务连接中断，请在恢复后继续初始化")
		}
		if len(res.Runs) != 1 || res.Runs[0].Id != resp.RunId {
			return summary, errors.New("找不到对应的同步记录，请重试")
		}
		child := res.Runs[0]
		summary = syncSummary{}
		if child.Detail != "" {
			_ = json.Unmarshal([]byte(child.Detail), &summary)
		}
		switch child.Status {
		case "success":
			return summary, nil
		case "running":
			if summary.Total > 0 {
				message := fmt.Sprintf("已处理 %d / %d %s", summary.Processed, summary.Total, summary.Unit)
				if step.Message != message {
					step.Message = message
					if err := s.save(run); err != nil {
						return summary, errors.New("无法更新初始化进度，请稍后继续")
					}
				}
			}
		default:
			if summary.Error == "" {
				summary.Error = "同步任务未完成，请重试"
			}
			return summary, errors.New(summary.Error)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return summary, ctx.Err()
		}
	}
}
