package sync

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

func TestPublicDataDoesNotAdvertiseTushare(t *testing.T) {
	r := &Runner{Src: adapter.NewSource(slog.Default(), 2, "auto", "", 0.5)}
	if r.BasicsAvailable() {
		t.Error("未配置 Token 时不应尝试每日指标")
	}
	if _, ok := r.Src.(adapter.DailyByDateSource); ok {
		t.Error("未配置 Token 时不应尝试按日补数")
	}
	if _, ok := r.Src.(adapter.TradeCalendarSource); ok {
		t.Error("空配置不应扩展未来日历")
	}
	if _, ok := r.Src.(adapter.RealtimeSource); !ok {
		t.Error("仍应支持实时行情")
	}
	if !r.BasicsAvailable() {
		if err := r.SyncBasicsDrip(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

type calendarBars struct {
	adapter.Source
	days []string
}

func (src *calendarBars) DailyByDate(_ context.Context, date string) ([]adapter.KlineRow, error) {
	src.days = append(src.days, date)
	var bars []adapter.KlineRow
	for _, code := range []string{"600001", "600002", "600003"} {
		bars = append(bars, adapter.KlineRow{Code: code, Date: date, Open: 10, High: 10, Low: 10, Close: 10, PreClose: 10})
	}
	return bars, nil
}

func TestDailyResumeAfterPartialPublicSync(t *testing.T) {
	r, _, now := newBasicsRunner(t)
	ctx := t.Context()
	*now = time.Date(2026, 12, 11, 18, 0, 0, 0, time.Local)
	// 使用连接私有临时表，让测试在有历史行情的库上也不会改动真实股票和日线。
	for _, sql := range []string{
		"CREATE TEMP TABLE stocks (LIKE public.stocks INCLUDING ALL) ON COMMIT DROP",
		"CREATE TEMP TABLE daily_bars (LIKE public.daily_bars INCLUDING ALL) ON COMMIT DROP",
		"CREATE TEMP TABLE trade_calendar (LIKE public.trade_calendar INCLUDING ALL) ON COMMIT DROP",
		"INSERT INTO stocks (code,list_date) VALUES ('600001','2000-01-01'),('600002','2000-01-01'),('600003','2000-01-01'),('600004','2027-01-01')",
		"INSERT INTO trade_calendar VALUES ('2026-12-09',true),('2026-12-10',true),('2026-12-11',true),('2026-12-14',true)",
		"INSERT INTO daily_bars (stock_code,trade_date,open,high,low,close) SELECT code,'2026-12-09',10,10,10,10 FROM stocks WHERE code!='600004'",
		"INSERT INTO daily_bars (stock_code,trade_date,open,high,low,close) VALUES ('600001','2026-12-11',10,10,10,10)",
	} {
		if err := r.DB.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	src := &calendarBars{}
	r.Src = src
	if err := r.DailyBarsIncremental(nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(src.days, ",") != "2026-12-10,2026-12-11" {
		t.Fatal("错误的起止日", src.days)
	}
	var rec database.SyncRun
	if err := r.DB.Order("id DESC").Where("kind='daily_bars_incremental'").First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Via  string
		Days int
	}
	if err := json.Unmarshal(rec.Detail, &detail); err != nil || detail.Via != "bars_by_date" || detail.Days != 2 {
		t.Fatal("增量任务没有显示按日子任务的实际统计", err, string(rec.Detail))
	}
	if err := r.DailyBarsIncremental(nil).Run(ctx); err != nil || len(src.days) != 2 {
		t.Fatal("行情已齐不应重复下载或请求未来交易日", err, src.days)
	}
}

type fixtureList struct {
	adapter.Source
	stocks []adapter.StockInfo
}

func (f fixtureList) ListStocks(context.Context) ([]adapter.StockInfo, error) { return f.stocks, nil }

func TestColdStartNeverCountsEmptyStocksAsSuccess(t *testing.T) {
	r, fake, _ := newBasicsRunner(t)
	ctx := context.Background()
	if err := r.DB.Exec("CREATE TEMP TABLE stocks (LIKE public.stocks INCLUDING ALL) ON COMMIT DROP").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB.Exec("INSERT INTO stocks(code) VALUES ('600519')").Error; err != nil {
		t.Fatal(err)
	}
	r.Src = fixtureList{}
	if err := r.StockList(true).Run(ctx); err == nil {
		t.Error("数据源返回空名单应报错")
	}
	var active int64
	if err := r.DB.Model(&database.Stock{}).Where("NOT delisted").Count(&active).Error; err != nil || active == 0 {
		t.Fatal("空名单不应将本地股票退市", err)
	}
	if err := r.DB.Exec("UPDATE stocks SET delisted=true").Error; err != nil {
		t.Fatal(err)
	}
	r.Src = fake
	if ran, err := r.SyncFinancialsIfStale(ctx, 30); ran || err != nil {
		t.Errorf("空库应等待股票列表，ran=%v err=%v", ran, err)
	}
	for _, task := range []Task{r.Financials(nil), r.DailyBarsIncremental(nil)} {
		if err := task.Run(ctx); err == nil || !strings.Contains(err.Error(), "股票列表") {
			t.Errorf("缺股票列表时应给出下一步，实际 %v", err)
		}
	}
	r.Src = fixtureList{stocks: []adapter.StockInfo{{Code: "600519", Market: 1, Name: "样本"}}}
	if err := r.StockList(true).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.DB.Exec("UPDATE stocks SET delisted=true WHERE code='600519'").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.StockList(true).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.DB.Model(&database.Stock{}).Where("code='600519' AND NOT delisted").Count(&active).Error; err != nil || active != 1 {
		t.Fatal("恢复正常的名单应解除误标", err)
	}
	if err := r.DB.Exec("UPDATE stocks SET industry='原行业' WHERE code='600519'").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB.Exec("INSERT INTO stocks(code) VALUES ('000001') ON CONFLICT (code) DO UPDATE SET delisted=false").Error; err != nil {
		t.Fatal(err)
	}
	r.Src = fixtureList{stocks: []adapter.StockInfo{
		{Code: "600519", Market: 1, Name: "新名称", Industry: "备用行业", Supplemental: true},
		{Code: "600001", Market: 1, Name: "新增股票", Industry: "备用行业", Supplemental: true},
	}}
	if err := r.StockList(true).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := r.DB.Raw("SELECT count(*) FROM stocks WHERE NOT delisted AND (code='000001' OR (code='600519' AND industry='原行业' AND name='新名称') OR (code='600001' AND industry='备用行业'))").Scan(&kept).Error; err != nil || kept != 3 {
		t.Fatal("备用名单不应覆盖原有行业或误判退市", err, kept)
	}
}

func TestTokenFileAndRestart(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	r, _, _ := newBasicsRunner(t)
	r.Cfg.TushareToken = ""
	if err := r.LoadSource(); err != nil {
		t.Fatal(err)
	}
	if source, _ := r.ProviderState(); source != "none" {
		t.Fatal("新实例未配置")
	}
	if err := writeToken("test-value-one"); err != nil {
		t.Fatal(err)
	}
	if err := writeToken("test-value-two"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("权限应仅允许文件属主读写")
	}
	if err := r.LoadSource(); err != nil || !r.BasicsAvailable() {
		t.Fatal("重启应加载保存的能力", err)
	}
	if source, _ := r.ProviderState(); source != "local" {
		t.Fatal("重启后来源错误")
	}
	if _, err := r.ConfigureTushare(ctx, "save", "TUSHARE_TOKEN=wrong"); err == nil {
		t.Fatal("不接受整行环境变量")
	}
	r.active = map[taskKey]*activeRun{{kind: "indexes"}: {id: 1}}
	if _, err := r.ConfigureTushare(ctx, "clear", ""); !errors.Is(err, ErrProviderBusy) {
		t.Fatal("同步中不可更换数据源")
	}
	r.active = nil
	r.Cfg.TushareToken = "environment-value"
	if err := r.LoadSource(); err != nil {
		t.Fatal(err)
	}
	if source, _ := r.ProviderState(); source != "environment" {
		t.Fatal("显式环境变量应优先")
	}
	if _, err := r.ConfigureTushare(ctx, "clear", ""); !errors.Is(err, ErrManagedToken) {
		t.Fatal("不能从网页覆盖环境变量")
	}
	if b, err := os.ReadFile(tokenPath); err != nil || string(b) != "test-value-two" {
		t.Error("旧设置意外覆盖")
	}
	r.Cfg.TushareToken = ""
	if err := r.LoadSource(); err != nil {
		t.Fatal(err)
	}
	if err := r.PrepareService(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ConfigureTushare(ctx, "clear", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) || r.BasicsAvailable() {
		t.Error("移除后应恢复公开数据源")
	}
	if err := r.LoadSource(); err != nil {
		t.Fatal(err)
	}
	if source, _ := r.ProviderState(); source != "none" {
		t.Error("重启后凭证不应复现")
	}
}
