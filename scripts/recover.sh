#!/usr/bin/env bash
# 机器重启后的后台恢复：postgres 容器 → 后端三服务 → 前端 dev（nohup 后台，日志在 /var/tmp）。
# 定位：`make dev` 的后台变体——适合重启后恢复环境、不需要盯日志的场景。
# 日常开发请优先用 `make dev`（前台实时日志，Ctrl-C 一键全停）。
# 幂等，可重复执行。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
log(){ echo "[$(date '+%T')] $*"; }

# 1. 数据库容器
if ! podman container exists stocker-postgres 2>/dev/null; then
  log "容器不存在，请用 make db-up 创建"; exit 1
fi
if [ "$(podman inspect -f '{{.State.Status}}' stocker-postgres 2>/dev/null)" != "running" ]; then
  podman start stocker-postgres && log "postgres 容器已启动"
fi
for i in $(seq 1 15); do
  podman exec stocker-postgres psql -U stocker -d stocker -tAc "SELECT 1" >/dev/null 2>&1 && break
  sleep 1
done

# 2. 后端服务（已在监听则跳过；go run 首次编译需十几秒）
cd "$ROOT/backend" || exit 1
if ! ss -tln 2>/dev/null | grep -q ':9091'; then
  nohup go run ./cmd/market-data > /var/tmp/market-data-svc.log 2>&1 &
  log "market-data(:9091) 启动中 → /var/tmp/market-data-svc.log"
fi
if ! ss -tln 2>/dev/null | grep -q ':9092'; then
  nohup go run ./cmd/strategy > /var/tmp/strategy-svc.log 2>&1 &
  log "strategy(:9092) 启动中 → /var/tmp/strategy-svc.log"
fi
if ! ss -tln 2>/dev/null | grep -q ':8080'; then
  nohup go run ./cmd/gateway > /var/tmp/gateway-svc.log 2>&1 &
  log "gateway(:8080) 启动中 → /var/tmp/gateway-svc.log"
fi

# 3. 前端 dev server（生产环境由 gateway 托管静态文件，无需此项）
if ! ss -tln 2>/dev/null | grep -q ':5173'; then
  (cd "$ROOT/frontend" && nohup npm run dev > /var/tmp/vite-dev.log 2>&1 &)
  log "vite(:5173) 启动中 → /var/tmp/vite-dev.log"
fi

log "恢复完成：postgres(:5432) market-data(:9091) strategy(:9092) gateway(:8080) vite(:5173)"
log "如需续跑因子补齐：scripts/factors_resume.sh（日志重定向到 /var/tmp）"
