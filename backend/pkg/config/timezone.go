package config

import (
	"fmt"
	"os"
	"time"

	// 内嵌 IANA 时区库（约 450 KB）。Windows 没有系统 tzdata，缺少它时下面按 TZ_NAME 加载时区会失败、
	// 服务在启动时直接退出。在这里显式导入，而不是依赖构建时带上 -tags timetzdata：
	// 任何一条忘了带标记的构建路径都会打出在 Windows 上起不来的包。
	_ "time/tzdata"
)

// SetTimezone 把进程的"本地时区"固定为指定 IANA 时区（如 Asia/Shanghai），name 为空则保持系统时区。
//
// 调度 cron 与日期口径都基于 time.Local：服务器部署靠容器的 TZ 环境变量保证它是北京时间，
// 桌面打包后无法约束操作系统时区（Go 在 Windows 上也不读 TZ），因此提供显式入口。
// 必须在任何 goroutine 启动前调用，调用后不得再修改 time.Local。
func SetTimezone(name string) error {
	if name == "" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Errorf("load timezone %q: %w", name, err)
	}
	time.Local = loc
	return nil
}

// ApplyTimezone 按环境变量 TZ_NAME 固定本地时区（见 SetTimezone）；未设置时保持系统时区。
func ApplyTimezone() error {
	return SetTimezone(os.Getenv("TZ_NAME"))
}
