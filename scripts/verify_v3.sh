#!/usr/bin/env bash
# v3 因子补齐完成后的算法验证：因子覆盖 → 推荐重跑确认 → AUC → 双窗口六回测对比
set -uo pipefail
PSQL="podman exec stocker-postgres psql -U stocker -d stocker -tAc"

echo "===== 1. 因子覆盖 ====="
$PSQL "SELECT count(DISTINCT stock_code) || ' 只股票已有非平凡复权因子（总数 ' || (SELECT count(*) FROM stocks) || '）' FROM daily_bars WHERE adj_factor != 1;"
echo "—— 分红股抽查（000001 平安银行：五年前因子应 < 最新因子=非平凡）——"
$PSQL "SELECT trade_date, round(adj_factor::numeric,4) FROM daily_bars WHERE stock_code='000001' AND trade_date IN ('2021-09-17','2023-09-15','2025-09-17') ORDER BY trade_date;"

echo "===== 2. 三算法推荐重跑确认 ====="
$PSQL "SELECT st.code || ': ' || count(*) || ' 只' FROM recommendations r JOIN strategies st ON st.id=r.strategy_id GROUP BY st.code ORDER BY st.code;"

echo "===== 3. 新因子下 ML 验证 AUC ====="
$PSQL "SELECT st.code || ' AUC=' || round((r.detail::json->'ml'->>'val_auc')::numeric,4) || ' 样本=' || (r.detail::json->'ml'->>'samples') FROM strategy_runs r JOIN strategies st ON st.id=r.strategy_id WHERE r.status='success' AND st.code IN ('logreg','gbdt') ORDER BY r.id DESC LIMIT 2;"

echo "===== 4. 双窗口回测（全因子口径）====="
for win in "2024-01-01|" "2023-01-01|2025-01-01"; do
  start="${win%%|*}"; end="${win##*|}"
  for s in multi_factor logreg gbdt; do
    url="http://localhost:8080/api/v1/backtest?strategy=$s&start_date=$start"
    [ -n "$end" ] && url="$url&end_date=$end"
    tag="[$start ~ ${end:-今}]"
    curl -s --max-time 620 "$url" | python3 -c "
import json,sys
try:
    d=json.load(sys.stdin)
    if not d.get('ok'): print('$tag $s'.ljust(28), 'FAILED:', d.get('message','')[:50]); raise SystemExit
    print('$tag $s'.ljust(28), '| 收益', str(round(d['total_return'],1)).rjust(6)+'%', '| 回撤', str(round(d['max_drawdown'],1)).rjust(5)+'%', '| 夏普', str(round(d['sharpe'],2)).rjust(6), '| 胜率', str(round(d['win_rate']*100,1)).rjust(5)+'%')
except SystemExit: pass
except Exception as e: print('$tag $s 请求失败:', e)"
  done
done
echo "===== 验证完成 ====="
