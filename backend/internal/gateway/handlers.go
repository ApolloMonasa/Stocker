package gateway

import (
	"context"
	"crypto/subtle"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
)

// registerAPI v1 业务路由（前端唯一入口）。
func registerAPI(api *gin.RouterGroup, cl *Clients, adminToken string) {
	api.GET("/recommendations", handleRecommendations(cl))
	api.GET("/recommendations/performance", handlePerformance(cl))
	api.GET("/stocks/:code", handleStock(cl))
	api.GET("/stocks/:code/bars", handleBars(cl))
	api.GET("/backtest", handleBacktest(cl)) // M5 交付
	api.POST("/portfolio/optimize", handlePortfolioOptimize(cl))
	api.GET("/runs", handleRuns(cl))

	// 社区策略：注册表、ETF 择时 / 轮动 / 配置 / 网格、涨停监测
	api.GET("/strategies", handleStrategies(cl))
	api.GET("/etf-strategies/:code", handleEtfStrategy(cl))
	api.GET("/etf-strategies/:code/grid", handleGridPlan(cl))
	api.GET("/limit-up", handleLimitUps(cl))
	api.GET("/limit-up/backtest", handleLimitUpBacktest(cl))

	admin := api.Group("/admin", adminGuard(adminToken))
	admin.POST("/sync", handleSync(cl))
	admin.POST("/run-strategy", handleRunStrategy(cl))
	admin.POST("/track", handleTrack(cl))
}

// adminGuard 管理接口令牌校验：ADMIN_TOKEN 为空时放行（本地开发），
// 非空时要求 X-Admin-Token 头或 token 查询参数匹配（常数时间比较）。
func adminGuard(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if token == "" {
			c.Next()
			return
		}
		got := c.GetHeader("X-Admin-Token")
		if got == "" {
			got = c.Query("token")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "管理令牌缺失或不正确（X-Admin-Token）"})
			return
		}
		c.Next()
	}
}

