package config

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSetTimezone(t *testing.T) {
	orig := time.Local
	t.Cleanup(func() { time.Local = orig })

	// 空值：保持原时区不动
	if err := SetTimezone(""); err != nil {
		t.Fatalf("empty name should be a no-op, got %v", err)
	}
	if time.Local != orig {
		t.Fatal("empty name must not change time.Local")
	}

	// 非法时区：报错且不改动
	if err := SetTimezone("Mars/Olympus_Mons"); err == nil {
		t.Fatal("invalid zone name should fail")
	}
	if time.Local != orig {
		t.Fatal("invalid name must not change time.Local")
	}

	// 固定到北京时间后，本地时间与 cron 口径都按 Asia/Shanghai 解释
	if err := SetTimezone("Asia/Shanghai"); err != nil {
		t.Fatalf("set timezone: %v", err)
	}
	if got := time.Local.String(); got != "Asia/Shanghai" {
		t.Fatalf("time.Local = %q, want Asia/Shanghai", got)
	}

	local, err := time.ParseInLocation("2006-01-02 15:04", "2026-01-02 18:00", time.Local)
	if err != nil {
		t.Fatal(err)
	}
	if _, offset := local.Zone(); offset != 8*3600 {
		t.Fatalf("UTC offset = %d, want +28800", offset)
	}
	// 北京时间 18:00 对应 UTC 10:00（周五 18:00 生成推荐的调度时刻）
	if utc := local.UTC(); utc.Hour() != 10 {
		t.Fatalf("UTC hour = %d, want 10", utc.Hour())
	}
	if now := time.Now(); now.Location() != time.Local {
		t.Fatal("time.Now() should carry the overridden local location")
	}
}

func TestApplyTimezoneUnset(t *testing.T) {
	orig := time.Local
	t.Cleanup(func() { time.Local = orig })

	t.Setenv("TZ_NAME", "")
	if err := ApplyTimezone(); err != nil {
		t.Fatalf("unset TZ_NAME should be a no-op, got %v", err)
	}
	if time.Local != orig {
		t.Fatal("unset TZ_NAME must not change time.Local")
	}

	t.Setenv("TZ_NAME", "Asia/Shanghai")
	if err := ApplyTimezone(); err != nil {
		t.Fatalf("apply TZ_NAME: %v", err)
	}
	if time.Local.String() != "Asia/Shanghai" {
		t.Fatalf("time.Local = %q, want Asia/Shanghai", time.Local.String())
	}
}

// 三个服务都必须链接内嵌时区库：Windows 没有系统 tzdata，缺了它 TZ_NAME 会让服务在启动时直接退出。
// 普通单测在 Linux 上会落到系统时区库，发现不了这个缺口，所以直接检查服务的依赖闭包。
func TestServicesLinkEmbeddedTimezoneDatabase(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go 工具不可用：", err)
	}
	out, err := exec.Command("go", "list", "-deps", "../../cmd/gateway", "../../cmd/market-data", "../../cmd/strategy").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+string(out), "\ntime/tzdata\n") {
		t.Fatal("服务的依赖闭包里没有 time/tzdata：Windows 上按 TZ_NAME 加载时区会报 unknown time zone")
	}
}
