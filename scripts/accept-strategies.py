#!/usr/bin/env python3
"""策略端到端验收：把注册表里的全部策略逐个调一遍接口，确认都能出结果（发版或改动策略流水线之后跑一遍）。

  - 选股类：区间回测 + 当期推荐；回测响应里带随机对照与可成交性统计
  - ETF 类：当前信号 + 近一年回测
  - 事件类：某日收盘封板名单 + 「次日开盘买」回测

用法：python3 scripts/accept-strategies.py [--base http://127.0.0.1:8080/api/v1] [--start 2026-10-09 --end 2026-12-04]
退出码 0 表示全部策略都出了结果。机器学习策略的回测要训练模型，整体跑完约一到两分钟。
"""
import argparse
import json
import sys
import time
import urllib.parse
import urllib.request


def get(base, path, timeout=660):
    """返回 (响应, 错误, 耗时秒)。超时上限比网关的 10 分钟略长。"""
    t = time.time()
    try:
        with urllib.request.urlopen(base + path, timeout=timeout) as r:
            return json.load(r), None, time.time() - t
    except Exception as e:  # noqa: BLE001 —— 验收脚本：任何异常都算这个策略没出结果
        return None, f"{type(e).__name__}: {str(e)[:120]}", time.time() - t


def check_stock(base, code, start, end):
    q = urllib.parse.urlencode({"strategy": code, "start_date": start, "end_date": end})
    bt, err, dt = get(base, f"/backtest?{q}")
    if err or not bt.get("ok"):
        return None, f"回测失败：{err or bt.get('message')}"
    note = (f"收益 {bt['total_return']:+.1f}%，回撤 {bt['max_drawdown']:.1f}%，"
            f"买不进 {bt.get('blocked_buys', 0)} 笔、延迟卖出 {bt.get('deferred_sells', 0)} 只")
    rnd = bt.get("random_returns") or []
    if rnd:
        note += f"，随机对照 {min(rnd):+.1f}% ~ {max(rnd):+.1f}%（{len(rnd)} 次）"
    if bt.get("message"):
        note += f"；{bt['message']}"
    rec, _, _ = get(base, f"/recommendations?strategy={code}")
    recs = (rec or {}).get("recommendations") or []
    note += f"；{(rec or {}).get('week') or '尚无'} 推荐 {len(recs)} 只"
    return note + f"（{dt:.0f}s）", None


def check_etf(base, code):
    d, err, _ = get(base, f"/etf-strategies/{code}", timeout=150)
    if err:
        return None, f"调用失败：{err}"
    sig, bt = d.get("signal") or {}, d.get("backtest") or {}
    if sig.get("kind") == "grid":
        m = sig.get("metrics") or {}
        cur = f"仓位 {m.get('position_pct', 0):.0f}%，下一档买入 {m.get('next_buy', 0):.3f}、卖出 {m.get('next_sell', 0):.3f}"
    else:
        cur = "、".join(f"{a.get('name')} {a.get('weight'):.0%}" for a in sig.get("assets") or []) or "空仓"
    if not bt.get("ok", True) or "total_return" not in bt:
        return None, f"信号：{cur}；回测失败：{bt.get('message')}"
    return f"{sig.get('date')} 目标：{cur}；近一年 {bt['total_return']:+.1f}%，回撤 {bt['max_drawdown']:.1f}%", None


def check_event(base, start, end):
    lu, err, _ = get(base, f"/limit-up?date={end}")
    if err:
        return None, f"调用失败：{err}"
    variants = [v.get("code") or v.get("name") for v in lu.get("variants") or []]
    bt, err, _ = get(base, f"/limit-up/backtest?variant=first&start_date={start}&end_date={end}")
    if err or not bt.get("ok", True) or "total_return" not in bt:
        return None, f"名单 {len(lu.get('items') or [])} 只；回测失败：{err or bt.get('message')}"
    return (f"{end} 封板 {len(lu.get('items') or [])} 只，口径 {len(variants)} 个（{'、'.join(map(str, variants))}）；"
            f"首板次日开盘买 {bt['total_return']:+.1f}%"), None


def main():
    ap = argparse.ArgumentParser(description="策略端到端验收")
    ap.add_argument("--base", default="http://127.0.0.1:8080/api/v1", help="网关的 API 前缀")
    ap.add_argument("--start", default="2026-10-09", help="回测区间起点")
    ap.add_argument("--end", default="2026-12-04", help="回测区间终点")
    args = ap.parse_args()

    listing, err, _ = get(args.base, "/strategies")
    if err or not (listing or {}).get("strategies"):
        sys.exit(f"取不到策略列表：{err}")
    items = listing["strategies"]
    failed, rows = [], []
    for s in items:
        kind = s["kind"]
        if kind == "stock":
            note, bad = check_stock(args.base, s["code"], args.start, args.end)
        elif kind == "etf":
            note, bad = check_etf(args.base, s["code"])
        else:
            note, bad = check_event(args.base, args.start, args.end)
        if bad:
            failed.append((s["code"], bad))
        rows.append((s["code"], s["name"], note or bad))

    width = max(len(r[1]) for r in rows)
    kinds = {k: sum(s["kind"] == k for s in items) for k in ("stock", "etf", "event")}
    print(f"策略 {len(items)} 个：选股 {kinds['stock']}、ETF {kinds['etf']}、事件 {kinds['event']}；回测区间 {args.start} ~ {args.end}")
    for code, name, note in rows:
        print(f"  {code:<18} {name:<{width}}  {note}")
    print(f"失败数：{len(failed)}")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
