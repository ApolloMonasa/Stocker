package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
	"stocker/backend/pkg/database"
	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/serviceauth"
)

// 真实网关编排与数据库，外部服务只接受预期调用，子任务编号故意不连续。
type setupFixture struct {
	mdpb.MarketDataServiceClient
	data             mdpb.GetSetupStatusResponse
	calls            []string
	fail             string
	id               int64
	actor            string
	unavailableAfter string
}

func (f *setupFixture) GetSetupStatus(context.Context, *mdpb.GetSetupStatusRequest, ...grpc.CallOption) (*mdpb.GetSetupStatusResponse, error) {
	if n := len(f.calls); n > 0 && f.calls[n-1] == f.unavailableAfter {
		return nil, fmt.Errorf("行情服务暂不可用")
	}
	return &f.data, nil
}
func (f *setupFixture) trigger(ctx context.Context, kind string) (*mdpb.SyncTriggerResponse, error) {
	f.actor = serviceauth.Actor(ctx)
	f.calls = append(f.calls, kind)
	f.id += 42
	return &mdpb.SyncTriggerResponse{RunId: f.id}, nil
}
func (f *setupFixture) SyncStockList(ctx context.Context, _ *mdpb.SyncStockListRequest, _ ...grpc.CallOption) (*mdpb.SyncTriggerResponse, error) {
	return f.trigger(ctx, "stock_list")
}
func (f *setupFixture) SyncIndexes(ctx context.Context, _ *mdpb.SyncIndexesRequest, _ ...grpc.CallOption) (*mdpb.SyncTriggerResponse, error) {
	return f.trigger(ctx, "indexes")
}
func (f *setupFixture) SyncDailyBars(ctx context.Context, req *mdpb.SyncDailyBarsRequest, _ ...grpc.CallOption) (*mdpb.SyncTriggerResponse, error) {
	if req.Mode != mdpb.SyncDailyBarsRequest_MODE_INCREMENTAL {
		return nil, fmt.Errorf("预期增量同步")
	}
	return f.trigger(ctx, "incremental")
}
func (f *setupFixture) SyncFinancials(ctx context.Context, _ *mdpb.SyncFinancialsRequest, _ ...grpc.CallOption) (*mdpb.SyncTriggerResponse, error) {
	return f.trigger(ctx, "financials")
}
func (f *setupFixture) SyncBasics(ctx context.Context, _ *mdpb.SyncBasicsRequest, _ ...grpc.CallOption) (*mdpb.SyncTriggerResponse, error) {
	return f.trigger(ctx, "basics")
}
func (f *setupFixture) GetSyncRuns(_ context.Context, req *mdpb.GetSyncRunsRequest, _ ...grpc.CallOption) (*mdpb.GetSyncRunsResponse, error) {
	if req.RunId != f.id {
		return nil, fmt.Errorf("必须按本次子任务编号查询")
	}
	kind := f.calls[len(f.calls)-1]
	run := &mdpb.SyncRun{Id: f.id, Kind: kind, Status: "success"}
	today := time.Now().Format(time.DateOnly)
	if f.fail == kind {
		run.Status = "failed"
		run.Detail = `{"error":"测试数据源暂不可用"}`
	} else {
		switch kind {
		case "stock_list":
			f.data.Stocks = 100
		case "indexes":
			f.data.IndexDate = today
			f.data.CalendarDate = today
			f.data.Etfs = 40
			f.data.EtfTotal = 40
		case "incremental":
			f.data.BarsDate = today
			f.data.BarsStocks = 100
			f.data.BarsCurrent = 100
		case "financials":
			f.data.FinancialStocks = 98
		case "basics":
			f.data.BasicsDate = today
		}
	}
	return &mdpb.GetSyncRunsResponse{Runs: []*mdpb.SyncRun{run}}, nil
}

type setupStrategy struct {
	stpb.StrategyServiceClient
	md *setupFixture
}
type listedStrategy struct {
	stpb.StrategyServiceClient
}

func (listedStrategy) RunStrategy(context.Context, *stpb.RunStrategyRequest, ...grpc.CallOption) (*stpb.RunStrategyResponse, error) {
	return &stpb.RunStrategyResponse{RunId: 99, Week: "2026-W50", Recommended: 10, Message: "已按上周 2026-12-11 收盘行情补算，推荐 10 只"}, nil
}

