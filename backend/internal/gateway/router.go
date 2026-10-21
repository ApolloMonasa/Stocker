package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
)

const ctxUserID = "user_id"

// NewRouter 构建 gateway 的 HTTP 路由。staticDir 非空时托管前端（SPA 回退到 index.html）。
// adminToken 非空时 /api/v1/admin/* 需携带 X-Admin-Token 头（公网部署必需，本地可留空）。
func NewRouter(log *slog.Logger, cl *Clients, corsOrigins []string, staticDir, adminToken string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), requestLog(log), cors(corsOrigins))

	r.GET("/healthz", healthz(cl))

	api := r.Group("/api/v1", authStub())
	api.GET("/meta", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"name":    "stocker",
			"week":    currentWeek(),
			"user_id": userID(c),
		})
	})
	registerAPI(api, cl, adminToken)

	if staticDir != "" {
		r.NoRoute(func(c *gin.Context) {
			p := c.Request.URL.Path
			if strings.HasPrefix(p, "/api") {
				c.JSON(http.StatusNotFound, gin.H{"message": "not found"})
				return
			}
			fp := filepath.Join(staticDir, filepath.Clean("/"+p))
			if st, err := os.Stat(fp); err == nil && !st.IsDir() {
				c.File(fp)
				return
			}
			c.File(filepath.Join(staticDir, "index.html"))
		})
		log.Info("serving frontend", "dir", staticDir)
	}
	return r
}

// authStub 鉴权中间件桩：v1 固定注入默认个人用户（id=1）。
// TODO(auth-service): 校验 JWT 并解析 user_id，策略与推荐按用户隔离。
func authStub() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ctxUserID, int64(1))
		c.Next()
	}
}

func userID(c *gin.Context) int64 {
	v, ok := c.Get(ctxUserID)
	if !ok {
		return 0
	}
	id, _ := v.(int64)
	return id
}

func currentWeek() string {
	// ISO 周编号，如 2026-W38，与推荐表中的 week 字段一致
	year, w := time.Now().ISOWeek()
	return fmt.Sprintf("%d-W%02d", year, w)
}

func requestLog(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.Info("http",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"dur_ms", time.Since(start).Milliseconds(),
		)
	}
}

func cors(origins []string) gin.HandlerFunc {
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[o] = true
	}
	return func(c *gin.Context) {
		origin := c.Request.Header.Get("Origin")
		if origin != "" && allowed[origin] {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// healthz 并行探测两个内部服务，任一失败返回 503。
func healthz(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		var (
			wg              sync.WaitGroup
			mdStatus, stSst string
			mdOK, stOK      bool
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp, err := cl.MD.HealthCheck(ctx, &mdpb.HealthCheckRequest{})
			mdOK, mdStatus = err == nil, statusOrError(resp.GetStatus(), err)
		}()
		go func() {
			defer wg.Done()
			resp, err := cl.ST.HealthCheck(ctx, &stpb.HealthCheckRequest{})
			stOK, stSst = err == nil, statusOrError(resp.GetStatus(), err)
		}()
		wg.Wait()

		code := http.StatusOK
		if !mdOK || !stOK {
			code = http.StatusServiceUnavailable
		}
		c.JSON(code, gin.H{
			"status":      map[bool]string{true: "ok", false: "degraded"}[mdOK && stOK],
			"market_data": mdStatus,
			"strategy":    stSst,
		})
	}
}

func statusOrError(status string, err error) string {
	if err != nil {
		return err.Error()
	}
	return status
}