func handleRecommendations(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		resp, err := cl.ST.GetRecommendations(ctx, &stpb.GetRecommendationsRequest{
			Week:         c.Query("week"),
			StrategyCode: c.Query("strategy"),
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handlePerformance(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
		defer cancel()
		resp, err := cl.ST.GetPerformanceSummary(ctx, &stpb.GetPerformanceSummaryRequest{
			StrategyCode: c.Query("strategy"), // 空 = multi_factor
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

// handleStock 个股详情：基础信息 + 最近 8 期财务。
func handleStock(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		code := c.Param("code")

		stock, err := cl.MD.GetStock(ctx, &mdpb.GetStockRequest{Code: code})
		if err != nil {
			grpcError(c, err)
			return
		}
		fins, err := cl.MD.GetFinancials(ctx, &mdpb.GetFinancialsRequest{Code: code, Limit: 8})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"code":       stock.Code,
			"name":       stock.Name,
			"exchange":   stock.Exchange,
			"industry":   stock.Industry,
			"list_date":  stock.ListDate,
			"is_st":      stock.IsSt,
			"financials": fins.Financials,
		})
	}
}

func handleBars(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "500"))
		resp, err := cl.MD.GetBars(ctx, &mdpb.GetBarsRequest{
			Code:     c.Param("code"),
			Limit:    int32(limit),
			Adjusted: c.DefaultQuery("adjusted", "true") == "true",
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handleBacktest(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
		defer cancel()
		topN, _ := strconv.Atoi(c.DefaultQuery("top_n", "0"))
		feeBps, _ := strconv.ParseFloat(c.DefaultQuery("fee_bps", "0"), 64)
		resp, err := cl.ST.RunBacktest(ctx, &stpb.RunBacktestRequest{
			StartDate:    c.DefaultQuery("start_date", ""),
			EndDate:      c.Query("end_date"),
			TopN:         int32(topN),
			FeeBps:       feeBps,
			StrategyCode: c.DefaultQuery("strategy", ""),
		})
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				// 机器学习策略的窗口越长越慢（训练集是回测区间内的全部周）：梯度提升树的五年窗口超过 10 分钟。
				// 给一句看得懂的话，而不是 gRPC 的 DeadlineExceeded。
				c.JSON(http.StatusGatewayTimeout, gin.H{"message": "回测超过 10 分钟没有跑完：机器学习策略（logreg / gbdt）的窗口越长越慢，" +
					"请缩短区间（三年以内）或换别的策略"})
				return
			}
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

// handlePortfolioOptimize 最优夏普组合优化（JSON body：codes/budget/auto_pick 等）。
func handlePortfolioOptimize(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			Codes         []string `json:"codes"`
			Budget        float64  `json:"budget"`
			LookbackWeeks int32    `json:"lookback_weeks"`
			MaxWeight     float64  `json:"max_weight"`
			AutoPick      bool     `json:"auto_pick"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请求体解析失败: " + err.Error()})
			return
		}
		// 自动模式遍历子集较多，放宽超时
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Minute)
		defer cancel()
		resp, err := cl.ST.OptimizePortfolio(ctx, &stpb.OptimizePortfolioRequest{
			Codes:         body.Codes,
			Budget:        body.Budget,
			LookbackWeeks: body.LookbackWeeks,
			MaxWeight:     body.MaxWeight,
			AutoPick:      body.AutoPick,
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

// handleRuns 合并数据同步与策略运行记录。
func handleRuns(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))

		var runs []runItem

		syncRuns, err1 := cl.MD.GetSyncRuns(ctx, &mdpb.GetSyncRunsRequest{Limit: int32(limit)})
		if err1 == nil {
			for _, r := range syncRuns.Runs {
				runs = append(runs, runItem{r.Id, r.Kind, r.Status, r.Detail, r.StartedAt, r.FinishedAt})
			}
		}
		stRuns, err2 := cl.ST.GetStrategyRuns(ctx, &stpb.GetStrategyRunsRequest{Limit: int32(limit)})
		if err2 == nil {
			for _, r := range stRuns.Runs {
				runs = append(runs, runItem{r.Id, "strategy:" + r.StrategyCode + ":" + r.Week, r.Status, r.Detail, r.StartedAt, r.FinishedAt})
			}
		}
		if err1 != nil && err2 != nil {
			grpcError(c, err1)
			return
		}
		c.JSON(http.StatusOK, struct {
			Runs []runItem `json:"runs"`
		}{newestRuns(runs, limit)})
	}
}

// runItem 运行状态页里的一条记录：数据同步任务或策略运行。
type runItem struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Detail     string `json:"detail"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

// newestRuns 把两类记录混在一起按开始时间倒序，只留最近的 limit 条。
// 两边各自取最近的 limit 条，以前直接前后拼接：页面上前面一大段都是同步任务、策略运行全排在后面，看不到"最近发生了什么"。
// 开始时间两边都是 "2006-01-02 15:04:05" 的本地时间，直接比字符串就是比时间。
func newestRuns(runs []runItem, limit int) []runItem {
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].StartedAt > runs[j].StartedAt })
	if limit > 0 && len(runs) > limit {
		runs = runs[:limit]
	}
	return runs
}

// handleSync 触发数据同步：kind = stock_list|indexes|incremental|backfill|financials
func handleSync(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		var body struct {
			Kind string `json:"kind"`
		}
		_ = c.ShouldBindJSON(&body)
		kind := c.DefaultQuery("kind", body.Kind)

		var (
			resp *mdpb.SyncTriggerResponse
			err  error
		)
		switch kind {
		case "stock_list":
			resp, err = cl.MD.SyncStockList(ctx, &mdpb.SyncStockListRequest{Full: true})
		case "indexes":
			resp, err = cl.MD.SyncIndexes(ctx, &mdpb.SyncIndexesRequest{})
		case "backfill":
			resp, err = cl.MD.SyncDailyBars(ctx, &mdpb.SyncDailyBarsRequest{Mode: mdpb.SyncDailyBarsRequest_MODE_BACKFILL})
		case "financials":
			resp, err = cl.MD.SyncFinancials(ctx, &mdpb.SyncFinancialsRequest{})
		case "", "incremental":
			resp, err = cl.MD.SyncDailyBars(ctx, &mdpb.SyncDailyBarsRequest{Mode: mdpb.SyncDailyBarsRequest_MODE_INCREMENTAL})
		case "etf":
			resp, err = cl.MD.SyncEtfBars(ctx, &mdpb.SyncEtfBarsRequest{})
		case "bydate": // 按日补全市场行情并重算复权因子；可带 beg / end
			resp, err = cl.MD.SyncBarsByDate(ctx, &mdpb.SyncBarsByDateRequest{Beg: c.Query("beg"), End: c.Query("end")})
		case "basics": // 每日指标：只保证最新交易日的截面（已有、或当天数据未发布则不调用）
			resp, err = cl.MD.SyncBasics(ctx, &mdpb.SyncBasicsRequest{})
		case "basics_backfill": // 每日指标历史补数：count 为本次最多调用次数（接口限 1 次/小时、5 次/天，通常只能补 1 个）
			n, _ := strconv.Atoi(c.DefaultQuery("count", "5"))
			resp, err = cl.MD.SyncBasics(ctx, &mdpb.SyncBasicsRequest{MaxDates: int32(n), Beg: c.Query("beg")})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"message": "未知 kind: " + kind})
			return
		}
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"run_id": resp.RunId, "kind": kind})
	}
}

