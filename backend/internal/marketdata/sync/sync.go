// Package sync 实现行情数据的抓取、回填与增量同步。
// 口径与策略见 docs/data-conventions.md。
package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
)

type Runner struct {
	DB  *gorm.DB
	Src adapter.Source
	Cfg config.MarketData
	Log *slog.Logger
}

// ExchangeByCode 由代码推导交易所（入库规范：SH/SZ/BJ）。
func ExchangeByCode(market int, code string) string {
	if market == 1 {
		return "SH"
	}
	if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
		return "BJ"
	}
	return "SZ"
}

// MarketByCode 由代码反推东财市场号（secid 用）。
func MarketByCode(code string) int {
	if strings.HasPrefix(code, "6") {
		return 1
	}
	return 0
}

type runHandle struct {
	id   int64
	kind string
}

// beginRun 创建 sync_runs 记录（status=running）。
func (r *Runner) beginRun(ctx context.Context, kind string) (*runHandle, error) {
	run := database.SyncRun{Kind: kind, Status: "running", StartedAt: time.Now()}
	if err := r.DB.WithContext(ctx).Create(&run).Error; err != nil {
		return nil, fmt.Errorf("create sync_run: %w", err)
	}
	r.Log.Info("sync started", "run_id", run.ID, "kind", kind)
	return &runHandle{id: run.ID, kind: kind}, nil
}

// endRun 回填结束状态与统计明细。
func (r *Runner) endRun(h *runHandle, detail any, err error) {
	status := "success"
	if err != nil {
		status = "failed"
		r.Log.Error("sync failed", "run_id", h.id, "kind", h.kind, "error", err)
	} else {
		r.Log.Info("sync finished", "run_id", h.id, "kind", h.kind, "detail", detail)
	}
	patch := map[string]any{"status": status, "finished_at": time.Now()}
	if detail != nil {
		if b, e := json.Marshal(detail); e == nil {
			patch["detail"] = string(b)
		}
	}
	if err2 := r.DB.Model(&database.SyncRun{}).Where("id = ?", h.id).Updates(patch).Error; err2 != nil {
		r.Log.Warn("update sync_run failed", "run_id", h.id, "error", err2)
	}
}

// run 同步执行并等待完成（CLI 一次性任务用）。
func (r *Runner) run(ctx context.Context, kind string, fn func(ctx context.Context) (any, error)) error {
	h, err := r.beginRun(ctx, kind)
	if err != nil {
		return err
	}
	detail, err := fn(ctx)
	r.endRun(h, detail, err)
	return err
}

// RunAsync 异步执行，立即返回 run_id（gRPC 触发用）。任务用独立后台 context，
// 不随触发请求的取消而中断。
func (r *Runner) RunAsync(kind string, fn func(ctx context.Context) (any, error)) (int64, error) {
	h, err := r.beginRun(context.Background(), kind)
	if err != nil {
		return 0, err
	}
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		detail, err := fn(ctx)
		r.endRun(h, detail, err)
	}()
	return h.id, nil
}

// ---- 股票列表 ----

// SyncStockList 全量刷新股票基础信息；full=true 时顺带标记已退市股票。
func (r *Runner) SyncStockList(ctx context.Context, full bool) error {
	return r.run(ctx, "stock_list", func(ctx context.Context) (any, error) {
		list, err := r.Src.ListStocks(ctx)
		if err != nil {
			return nil, err
		}
		rows := make([]database.Stock, 0, len(list))
		for _, s := range list {
			rows = append(rows, database.Stock{
				Code:     s.Code,
				Name:     s.Name,
				Exchange: ExchangeByCode(s.Market, s.Code),
				Industry: s.Industry,
				ListDate: s.ListDate,
				IsST:     strings.Contains(s.Name, "ST"),
			})
		}
		if err := r.DB.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "code"}},
			DoUpdates: clause.AssignmentColumns([]string{"name", "exchange", "industry", "list_date", "is_st", "updated_at"}),
		}).CreateInBatches(rows, 500).Error; err != nil {
			return nil, err
		}

		delisted := 0
		if full {
			current := make(map[string]bool, len(rows))
			for _, s := range rows {
				current[s.Code] = true
			}
			var known []string
			if err := r.DB.Model(&database.Stock{}).Where("delisted = false").Pluck("code", &known).Error; err != nil {
				return nil, err
			}
			var gone []string
			for _, c := range known {
				if !current[c] {
					gone = append(gone, c)
				}
			}
			if len(gone) > 0 {
				if err := r.DB.Model(&database.Stock{}).Where("code IN ?", gone).
					Update("delisted", true).Error; err != nil {
					return nil, err
				}
				delisted = len(gone)
			}
		}
		return map[string]any{"stocks": len(rows), "delisted": delisted}, nil
	})
}
