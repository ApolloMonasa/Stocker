#!/usr/bin/env bash
# 本地开发一键启动：market-data / strategy / gateway 三服务 + 前端 Vite。
# 数据库由 `make dev` 的依赖目标 db-up 提前拉起。
set -euo pipefail
cd "$(dirname "$0")/.."

if [ ! -d frontend/node_modules ]; then
  echo "[dev] 安装前端依赖..."
  (cd frontend && npm install)
fi

(cd backend && go run ./cmd/gateway -init-pki)

pids=()
cleanup() {
  echo
  echo "[dev] 停止所有进程..."
  for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo "[dev] 启动 market-data(:9091) strategy(:9092) gateway(:8080) frontend(:5173)"
(cd backend && go run ./cmd/market-data) & pids+=($!)
(cd backend && go run ./cmd/strategy)     & pids+=($!)
(cd backend && go run ./cmd/gateway)      & pids+=($!)
(cd frontend && npm run dev)              & pids+=($!)

wait