func handleRunStrategy(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 全市场打分耗时较长，放宽超时
		ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
		defer cancel()
		strategy := c.DefaultQuery("strategy", "")
		if strategy == "" {
			var body struct {
				Strategy string `json:"strategy"`
			}
			_ = c.ShouldBindJSON(&body)
			strategy = body.Strategy
		}
		resp, err := cl.ST.RunStrategy(ctx, &stpb.RunStrategyRequest{StrategyCode: strategy})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"run_id": resp.RunId, "week": resp.Week, "recommended": resp.Recommended, "message": resp.Message,
		})
	}
}

func handleTrack(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
		defer cancel()
		resp, err := cl.ST.TrackRecommendations(ctx, &stpb.TrackRecommendationsRequest{})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"updated": resp.Updated})
	}
}

func grpcError(c *gin.Context, err error) {
	c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
}

// ---- 社区策略 ----

func handleStrategies(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
		defer cancel()
		resp, err := cl.ST.ListStrategies(ctx, &stpb.ListStrategiesRequest{})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handleEtfStrategy(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
		defer cancel()
		resp, err := cl.ST.GetEtfStrategy(ctx, &stpb.GetEtfStrategyRequest{
			Code:      c.Param("code"),
			StartDate: c.Query("start_date"),
			EndDate:   c.Query("end_date"),
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handleGridPlan(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
		defer cancel()
		budget, _ := strconv.ParseFloat(c.DefaultQuery("budget", "0"), 64)
		days, _ := strconv.Atoi(c.DefaultQuery("anchor_days", "0"))
		resp, err := cl.ST.GetGridPlan(ctx, &stpb.GetGridPlanRequest{
			Code: c.Param("code"), Budget: budget, AnchorDays: int32(days),
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handleLimitUps(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
		defer cancel()
		resp, err := cl.ST.GetLimitUps(ctx, &stpb.GetLimitUpsRequest{Date: c.Query("date")})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func handleLimitUpBacktest(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
		defer cancel()
		resp, err := cl.ST.RunLimitUpBacktest(ctx, &stpb.RunLimitUpBacktestRequest{
			Variant:   c.DefaultQuery("variant", "first"),
			StartDate: c.Query("start_date"),
			EndDate:   c.Query("end_date"),
		})
		if err != nil {
			grpcError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}
