#!/usr/bin/env bash
# 重跑当周三算法推荐（multi_factor / logreg / gbdt，TopN 以 strategies.params 为准）。
# ⚠️ 含删除操作：仅删除「当周」的 recommendations 与 strategy_runs（幂等检查按周拦截，
#    不删当周旧记录会直接跳过），历史周次不受影响。请勿用于清库。
set -uo pipefail
cd "$(dirname "$0")/../backend" || exit 1

# 当周 = 最近交易日所在 ISO 周（trade_calendar.date 为 varchar，需显式转 date）
WEEK=$(podman exec stocker-postgres psql -U stocker -d stocker -tAc \
  "SELECT to_char(max(date)::date, 'IYYY-\"W\"IW') FROM trade_calendar WHERE is_open AND date::date <= current_date")
echo "目标周次: ${WEEK:-未知}"
read -r -p "将删除该周推荐与运行记录并重跑三算法，继续？[y/N] " ans
[ "${ans:-n}" = "y" ] || exit 1

podman exec stocker-postgres psql -U stocker -d stocker -c \
  "DELETE FROM recommendations WHERE week = '${WEEK}'; DELETE FROM strategy_runs WHERE week = '${WEEK}';"
for s in multi_factor logreg gbdt; do
  TUSHARE_TOKEN= go run ./cmd/strategy -run -strategy "$s" || echo "${s^^}_FAILED"
done
echo "[$(date '+%F %T')] REGENERATE_DONE (${WEEK})"
