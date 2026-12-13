package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"stocker/backend/pkg/database"
)

// 类型和实际请求范围决定能否复用，账号和触发入口不参与比较。
type taskKey struct {
	kind, codes, beg, end string
	count                 int
	full                  bool
}

func codeScope(codes []string) string {
	sorted := slices.Clone(codes)
	slices.Sort(sorted)
	return strings.Join(slices.Compact(sorted), ",")
}

type activeRun struct {
	id     int64
	done   chan struct{}
	detail any
	err    error
}

// Task 把运行范围和同步逻辑放在一起，供手动、定时和嵌套调用共用。
type Task struct {
	runner *Runner
	key    taskKey
	work   func(context.Context) (any, error)
}

func (r *Runner) task(key taskKey, work func(context.Context) (any, error)) Task {
	return Task{runner: r, key: key, work: work}
}

// acquire 原子登记一条运行记录。定时任务只在没有相同任务时才检查是否到期。
func (t Task) acquire(ctx context.Context, due func() (bool, error)) (run *activeRun, started bool, message string, err error) {
	r := t.runner
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := r.active[t.key]; run != nil {
		return run, false, fmt.Sprintf("任务已在运行（run_id=%d），可在运行记录查看进度", run.id), nil
	}
	if t.key.kind == "basics" {
		for key := range r.active {
			if key.kind != "basics" {
				continue
			}
			if key.count == 0 && t.key.count > 0 {
				return nil, false, "正在更新最新指标，历史数据将由定时任务续补", nil
			}
			return nil, false, "已有每日指标同步任务在运行，系统将按计划继续检查", nil
		}
	}
	if due != nil {
		ok, err := due()
		if !ok || err != nil {
			return nil, false, "", err
		}
	}
	id, err := r.beginRun(ctx, t.key.kind)
	if err != nil {
		return nil, false, "", err
	}
	run = &activeRun{id: id, done: make(chan struct{})}
	if r.active == nil {
		r.active = make(map[taskKey]*activeRun)
	}
	r.active[t.key] = run
	return run, true, "", nil
}

type progressKey struct{}

// 长任务仅在批次边界更新运行记录。嵌套的按日同步也向外层增量任务报告进度。
func (r *Runner) progress(ctx context.Context, done, total int, unit string) {
	ids, _ := ctx.Value(progressKey{}).([]int64)
	if len(ids) == 0 {
		return
	}
	b, _ := json.Marshal(map[string]any{"processed": done, "total": total, "unit": unit})
	if err := r.DB.WithContext(ctx).Model(&database.SyncRun{}).
		Where("id IN ? AND status = 'running'", ids).Update("detail", string(b)).Error; err != nil {
		r.Log.Warn("记录同步进度失败", "error", err)
	}
}

func (t Task) execute(ctx context.Context, run *activeRun) {
	ids, _ := ctx.Value(progressKey{}).([]int64)
	run.detail, run.err = t.work(context.WithValue(ctx, progressKey{}, append(ids, run.id)))
	t.runner.endRun(run.id, t.key.kind, run.detail, run.err)
	t.runner.mu.Lock()
	delete(t.runner.active, t.key)
	close(run.done)
	t.runner.mu.Unlock()
}

// Start 手动触发后立即返回。离开页面不取消已接受的任务。
func (t Task) Start(ctx context.Context) (int64, string, error) {
	run, started, msg, err := t.acquire(ctx, nil)
	if run == nil {
		return 0, msg, err
	}
	if started {
		go t.execute(context.WithoutCancel(ctx), run)
	}
	return run.id, msg, nil
}

// runIf 给定时任务保留时效与额度判断；依赖此结果的任务等待原任务真正结束。
func (t Task) runIf(ctx context.Context, due func() (bool, error)) (*activeRun, bool, error) {
	run, started, _, err := t.acquire(ctx, due)
	if run == nil {
		return nil, false, err
	}
	if started {
		t.execute(ctx, run)
	} else {
		select {
		case <-run.done:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	return run, started, run.err
}

func (t Task) Run(ctx context.Context) error {
	_, _, err := t.runIf(ctx, nil)
	return err
}
