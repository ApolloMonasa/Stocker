// 仅供 smoke.mjs 使用。通过应用内嵌的 pg_ctl 启动已关闭的临时测试库，写入回测和推荐样本。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "用法：seed-smoke <临时用户目录> <应用的 pg_ctl>")
		os.Exit(2)
	}
	if err := seed(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func seed(profile, pgCtl string) (err error) {
	if !strings.HasPrefix(filepath.Base(profile), "stocker-smoke-") {
		return fmt.Errorf("需要 smoke.mjs 创建的临时用户目录")
	}
	data := filepath.Join(profile, "pgdata")
	raw, err := os.ReadFile(filepath.Join(profile, "secrets.json"))
	if err != nil {
		return err
	}
	var secrets struct{ PgPassword string }
	if err := json.Unmarshal(raw, &secrets); err != nil || secrets.PgPassword == "" {
		return fmt.Errorf("无法读取测试库口令")
	}
	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := socket.Addr().(*net.TCPAddr).Port
	if err := socket.Close(); err != nil {
		return err
	}
	options := fmt.Sprintf("-c listen_addresses=127.0.0.1 -p %d", port)
	if runtime.GOOS != "windows" {
		options += " -c unix_socket_directories="
	}
	ctl := func(args ...string) error {
		cmd := exec.Command(pgCtl, append([]string{"-D", data, "-w", "-t", "60"}, args...)...)
		// Windows 的 postgres 会继承 pg_ctl 的句柄。把输出交给验收日志，pg_ctl 退出即可继续写库。
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	if err := ctl("-l", filepath.Join(profile, "logs", "postgresql.log"), "-o", options, "start"); err != nil {
		return err
	}
	defer func() {
		stopErr := ctl("-m", "fast", "stop")
		if err == nil {
			err = stopErr
		}
	}()
	cfg, err := pgx.ParseConfig(fmt.Sprintf("host=127.0.0.1 port=%d user=stocker dbname=postgres sslmode=disable", port))
	if err != nil {
		return err
	}
	cfg.Password = secrets.PgPassword
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(ctx, `
		SET TIME ZONE 'Asia/Shanghai';
		-- 日历覆盖本周五，日线有意缺本周五，在任何一天验收都应补算上周。
		INSERT INTO trade_calendar SELECT to_char(d,'YYYY-MM-DD'), true
			FROM generate_series(current_date-240,date_trunc('week',current_date)::date+4,'1 day') d
			WHERE extract(isodow FROM d)<=5;
		INSERT INTO stocks(code,name,list_date) VALUES
			('SMOKE','验收样本','2010-01-01'), ('HIST','历史样本','2010-01-01');
		INSERT INTO daily_bars(stock_code,trade_date,open,high,low,close,amount)
			SELECT 'SMOKE',date,10,11,9,10 + sin(extract(doy FROM date::date)) / 10,1e9 FROM trade_calendar
			WHERE date::date < least(current_date,date_trunc('week',current_date)::date+4);
		INSERT INTO index_bars(index_code,trade_date,open,high,low,close)
			SELECT '000300',trade_date,100,100,100,100 FROM daily_bars;
		-- 保留九期历史名单，跨过旧版的八期显示上限。上周留给页面实际生成。
		WITH past AS (
			SELECT date_trunc('week',current_date)::date - 3 - 7 * n AS d FROM generate_series(1,9) n
		), runs AS (
			INSERT INTO strategy_runs(strategy_id,week,status,detail)
			SELECT id,to_char(d,'IYYY-"W"IW'),'success',jsonb_build_object('data_date',to_char(d,'YYYY-MM-DD'))
			FROM strategies CROSS JOIN past WHERE code='low_vol'
			RETURNING id,strategy_id,week
		)
		INSERT INTO recommendations(run_id,strategy_id,week,stock_code,score,price_at_rec,factors)
			SELECT id,strategy_id,week,'HIST',1,10,'{"rank":1,"vol60":16.091,"ret20":0,"ret60":-2.35}' FROM runs;`)
	return err
}
