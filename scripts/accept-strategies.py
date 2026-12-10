#!/usr/bin/env python3
"""策略端到端验收：把注册表里的全部策略逐个调一遍接口，确认都能出结果（发版或改动策略流水线之后跑一遍）。

  - 选股类：区间回测 + 当期推荐；回测响应里带随机对照与可成交性统计
  - ETF 类：当前信号 + 近一年回测
  - 事件类：某日收盘封板名单 + 「次日开盘买」回测

用法：python3 scripts/accept-strategies.py [--base http://127.0.0.1:8080/api/v1] [--start 2026-10-09 --end 2026-12-04]
退出码 0 表示全部策略都出了结果。机器学习策略的回测要训练模型，整体跑完约一到两分钟。
"""
import argparse
import getpass
import http.cookiejar
import json
import math
import os
import sys
import time
import urllib.parse
import urllib.request


session = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def post(base, path, data):
    req = urllib.request.Request(base + path, data=json.dumps(data).encode(),
                                 headers={"Content-Type": "application/json"})
    with session.open(req, timeout=30):
        pass


def get(base, path, timeout=660):
    """返回 (响应, 错误, 耗时秒)。超时上限比网关的 10 分钟略长。"""
    t = time.time()
    try:
        with session.open(base + path, timeout=timeout) as r:
            return json.load(r), None, time.time() - t
    except Exception as e:  # noqa: BLE001 —— 验收脚本：任何异常都算这个策略没出结果
        return None, f"{type(e).__name__}: {str(e)[:120]}", time.time() - t


def backtest_error(report):
    """先核对成功标记与净值数据，再按 proto3 约定读取省略的零值。"""
    if not isinstance(report, dict) or report.get("ok") is not True:
        return (report.get("message") if isinstance(report, dict) else None) or "缺少成功的回测结果"
    curve = report.get("equity_curve")
    if not isinstance(curve, list) or not any(
        isinstance(point, dict) and point.get("date") and isinstance(point.get("strategy"), (int, float))
        for point in curve
    ):
        return "缺少带日期的策略净值"
    return None


def check_stock(base, code, start, end):
    q = urllib.parse.urlencode({"strategy": code, "start_date": start, "end_date": end})
    bt, err, dt = get(base, f"/backtest?{q}")
    err = err or backtest_error(bt)
    if err:
        return None, f"回测失败：{err}"
    note = (f"收益 {bt.get('total_return', 0):+.1f}%，回撤 {bt.get('max_drawdown', 0):.1f}%，"
            f"买不进 {bt.get('blocked_buys', 0)} 笔、延迟卖出 {bt.get('deferred_sells', 0)} 只")
    rnd = bt.get("random_returns") or []
    if rnd:
        note += f"，随机对照 {min(rnd):+.1f}% ~ {max(rnd):+.1f}%（{len(rnd)} 次）"
    if bt.get("message"):
        note += f"；{bt['message']}"
    rec, err, _ = get(base, f"/recommendations?strategy={code}")
    if err:
        return None, f"读取推荐失败：{err}"
    recs = (rec or {}).get("recommendations") or []
    note += f"；{(rec or {}).get('week') or '尚无'} 推荐 {len(recs)} 只"
    return note + f"（{dt:.0f}s）", None


def check_etf(base, code):
    d, err, _ = get(base, f"/etf-strategies/{code}", timeout=150)
    if err:
        return None, f"调用失败：{err}"
    if not isinstance(d, dict):
        return None, "缺少 ETF 详情"
    sig, bt = d.get("signal") or {}, d.get("backtest")
    if not sig.get("date") or not sig.get("kind"):
        return None, "缺少 ETF 信号日期或类型"
    if sig.get("kind") == "grid":
        m = sig.get("metrics") or {}
        cur = f"仓位 {m.get('position_pct', 0):.0f}%，下一档买入 {m.get('next_buy', 0):.3f}、卖出 {m.get('next_sell', 0):.3f}"
    else:
        cur = "、".join(f"{a.get('name')} {a.get('weight'):.0%}" for a in sig.get("assets") or []) or "空仓"
    err = backtest_error(bt)
    if err:
        return None, f"信号：{cur}；回测失败：{err}"
    return f"{sig.get('date')} 目标：{cur}；近一年 {bt.get('total_return', 0):+.1f}%，回撤 {bt.get('max_drawdown', 0):.1f}%", None


