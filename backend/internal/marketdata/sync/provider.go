package sync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"stocker/backend/internal/marketdata/adapter"
)

const tokenPath = "data/providers/tushare.token"

var (
	ErrProviderBusy = errors.New("行情正在同步或验证，请稍后再修改配置")
	ErrManagedToken = errors.New("此实例的 Tushare 配置由环境变量或 .env 管理，请修改 TUSHARE_TOKEN 后重启后台服务")
	tokenPattern    = regexp.MustCompile("^[A-Za-z0-9_-]{8,256}$")
)

// LoadSource 在启动时调用。显式环境配置优先，页面设置与 .env 互不改写。
func (r *Runner) LoadSource() error {
	token := r.Cfg.TushareToken
	if token == "" {
		b, err := os.ReadFile(tokenPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("无法读取本机 Tushare 配置，请检查 data/providers 的访问权限")
		}
		token = strings.TrimSpace(string(b))
		r.localToken = token
	}
	r.Src = r.newSource(token)
	return nil
}

func (r *Runner) newSource(token string) adapter.Source {
	return adapter.NewSource(r.Log, r.Cfg.RateLimitRPS, r.Cfg.BarsSource, token, r.Cfg.TushareQPS)
}

func (r *Runner) ProviderState() (source string, syncing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	source = "none"
	if r.Cfg.TushareToken != "" {
		source = "environment"
	} else if r.localToken != "" {
		source = "local"
	}
	return source, len(r.active) > 0
}

// PrepareService 仅由常驻行情服务在成功绑定端口后调用，命令行单次任务不会清理其他任务。
func (r *Runner) PrepareService(ctx context.Context) error {
	if err := r.DB.WithContext(ctx).Exec(`UPDATE sync_runs SET status='failed',finished_at=now(),
            detail=jsonb_build_object('error','行情服务已重启，请在运行状态页继续初始化或重试此任务')
            WHERE status='running'`).Error; err != nil {
		return err
	}
	return r.publishSource(ctx)
}

func (r *Runner) publishSource(ctx context.Context) error {
	return r.DB.WithContext(ctx).Exec(`INSERT INTO market_source_status(provider, enabled) VALUES ('tushare', ?)
        ON CONFLICT (provider) DO UPDATE SET enabled=excluded.enabled`, r.Cfg.TushareToken != "" || r.localToken != "").Error
}

func writeToken(token string) error {
	if token == "" {
		err := os.Remove(tokenPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	dir := filepath.Dir(tokenPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// 同目录、仅属主可读写的临时文件，写入失败不会截断原配置。
	f, err := os.CreateTemp(dir, ".tushare-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(token); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), tokenPath)
}

// ConfigureTushare 只允许在没有活动同步时更换组合源，避免同一批行情混用不同凭证。
func (r *Runner) ConfigureTushare(ctx context.Context, action, input string) (string, error) {
	if !r.configureMu.TryLock() {
		return "", ErrProviderBusy
	}
	defer r.configureMu.Unlock()
	source, busy := r.ProviderState()
	if action != "check" && source == "environment" {
		return "", ErrManagedToken
	}
	if action != "check" && busy {
		return "", ErrProviderBusy
	}
	var token string
	switch action {
	case "save":
		token = strings.TrimSpace(input)
		if !tokenPattern.MatchString(token) || strings.HasPrefix(token, "TUSHARE_TOKEN") {
			return "", errors.New("请只粘贴完整的 Token，不要包含 TUSHARE_TOKEN=、引号或空格")
		}
	case "check":
		token = r.Cfg.TushareToken
		if token == "" {
			token = r.localToken
		}
		if token == "" {
			return "", errors.New("尚未配置 Tushare，请先粘贴 Token")
		}
	case "clear":
	default:
		return "", errors.New("不支持的配置操作")
	}
	if token != "" {
		ts := adapter.NewTushare(r.Log, token, r.Cfg.TushareQPS)
		if err := ts.Verify(ctx, r.now()); err != nil {
			return "", err
		}
		if action == "check" {
			return "日线验证通过。每日指标等接口的权限需单独确认。", nil
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.active) > 0 {
		return "", ErrProviderBusy
	}
	if ctx.Err() != nil {
		return "", errors.New("验证已超时，未更改配置")
	}
	if err := writeToken(token); err != nil {
		return "", errors.New("无法保存设置，请检查行情服务对 data/providers 的写入权限")
	}
	r.localToken = token
	r.Src = r.newSource(token)
	// 只同步提示所需的布尔值。以文件与当前生效的配置为准，服务重启时也会校正。
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.publishSource(saveCtx); err != nil {
		r.Log.Warn("未能更新策略服务的数据源状态", "error", err)
	}
	if token == "" {
		return "已移除 Tushare，现有数据已保留。后续同步使用公开数据源。", nil
	}
	return "日线验证通过，Token 已保存并生效。每日指标等接口的权限需单独确认。", nil
}
