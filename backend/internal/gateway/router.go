package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
	stpb "stocker/backend/pkg/proto/strategy/v1"
	"stocker/backend/pkg/serviceauth"
)

const ctxUserID = "user_id"

// NewRouter 构建 gateway 的 HTTP 路由。staticDir 非空时托管前端（SPA 回退到 index.html）。
func NewRouter(log *slog.Logger, cl *Clients, db *gorm.DB, corsOrigins []string, staticDir string, secure bool) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), requestLog(log), cors(corsOrigins))

	r.GET("/healthz", healthz(cl))

	auth := authDeps{db: db, secure: secure, log: log}
	api := r.Group("/api/v1", func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	checkOrigin := writeOrigin(corsOrigins, secure)
	api.POST("/auth/register", checkOrigin, auth.handleRegister)
	api.POST("/auth/login", checkOrigin, auth.handleLogin)
	api.Use(auth.requireSession, checkOrigin)
	api.GET("/auth/me", func(c *gin.Context) {
		c.JSON(200, gin.H{"user_id": userID(c), "username": c.GetString("username"), "authenticated": true})
	})
	api.POST("/auth/logout", auth.handleLogout)
	api.GET("/meta", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"name":    "stocker",
			"week":    currentWeek(),
			"user_id": userID(c),
		})
	})
	registerAPI(api, cl)
	setup := &setupController{db: db, cl: cl, log: log}
	api.GET("/setup", setup.status)
	api.POST("/admin/initialize", setup.start)
	api.POST("/admin/tushare", setup.configure)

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
			c.Header("Access-Control-Allow-Headers", "Content-Type")
			c.Header("Access-Control-Allow-Credentials", "true")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func writeOrigin(origins []string, secure bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			source := c.GetHeader("Origin")
			if source == "" && c.Request.Referer() != "" {
				ref, err := url.Parse(c.Request.Referer())
				if err == nil {
					source = ref.Scheme + "://" + ref.Host
				} else {
					source = "invalid"
				}
			}
			scheme := "http"
			if secure || c.Request.TLS != nil {
				scheme = "https"
			}
			if (source != "" && source != scheme+"://"+c.Request.Host && !slices.Contains(origins, source)) ||
				(source == "" && (c.GetHeader("Sec-Fetch-Site") == "cross-site" || c.ContentType() != "application/json")) {
				c.AbortWithStatusJSON(403, gin.H{"message": "写请求来源未获允许"})
				return
			}
		}
		c.Next()
	}
}

// healthz 并行探测两个内部服务，任一失败返回 503。
func healthz(cl *Clients) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(serviceauth.WithSystem(c.Request.Context()), 2*time.Second)
		defer cancel()

		var (
			wg         sync.WaitGroup
			mdOK, stOK bool
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := cl.MD.HealthCheck(ctx, &mdpb.HealthCheckRequest{})
			mdOK = err == nil
		}()
		go func() {
			defer wg.Done()
			_, err := cl.ST.HealthCheck(ctx, &stpb.HealthCheckRequest{})
			stOK = err == nil
		}()
		wg.Wait()

		code := http.StatusOK
		if !mdOK || !stOK {
			code = http.StatusServiceUnavailable
		}
		c.JSON(code, gin.H{
			"status": map[bool]string{true: "ok", false: "degraded"}[mdOK && stOK],
		})
	}
}