def check_event(base, start, end):
    lu, err, _ = get(base, f"/limit-up?date={end}")
    if err:
        return None, f"调用失败：{err}"
    variants = [v.get("code") or v.get("name") for v in lu.get("variants") or []]
    bt, err, _ = get(base, f"/limit-up/backtest?variant=first&start_date={start}&end_date={end}")
    err = err or backtest_error(bt)
    if err:
        return None, f"名单 {len(lu.get('items') or [])} 只；回测失败：{err}"
    return (f"{end} 封板 {len(lu.get('items') or [])} 只，口径 {len(variants)} 个（{'、'.join(map(str, variants))}）；"
            f"首板次日开盘买 {bt.get('total_return', 0):+.1f}%"), None


def recommendation_sample_errors(base):
    """仅在 2026-12-09 行情快照的隔离验收库运行。价格与因子取自 daily_bars。"""
    icbc_factor = 1.295860071466363
    june_returns = {
        "ret_week": (7.37 / 7.05 - 1) * 100,
        "ret_month": (7.95 / 7.05 - 1) * 100,
        "ret_to_date": (9.05 * 1.3189180798554443 / (7.05 * icbc_factor) - 1) * 100,
    }
    samples = [
        ("div_lowvol", "2026-W49", 10, "2026-11-30", "2026-12-01", "603167",
         {"ret_week": None, "ret_month": None, "ret_to_date": (7.66 / 7.54 - 1) * 100}),
        ("low_vol", "2026-W49", 10, "2026-12-04", "2026-12-07", "603167", {}),
        ("high_div", "2026-W27", 1, "2026-06-30", "2026-07-01", "601398", june_returns),
    ]
    for strategy, stock in [("multi_factor", "002746"), ("logreg", "301348"), ("gbdt", "301295")]:
        samples.append((strategy, "2026-W38", 0, None, None, None, {}))
        samples.append((strategy, "2026-W41", 10, "2026-10-09", "2026-10-12", stock, {}))

    errors = []
    for strategy, week, count, decision, buy, stock, returns in samples:
        query = urllib.parse.urlencode({"strategy": strategy, "week": week})
        result, err, _ = get(base, "/recommendations?" + query)
        label = f"{strategy} {week}"
        if err or not isinstance(result, dict):
            errors.append(f"{label} recommendations：{err or '响应为空'}")
            continue
        for field, expected in [("week", week), ("decision_date", decision), ("buy_date", buy)]:
            if result.get(field) != expected:
                errors.append(f"{label} {field}：期望 {expected}，实际 {result.get(field)}")
        rows = result.get("recommendations", [])
        if not isinstance(rows, list):
            errors.append(f"{label} recommendations：应为名单")
            continue
        if len(rows) != count:
            errors.append(f"{label} count：期望 {count}，实际 {len(rows)}")
        if stock is None:
            continue
        row = next((r for r in rows if isinstance(r, dict) and r.get("stock_code") == stock), None)
        if row is None:
            errors.append(f"{label} stock_code：缺少 {stock}")
            continue
        for field, expected in returns.items():
            value = row.get(field)
            if expected is None:
                matches = value is None
            else:
                matches = type(value) in (int, float) and math.isclose(value, expected, abs_tol=1e-7)
            if not matches:
                errors.append(f"{label} {stock} {field}：期望 {expected}，实际 {value}")
    return errors


def main():
    ap = argparse.ArgumentParser(description="策略端到端验收")
    ap.add_argument("--base", default="http://127.0.0.1:8080/api/v1", help="网关的 API 前缀")
    ap.add_argument("--start", default="2026-10-09", help="回测区间起点")
    ap.add_argument("--end", default="2026-12-04", help="回测区间终点")
    ap.add_argument("--recommendation-samples", action="store_true", help="核对已准备的固定推荐样本（见 docs/data-conventions.md）")
    args = ap.parse_args()

    username = os.environ.get("STOCKER_USERNAME")
    password = os.environ.get("STOCKER_PASSWORD")
    if not (username and password) and not sys.stdin.isatty():
        sys.exit("请设置 STOCKER_USERNAME 和 STOCKER_PASSWORD，或在终端交互登录")
    try:
        post(args.base, "/auth/login", {"username": username or input("Stocker 用户名："),
                                        "password": password or getpass.getpass("密码：")})
    except Exception as e:
        sys.exit(f"登录失败：{e}")
    try:
        check_all(args)
    finally:
        post(args.base, "/auth/logout", {})


def check_all(args):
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
    if args.recommendation_samples:
        sample_errors = recommendation_sample_errors(args.base)
        for error in sample_errors:
            print("  " + error)
        print(f"固定推荐样本 9 组，错误 {len(sample_errors)} 项")
        failed.extend(sample_errors)
    print(f"失败数：{len(failed)}")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
