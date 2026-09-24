// Package logger 提供统一的结构化 JSON 日志（输出 stdout，带 service 标签）。
package logger

import (
	"log/slog"
	"os"
)

// New 返回属于指定服务的 logger。
func New(service string) *slog.Logger {
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	return slog.New(h).With("service", service)
}
