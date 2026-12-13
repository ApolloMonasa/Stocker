// Package sync 实现行情数据的抓取、回填与增量同步。
// 口径与策略见 docs/data-conventions.md。
package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/config"
	"stocker/backend/pkg/database"
	"stocker/backend/pkg/serviceauth"
)

type Runner struct {
	DB  *gorm.DB
	Src adapter.Source
	Cfg config.MarketData
	Log *slog.Logger

	mu          sync.Mutex
	active      map[taskKey]*activeRun
	configureMu sync.Mutex // 验证期间仍允许查询和触发同步，切换数据源时再持有 mu
	localToken  string

	nowFn func() time.Time // 可注入的时钟（测试用），空 = time.Now
}

// now 当前时间。
func (r *Runner) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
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

// MarketByCode 由代码反推东财市场号（secid 用）：沪市股票 6 开头、沪市基金 / ETF 5 开头为沪（1），其余为深（0）。
func MarketByCode(code string) int {
	if strings.HasPrefix(code, "6") || strings.HasPrefix(code, "5") {
		return 1
	}
	return 0
}

// beginRun 创建 sync_runs 记录（status=running）。
func (r *Runner) beginRun(ctx context.Context, kind string) (int64, error) {
	run := database.SyncRun{Kind: kind, Status: "running", StartedAt: time.Now()}
	if err := r.DB.WithContext(ctx).Create(&run).Error; err != nil {
		return 0, fmt.Errorf("create sync_run: %w", err)
	}
	r.Log.Info("sync started", "actor", serviceauth.Actor(ctx), "run_id", run.ID, "kind", kind)
	return run.ID, nil
}

// endRun 回填结束状态与统计明细；失败时把原因写进明细（与策略运行一致），运行状态页才能直接显示"失败原因"。
func (r *Runner) endRun(id int64, kind string, detail any, err error) {
	status := "success"
	if err != nil {
		status = "failed"
		r.Log.Error("sync failed", "run_id", id, "kind", kind, "error", err)
		detail = map[string]any{"error": err.Error()}
	} else {
		r.Log.Info("sync finished", "run_id", id, "kind", kind, "detail", detail)
	}
	patch := map[string]any{"status": status, "finished_at": time.Now()}
	if detail != nil {
		if b, e := json.Marshal(detail); e == nil {
			patch["detail"] = string(b)
		}
	}
	if err2 := r.DB.Model(&database.SyncRun{}).Where("id = ?", id).Updates(patch).Error; err2 != nil {
		r.Log.Warn("update sync_run failed", "run_id", id, "error", err2)
	}
}

// ---- 股票列表 ----

// StockList 全量刷新股票基础信息；full=true 时顺带标记已退市股票。
func (r *Runner) StockList(full bool) Task {
	return r.task(taskKey{kind: "stock_list", full: full}, func(ctx context.Context) (any, error) {
		list, err := r.Src.ListStocks(ctx)
		if err != nil {
			if _, enabled := r.Src.(adapter.DailyByDateSource); enabled {
				return nil, fmt.Errorf("请检查股票列表接口权限和网络连接。%w", err)
			}
			return nil, fmt.Errorf("%w。也可以在「运行状态」配置有股票列表权限的 Tushare 账号", err)
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("数据源返回空的股票列表，已保留原名单，请稍后重试")
		}
		rows := make([]database.Stock, 0, len(list))
		current := make(map[string]bool, len(list))
		for _, s := range list {
			if len(s.Code) != 6 || current[s.Code] {
				return nil, fmt.Errorf("股票列表包含无效或重复代码，已保留原名单，请稍后重试")
			}
			current[s.Code] = true
			rows = append(rows, database.Stock{
				Code:     s.Code,
				Name:     s.Name,
				Exchange: ExchangeByCode(s.Market, s.Code),
				Industry: s.Industry,
				ListDate: s.ListDate,
				IsST:     strings.Contains(s.Name, "ST"),
			})
		}
		delisted := 0
		supplemental := list[0].Supplemental
		updates := clause.AssignmentColumns([]string{"name", "exchange", "list_date", "is_st", "delisted", "updated_at"})
		if supplemental {
			// 数据中心与行情列表的行业粒度不同。既有股票保留原分类，避免一次容灾同步改变分组。
			updates = append(updates, clause.Assignment{Column: clause.Column{Name: "industry"},
				Value: gorm.Expr("CASE WHEN stocks.industry IN ('','-') THEN excluded.industry ELSE stocks.industry END")})
		} else {
			updates = append(updates, clause.AssignmentColumns([]string{"industry"})...)
		}
		err = r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "code"}},
				DoUpdates: updates,
			}).CreateInBatches(rows, 500).Error; err != nil {
				return err
			}

			if full && !supplemental {
				var known []string
				if err := tx.Model(&database.Stock{}).Where("delisted = false").Pluck("code", &known).Error; err != nil {
					return err
				}
				var gone []string
				for _, c := range known {
					if !current[c] {
						gone = append(gone, c)
					}
				}
				if len(gone) > 0 {
					if err := tx.Model(&database.Stock{}).Where("code IN ?", gone).
						Update("delisted", true).Error; err != nil {
						return err
					}
					delisted = len(gone)
				}
			}
			return nil
		})
		detail := map[string]any{"stocks": len(rows), "delisted": delisted}
		if supplemental {
			detail["message"] = "已使用东方财富数据中心备用名单，保留原有行业分类，未根据缺席记录判定退市"
		}
		return detail, err
	})
}