func TestInitializationLinksTheGeneratedWeek(t *testing.T) {
	s := &setupController{cl: &Clients{ST: listedStrategy{}}}
	step := setupStep{Kind: "recommendations"}
	s.recommend(t.Context(), &step)
	if step.Status != "success" || step.Week != "2026-W50" || step.RunID != 99 || !strings.Contains(step.Message, "上周 2026-12-11") {
		t.Fatal("查看推荐入口应保留策略返回的周次和编号", step)
	}
}

func (f setupStrategy) RunStrategy(_ context.Context, req *stpb.RunStrategyRequest, _ ...grpc.CallOption) (*stpb.RunStrategyResponse, error) {
	if req.StrategyCode != "multi_factor" {
		return nil, fmt.Errorf("初始化应只请求默认策略")
	}
	f.md.calls = append(f.md.calls, "recommendations")
	return &stpb.RunStrategyResponse{Message: "等待本周最后一个交易日收盘"}, nil
}

func setupTestService(t *testing.T) (*setupController, *setupFixture) {
	t.Helper()
	dsn := os.Getenv("STOCKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要 PostgreSQL 验收库")
	}
	log := slog.Default()
	db, err := database.Open(t.Context(), log, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(t.Context(), log, db); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	t.Cleanup(func() { tx.Rollback() })
	if err := tx.Exec("SET LOCAL lock_timeout='5s'").Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("DELETE FROM initialization_runs").Error; err != nil {
		t.Fatal(err)
	}
	f := &setupFixture{}
	f.data.TokenSource = "none"
	return &setupController{cl: &Clients{MD: f, ST: setupStrategy{md: f}}, db: tx, log: log}, f
}

func TestInitializationRetriesAndPermissions(t *testing.T) {
	s, f := setupTestService(t)
	ctx := serviceauth.WithUser(t.Context(), 37)
	run := func(want string, calls ...string) *initializationRun {
		t.Helper()
		prev, err := s.latest(ctx)
		if err != nil {
			t.Fatal(err)
		}
		next := newInitialization()
		if err := s.db.Create(next).Error; err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		s.initialize(ctx, next, prev)
		actual, err := s.latest(ctx)
		if err != nil || actual == nil || actual.ID != next.ID || actual.FinishedAt == nil || actual.Status != want || !slices.Equal(calls, f.calls) || f.actor != "37" {
			t.Fatalf("初始化结果 %v, 调用 %v, err=%v", actual, f.calls, err)
		}
		return actual
	}
	f.fail = "stock_list"
	noList := run("failed", "stock_list", "indexes")
	if noList.Steps[0].Status != "failed" || noList.Steps[2].Status != "success" || noList.Steps[3].Status != "skipped" {
		t.Fatal("股票列表不可用时仍应准备指数与 ETF，跳过依赖列表的任务")
	}
	f.fail = "financials"
	failed := run("failed", "stock_list", "incremental", "financials")
	if failed.Steps[4].Status != "failed" || failed.Steps[4].RunID != f.id {
		t.Fatal("失败步骤应保留原任务编号")
	}
	f.fail = ""
	pub := run("success", "financials", "recommendations")
	if pub.Steps[5].Status != "skipped" || pub.Steps[6].Status != "waiting" || !strings.Contains(pub.Steps[6].Message, "收盘") {
		t.Fatal("未配置时应跳过每日指标，并保留策略服务的等待原因")
	}
	f.data.TokenSource = "local"
	f.fail = "basics"
	partial := run("partial", "basics", "recommendations")
	if partial.Steps[5].Status != "warning" {
		t.Fatal("每日指标权限受限不应中止推荐")
	}
	f.fail = ""
	run("success", "basics", "recommendations")
	run("success", "recommendations")
	f.data.BarsCurrent = 1
	run("success", "incremental", "recommendations")
	f.data.BasicsDate = ""
	f.unavailableAfter = "basics"
	lost := run("failed", "basics")
	if lost.Steps[5].Status != "failed" || !strings.Contains(lost.Steps[5].Message, "核对入库") {
		t.Fatal("可选步骤执行后无法确认服务状态也应中止，提示恢复后继续")
	}
}

func TestInitializationReuseAndRestart(t *testing.T) {
	s, _ := setupTestService(t)
	run := newInitialization()
	run.Steps[0].Status = "running"
	if err := s.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/admin/initialize", nil)
	s.start(c)
	var result struct {
		ID int64 `json:"run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 202 || result.ID != run.ID {
		t.Fatal("重复点击未复用运行记录", err, w.Code)
	}
	if err := RecoverInitialization(s.db); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.latest(t.Context())
	if err != nil || resumed == nil || resumed.Status != "interrupted" || resumed.Steps[0].Status != "interrupted" {
		t.Fatal("重启后不能一直显示运行中", err)
	}
}
