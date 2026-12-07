#!/usr/bin/env bash
# 备份开发库：pg_dump | gzip → backups/stocker-<日期>.sql.gz，只保留最近 N 份（默认 14）。
# 备份先写到 .part、确认带有 dump 的结束标记后再改名——容器没起来或导出中断时，不会留下一份看起来完好的备份。
#
# 用法：scripts/db-backup.sh [保留份数]        （等价于 make db-backup）
# 定时备份：交给 systemd 用户定时器或 crontab 每天跑一次（两者的环境里都没有 XDG_RUNTIME_DIR，脚本会自己补）；
# 本机的配置见 AGENTS.md「本机环境要点」。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
KEEP="${1:-14}"
[[ "$KEEP" =~ ^[0-9]+$ ]] || KEEP=14
CONTAINER="${PG_CONTAINER:-stocker-postgres}"
# cron / systemd 用户服务的默认 PATH 里没有 /usr/sbin，找不到 podman
export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"

mkdir -p "$ROOT/backups"
out="$ROOT/backups/stocker-$(date +%F).sql.gz"
part="$out.part"
trap 'rm -f "$part"' EXIT

state="$(podman inspect -f '{{.State.Status}}' "$CONTAINER" 2>/dev/null || true)"
case "$state" in
  running) ;;
  exited | stopped | created)
    # 机器重启后容器默认是停着的：启动它再备份，免得重启后的第一次备份白白失败
    podman start "$CONTAINER" >/dev/null
    for _ in $(seq 1 30); do
      podman exec "$CONTAINER" pg_isready -U stocker -d stocker >/dev/null 2>&1 && break
      sleep 1
    done ;;
  "")
    echo "[$(date '+%F %T')] 容器 $CONTAINER 不存在，先执行 make db-up" >&2
    exit 1 ;;
  *)
    echo "[$(date '+%F %T')] 容器 $CONTAINER 的状态是 $state，先处理后再备份" >&2
    exit 1 ;;
esac

podman exec "$CONTAINER" pg_dump -U stocker -d stocker | gzip > "$part"
# 完整的 dump 以这一行结尾；被截断的文件不算备份
if ! zcat "$part" | tail -c 400 | grep -q 'PostgreSQL database dump complete'; then
  echo "[$(date '+%F %T')] 备份不完整（没有结束标记），已丢弃" >&2
  exit 1
fi
mv "$part" "$out"

if [ "$KEEP" -gt 0 ]; then
  ls -1t "$ROOT"/backups/stocker-*.sql.gz 2>/dev/null | tail -n +"$((KEEP + 1))" | xargs -r rm -f || true
fi
echo "[$(date '+%F %T')] 已备份到 $out（$(du -h "$out" | cut -f1)），保留最近 $KEEP 份"
