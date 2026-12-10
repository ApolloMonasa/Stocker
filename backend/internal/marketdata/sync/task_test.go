package sync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"stocker/backend/internal/marketdata/adapter"
	"stocker/backend/pkg/database"
)

// 第一只股票到达数据源后暂停，以便真实的手动与定时入口相遇。
type heldFinancials struct {
	*basicsFake
	entered, release chan struct{}
}

func (f *heldFinancials) Financials(ctx context.Context, code string, periods int) ([]adapter.FinRow, error) {
	if f.finCalls == 0 {
		close(f.entered)
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.basicsFake.Financials(ctx, code, periods)
}

func TestSyncTaskOverlap(t *testing.T) {
	for _, first := range []string{"manual", "scheduled"} {
		t.Run(first, func(t *testing.T) {
			r, fake, _ := newBasicsRunner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := r.DB.Where("kind = ?", "financials").Delete(&database.SyncRun{}).Error; err != nil {
				t.Fatal(err)
			}
			held := &heldFinancials{basicsFake: fake, entered: make(chan struct{}), release: make(chan struct{})}
			r.Src = held
			// 连续 20 次失败触发真实的熔断，便于核对只执行了一轮，并验证失败后能再次启动。
			fake.finErr = errors.New("测试数据源暂不可用")
			task := r.Financials(nil)
			var firstID int64
			scheduled := make(chan error, 1)
			if first == "manual" {
				var err error
				firstID, _, err = task.Start(ctx)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				go func() { _, err := r.SyncFinancialsIfStale(ctx, 30); scheduled <- err }()
			}
			select {
			case <-held.entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if first == "manual" {
				wait, stop := context.WithTimeout(ctx, 20*time.Millisecond)
				_, err := r.SyncFinancialsIfStale(wait, 30)
				stop()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("定时检查没有等待手动任务: %v", err)
				}
			}
			id, message, err := task.Start(ctx)
			secondID, _, againErr := task.Start(ctx)
			run, _, _, _ := task.acquire(ctx, nil)
			close(held.release)
			<-run.done
			if first == "scheduled" && <-scheduled == nil {
				t.Fatal("定时入口未收到数据源错误")
			}
			if err != nil || againErr != nil || !strings.Contains(message, "已在运行") || id == 0 || id != secondID || (firstID != 0 && firstID != id) || fake.finCalls != 20 {
				t.Fatalf("重复触发: id=%d/%d/%d calls=%d 提示=%q errors=%v/%v", firstID, id, secondID, fake.finCalls, message, err, againErr)
			}
			var runs []database.SyncRun
			if err := r.DB.Where("kind = ?", "financials").Find(&runs).Error; err != nil || len(runs) != 1 || runs[0].ID != id || runs[0].Status != "failed" {
				t.Fatalf("运行记录 %+v, %v", runs, err)
			}
			next, started, err := task.runIf(ctx, nil)
			if err == nil || !started || next.id == id || fake.finCalls != 40 {
				t.Fatal("失败后未能重新启动", err)
			}
		})
	}
}

func TestBasicsScopeConflict(t *testing.T) {
	r, _, _ := newBasicsRunner(t)
	ctx := context.Background()
	latest := r.Basics(0, "")
	run, _, _, err := latest.acquire(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	history := r.Basics(5, "")
	id, message, err := history.Start(ctx)
	if err != nil || id != 0 || message != "正在更新最新指标，历史数据将由定时任务续补" {
		t.Fatalf("%d %s %v", id, message, err)
	}
	latest.work = func(context.Context) (any, error) { return nil, nil }
	latest.execute(ctx, run)
	history.work = latest.work
	newRun, started, err := history.runIf(ctx, nil)
	if err != nil || !started || newRun.id == run.id {
		t.Fatalf("没有续补: %v", err)
	}
}
