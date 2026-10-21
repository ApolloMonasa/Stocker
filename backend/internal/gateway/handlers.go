package gateway

import (
	"context"
	"crypto/subtle"
	"net/http"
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
		resp, err := cl.ST.GetPerformanceSummary(ctx, &stpb.GetPerformanceSummaryRequest{})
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

		type runItem struct {
			ID         int64  `json:"id"`
			Kind       string `json:"kind"`
			Status     string `json:"status"`
			Detail     string `json:"detail"`
			StartedAt  string `json:"started_at"`
			FinishedAt string `json:"finished_at"`
		}
		var out struct {
			Runs []runItem `json:"runs"`
		}

		syncRuns, err1 := cl.MD.GetSyncRuns(ctx, &mdpb.GetSyncRunsRequest{Limit: int32(limit)})
		if err1 == nil {
			for _, r := range syncRuns.Runs {
				out.Runs = append(out.Runs, runItem{r.Id, r.Kind, r.Status, r.Detail, r.StartedAt, r.FinishedAt})
			}
		}
		stRuns, err2 := cl.ST.GetStrategyRuns(ctx, &stpb.GetStrategyRunsRequest{Limit: int32(limit)})
		if err2 == nil {
			for _, r := range stRuns.Runs {
				out.Runs = append(out.Runs, runItem{r.Id, "strategy:" + r.StrategyCode + ":" + r.Week, r.Status, r.Detail, r.StartedAt, r.FinishedAt})
			}
		}
		if err1 != nil && err2 != nil {
			grpcError(c, err1)
			return
		}
		c.JSON(http.StatusOK, out)
	}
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
			"run_id": resp.RunId, "week": resp.Week, "recommended": resp.Recommended,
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
