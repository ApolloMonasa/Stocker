package strategy

import (
	"context"
	"strings"
	"testing"
	"time"

	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	pb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/quota"
)

// near 两个等待时间是否一致（库里存的时间戳只到微秒）。
func near(a, b time.Duration) bool {
	d := a - b
	return d > -time.Millisecond && d < time.Millisecond
}

// 策略列表里的"能不能运行"：不依赖每日指标的策略（多因子、机器学习、ETF、事件类）所需数据一直是齐的，
// basics_ready 必须为 true——页面据此决定「运行策略」弹窗里能不能选；只有依赖每日指标的社区策略才看截面有没有入库。
// （漏掉初值时机器学习策略在弹窗里被置灰。）未设置 STOCKER_TEST_DATABASE_URL 时跳过。
func TestListStrategiesBasicsReady(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	tx := s.DB
	ctx := context.Background()
	tx.Where("1 = 1").Delete(&database.StockBasic{})
	tx.Where("1 = 1").Delete(&database.ApiBackoff{})
	tx.Where("1 = 1").Delete(&database.ApiCall{})
	// 策略在服务启动时登记进库（EnsureStrategies）；迁移只写入最早的三个内置策略，社区 / ETF / 事件类要等启动时才登记，
	// 所以空库（CI、新装的机器）上先登记一遍。已登记全时跳过：upsert 会在事务里锁住这些行。
	var registered int64
	tx.Model(&database.Strategy{}).Where("code = ?", EventLimitUpCode).Count(&registered)
	if registered == 0 {
		if err := s.EnsureStrategies(ctx); err != nil {
			t.Fatal(err)
		}
	}

	res, err := s.ListStrategies(ctx, &pb.ListStrategiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, info := range res.Strategies {
		def := StockStrategyByCode(info.Code)
		want := def == nil || !def.NeedsBasics
		seen[info.Code] = true
		if info.BasicsReady != want {
			t.Errorf("%s：没有截面时 basics_ready 应为 %v，实际 %v", info.Code, want, info.BasicsReady)
		}
	}
	// 覆盖面：依赖每日指标的四个社区策略，与不依赖的几类都要出现在列表里
	for _, code := range []string{"multi_factor", "logreg", "gbdt", "low_vol", "div_lowvol", "high_div", "small_cap", "high_growth", "etf_erba", "limit_up"} {
		if !seen[code] {
			t.Errorf("策略列表里缺少 %s", code)
		}
	}

	// 额度：窗口内 6 笔（被拒的调用也记账），最早的一笔过期后仍然到顶——要等第 2 早的那笔满 24 小时
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	ledger := []time.Duration{10 * time.Hour, 10*time.Hour - time.Second, 5 * time.Hour, 90 * time.Minute, time.Hour, 30 * time.Minute}
	for _, d := range ledger {
		if err := tx.Create(&database.ApiCall{ApiName: database.BasicsAPI, CalledAt: ago(d)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	lim := quota.DefaultLimits()
	wait, reason, err := database.BasicsGate(ctx, tx, now, lim, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := ago(10*time.Hour - time.Second).Add(quota.Window).Sub(now); !near(wait, want) {
		t.Fatalf("6 笔应等第 2 早的那笔满 24 小时（%v），实际 %v（%q）", want, wait, reason)
	}
	// 补历史要为最新截面预留 1 次：窗口内只能留 3 笔，等第 3 早的那笔（5 小时前）
	wantReserve := ago(5 * time.Hour).Add(quota.Window).Sub(now)
	if wait, _, err = database.BasicsGate(ctx, tx, now, lim, 1); err != nil || !near(wait, wantReserve) {
		t.Fatalf("预留 1 次应等 %v，实际 %v（%v）", wantReserve, wait, err)
	}
	// 被限频后记下的退避期限优先于额度
	if err := tx.Create(&database.ApiBackoff{ApiName: database.BasicsAPI, Until: now.Add(3 * time.Hour), Reason: "Tushare 限频：每小时 1 次"}).Error; err != nil {
		t.Fatal(err)
	}
	if wait, reason, err = database.BasicsGate(ctx, tx, now, lim, 0); err != nil || !near(wait, 3*time.Hour) || reason != "Tushare 限频：每小时 1 次" {
		t.Fatalf("退避期限内应以退避为准: %v %q %v", wait, reason, err)
	}

	// 有截面之后，依赖每日指标的策略也就可以运行了
	tx.Where("1 = 1").Delete(&database.ApiBackoff{})
	tx.Where("1 = 1").Delete(&database.ApiCall{})
	if err := tx.Create(&database.StockBasic{StockCode: "600000", TradeDate: "2026-12-04", CircMV: 1e10, DVRatio: 2}).Error; err != nil {
		t.Fatal(err)
	}
	res, err = s.ListStrategies(ctx, &pb.ListStrategiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range res.Strategies {
		if !info.BasicsReady {
			t.Errorf("%s：已有截面，basics_ready 应为 true", info.Code)
		}
	}
}

// 缺少每日指标时的提示按有没有配置 token 区分：配了 token 还说"需要配置"，会让人以为配置没生效
// （这时候缺的是额度：接口限频，被拒的调用同样计数）。
func TestBasicsMissingMsg(t *testing.T) {
	s := &Server{Cfg: config.LoadStrategy()}
	s.Cfg.BasicsEnabled = false
	if got := s.basicsMissingMsg(); got != basicsMissing || !strings.Contains(got, "需要配置 TUSHARE_TOKEN") {
		t.Fatalf("没配 token 时应提示去配置: %q", got)
	}
	s.Cfg.BasicsEnabled = true
	if got := s.basicsMissingMsg(); strings.Contains(got, "需要配置") || !strings.Contains(got, "还没有任何截面") {
		t.Fatalf("配了 token 时不应再让人去配置: %q", got)
	}
}

// 回测区间里没有可用截面时的提示：库里没有任何截面与"有截面、但不在区间的决策日上"是两回事，
// 后者要说清楚现有哪几期（第一期真实截面入库后，两个月的回测区间仍然没有截面可用）。
func TestBasicsMissingForBacktest(t *testing.T) {
	s, cleanup := openTestTx(t)
	defer cleanup()
	ctx := context.Background()
	s.Cfg.BasicsEnabled = true
	if err := s.DB.Where("1 = 1").Delete(&database.StockBasic{}).Error; err != nil {
		t.Fatal(err)
	}
	if got := s.basicsMissingForBacktest(ctx); !strings.Contains(got, "还没有任何截面") {
		t.Fatalf("库里没有截面时应说还没有任何截面: %q", got)
	}
	if err := s.DB.Create(&database.StockBasic{StockCode: "600000", TradeDate: "2026-12-04", CircMV: 1e10}).Error; err != nil {
		t.Fatal(err)
	}
	got := s.basicsMissingForBacktest(ctx)
	if !strings.Contains(got, "回测区间里的决策日还没有每日指标截面") || !strings.Contains(got, "2026-12-04 ~ 2026-12-04 的 1 期") ||
		strings.Contains(got, "还没有任何截面") {
		t.Fatalf("有截面但不在区间里时应说明现有哪几期: %q", got)
	}
}
