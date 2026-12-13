package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	mdpb "stocker/backend/pkg/proto/marketdata/v1"
)

// 网关负责跨两个服务编排。只保存步骤、子任务编号和结果，凭证不进入初始化记录。
type setupController struct {
	cl          *Clients
	db          *gorm.DB
	log         *slog.Logger
	mu          sync.Mutex
	configuring bool
}

type setupStep struct {
	Kind    string `json:"kind"`
	Status  string `json:"status"`
	RunID   int64  `json:"run_id,omitempty"`
	Week    string `json:"week,omitempty"`
	Message string `json:"message,omitempty"`
}

type initializationRun struct {
	ID         int64       `json:"id"`
	Status     string      `json:"status"`
	Steps      []setupStep `json:"steps" gorm:"serializer:json;type:jsonb"`
	StartedAt  time.Time   `json:"started_at"`
	FinishedAt *time.Time  `json:"finished_at,omitempty"`
}

// 单实例的网关重启后，旧的编排已不在内存里。重试时按实际数据续做，仍在执行的行情子任务会复用。
func RecoverInitialization(db *gorm.DB) error {
	return db.Exec("UPDATE initialization_runs SET status='interrupted', finished_at=now() WHERE status='running'").Error
}

func (s *setupController) latest(ctx context.Context) (*initializationRun, error) {
	var run initializationRun
	if err := s.db.WithContext(ctx).Order("id DESC").Limit(1).Find(&run).Error; err != nil {
		return nil, err
	}
	if run.ID == 0 {
		return nil, nil
	}
	if run.Status == "interrupted" {
		for i, step := range run.Steps {
			if step.Status == "running" {
				run.Steps[i].Status = "interrupted"
				run.Steps[i].Message = "后台服务已重启，点击继续初始化即可重新检查这一步"
			}
		}
	}
	return &run, nil
}

func (s *setupController) readiness(ctx context.Context) (*mdpb.GetSetupStatusResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.cl.MD.GetSetupStatus(ctx, &mdpb.GetSetupStatusRequest{})
}

func (s *setupController) status(c *gin.Context) {
	ctx := c.Request.Context()
	ready, err := s.readiness(ctx)
	if err != nil {
		grpcError(c, err)
		return
	}
	run, err := s.latest(ctx)
	if err != nil {
		c.JSON(500, gin.H{"message": "读取初始化记录失败，请重试"})
		return
	}
	c.JSON(200, gin.H{"data": ready, "initialization": run})
}

func (s *setupController) configure(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2048)
	var body struct {
		Action string `json:"action"`
		Token  string `json:"token"`
	}
	if c.ShouldBindJSON(&body) != nil || (body.Action != "check" && body.Action != "save" && body.Action != "clear") {
		c.JSON(400, gin.H{"message": "请重新选择配置操作"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	s.mu.Lock()
	run, err := s.latest(ctx)
	if err != nil {
		s.mu.Unlock()
		c.JSON(500, gin.H{"message": "暂时无法检查任务状态，配置未更改"})
		return
	}
	if s.configuring || (body.Action != "check" && run != nil && run.Status == "running") {
		s.mu.Unlock()
		c.JSON(409, gin.H{"message": "初始化或验证正在进行，请稍后再修改设置"})
		return
	}
	s.configuring = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.configuring = false; s.mu.Unlock() }()
	res, err := s.cl.MD.ConfigureTushare(ctx, &mdpb.ConfigureTushareRequest{Action: body.Action, Token: body.Token})
	if err != nil {
		grpcError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": res.Message})
}

func newInitialization() *initializationRun {
	run := &initializationRun{Status: "running", StartedAt: time.Now()}
	for _, kind := range []string{"stock_list", "indexes", "etf", "incremental", "financials", "basics", "recommendations"} {
		run.Steps = append(run.Steps, setupStep{Kind: kind, Status: "pending"})
	}
	return run
}

func (s *setupController) start(c *gin.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configuring {
		c.JSON(409, gin.H{"message": "正在验证数据源，请稍后启动初始化"})
		return
	}
	ctx := c.Request.Context()
	previous, err := s.latest(ctx)
	if err != nil {
		c.JSON(500, gin.H{"message": "无法读取初始化记录，请重试"})
		return
	}
	if previous != nil && previous.Status == "running" {
		c.JSON(202, gin.H{"run_id": previous.ID, "message": "初始化正在进行，已显示当前进度"})
		return
	}
	run := newInitialization()
	result := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(run)
	if result.Error != nil {
		c.JSON(500, gin.H{"message": "未能创建初始化任务，请重试"})
		return
	}
	if result.RowsAffected == 0 {
		if current, err := s.latest(ctx); err == nil && current != nil {
			c.JSON(202, gin.H{"run_id": current.ID, "message": "已复用当前初始化任务"})
			return
		}
		c.JSON(409, gin.H{"message": "请刷新查看当前初始化任务"})
		return
	}
	id := run.ID
	go s.initialize(context.WithoutCancel(ctx), run, previous)
	c.JSON(202, gin.H{"run_id": id, "message": "已开始初始化，离开此页面后任务会继续"})
}

func (s *setupController) save(run *initializationRun) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.db.WithContext(ctx).Where("status = 'running'").Select("steps", "status", "finished_at").Updates(run).Error
}
