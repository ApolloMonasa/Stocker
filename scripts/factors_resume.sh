#!/usr/bin/env bash
# 腾讯 proxy 全市场复权因子补齐（幂等、可断点续跑：进程被杀后重跑即可续上）
# 只做同步，不动任何业务表。耗时数小时（尾段可能因限流降速）。
# 用法：scripts/factors_resume.sh > /var/tmp/factors_$(date +%m%d).log 2>&1 &
set -uo pipefail
cd "$(dirname "$0")/../backend" || exit 1
echo "[$(date '+%F %T')] 开始因子补齐（Tushare 禁用避免限频噪音）"
TUSHARE_TOKEN= go run ./cmd/market-data -sync factors || echo "FACTORS_FAILED"
echo "[$(date '+%F %T')] SYNC_DONE（如需重跑推荐，另见 scripts/regenerate_recommendations.sh）"
