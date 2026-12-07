#!/usr/bin/env python3
"""回测撮合的独立复核。

Go 测试 TestDumpPortfolios 导出每个执行日的目标持仓名单与引擎的净值（选股逻辑不在复核范围内）；
这里直接读日线，按 docs/data-conventions.md 第 3 节的口径另写一遍撮合，逐日比对净值，并顺带用
"旧口径（每次调仓全部卖出再买入、不看涨跌停、停牌的不重试）"重放一遍，看新规则改变了多少。
改过 simulateStock 之后跑一遍：两边的逐日净值差应在 1e-9 以下，买不进 / 没按期卖出的计数应一致。

用法：
  cd backend && STOCKER_TEST_DATABASE_URL=... STOCKER_DUMP_DIR=/tmp/stocker-dump \\
    go test ./internal/strategy/ -run TestDumpPortfolios -count=1 -v
  python3 scripts/verify-backtest-matching.py /tmp/stocker-dump               # 全部
  python3 scripts/verify-backtest-matching.py /tmp/stocker-dump 'oversold*'  # 只核对某几个

读库走 STOCKER_PSQL_COMMAND（默认用 podman 直连开发库的容器 stocker-postgres）。
要导出的策略与窗口在 dump_portfolios_test.go 里；依赖每日指标的策略不要放进去（截面在逐日入库，名单会变）。
"""
import bisect
import csv
import glob
import io
import json
import math
import os
import subprocess
import sys


PSQL = os.environ.get("STOCKER_PSQL_COMMAND", "podman exec stocker-postgres psql -U stocker -d stocker").split()


def psql(sql):
    out = subprocess.run(PSQL + ["-c", sql], capture_output=True, text=True)
    if out.returncode != 0:
        raise SystemExit(out.stderr)
    return out.stdout


def load_bars(codes, start, end):
    """{code: (dates, {date: (前复权开, 前复权收, 复权因子)})}，前复权 = 原始价 × 当日因子 ÷ 区间内最后一个因子。"""
    codes_sql = ",".join("'%s'" % c for c in sorted(codes))
    sql = ("COPY (SELECT stock_code, trade_date, open, close, pre_close, adj_factor FROM daily_bars "
           f"WHERE stock_code IN ({codes_sql}) AND trade_date >= '{start}' AND trade_date <= '{end}' "
           "ORDER BY stock_code, trade_date) TO STDOUT WITH CSV HEADER")
    raw = {}
    for r in csv.DictReader(io.StringIO(psql(sql))):
        raw.setdefault(r["stock_code"], []).append(
            (r["trade_date"], float(r["open"]), float(r["close"]), float(r["pre_close"] or 0), float(r["adj_factor"])))
    out = {}
    for c, rows in raw.items():
        last = rows[-1][4] or 1
        out[c] = ([x[0] for x in rows], {x[0]: (x[1] * x[4] / last, x[2] * x[4] / last, x[3], x[4]) for x in rows}, last)
    return out


def load_st():
    out = psql("COPY (SELECT code, name, is_st FROM stocks) TO STDOUT WITH CSV HEADER")
    return {r["code"]: r["is_st"] in ("t", "true", "1") or "ST" in r["name"] for r in csv.DictReader(io.StringIO(out))}


def limit_pct(code, st):
    if code.startswith(("300", "301", "688", "689")):
        return 0.20
    if code.startswith(("4", "8", "92")):
        return 0.30
    return 0.05 if st else 0.10


def limit_price(pre, pct, up):
    x = pre * (1 + pct) * 100 if up else pre * (1 - pct) * 100
    return math.floor(x + 1e-6 + 0.5) / 100  # 四舍五入到分


class Stock:
    def __init__(self, code, dates, days, last, st):
        self.code, self.dates, self.days, self.last, self.st = code, dates, days, last, st
        self.pos = {d: i for i, d in enumerate(dates)}

    def bar(self, date):
        """(前复权开, 不复权开, 昨收)；没有 K 线返回 None。昨收缺失时用前一根的收盘价，除权日按因子折算。"""
        i = self.pos.get(date)
        if i is None:
            return None
        o, _, pre, adj = self.days[date]
        raw_open = o * self.last / adj if adj > 0 else o
        if pre <= 0 and i > 0 and adj > 0:
            pre = self.days[self.dates[i - 1]][1] * self.last / adj
        return o, raw_open, pre

    def at_limit(self, date):
        b = self.bar(date)
        if b is None or b[1] <= 0 or b[2] <= 0:
            return False, False
        pct = limit_pct(self.code, self.st)
        return b[1] >= limit_price(b[2], pct, True) - 0.005, b[1] <= limit_price(b[2], pct, False) + 0.005

    def last_close(self, date):
        i = bisect.bisect_right(self.dates, date) - 1
        return None if i < 0 else self.days[self.dates[i]][1]


def replay(new_rules, dates, portfolios, stocks, fee):
    cash, hold, pending = 1.0, {}, set()
    curve, blocked, deferred = [], 0, 0

    def sellable(c, d):  # 当日有 K 线、开盘价有效，且（新口径下）不在跌停价上
        b = stocks[c].bar(d)
        return b is not None and b[0] > 0 and not (new_rules and stocks[c].at_limit(d)[1])

    def sell(c, d):
        nonlocal cash
        cash += hold.pop(c) * stocks[c].bar(d)[0] * (1 - fee)

    for d in dates:
        picks = portfolios.get(d) or []
        want = set(picks) if (new_rules and picks) else None
        if new_rules:  # 之前没卖掉的持仓：每个交易日开盘都再试一次；今天的目标名单里又出现它的，留着不卖
            for c in sorted(hold):
                if c not in pending:
                    continue
                if want is not None and c in want:
                    pending.discard(c)
                elif sellable(c, d):
                    sell(c, d)
                    pending.discard(c)
        if picks:
            for c in sorted(hold):
                if want is not None and c in want:
                    continue
                if sellable(c, d):
                    sell(c, d)
                elif new_rules:
                    if c not in pending:  # 只在第一次没卖掉时记一笔
                        deferred += 1
                    pending.add(c)
            fresh = [c for c in picks if c not in hold] if new_rules else list(picks)
            if fresh:
                per = cash / len(fresh)
                for c in fresh:
                    b = stocks[c].bar(d)
                    if b is None or b[0] <= 0 or (new_rules and stocks[c].at_limit(d)[0]):
                        if new_rules:
                            blocked += 1
                        continue
                    hold[c] = per * (1 - fee) / b[0]
                    cash -= per
        nav = cash
        for c in sorted(hold):
            lc = stocks[c].last_close(d)
            if lc is not None:
                nav += hold[c] * lc
        if nav <= 0 and curve:
            nav = curve[-1]
        curve.append(nav)
    return curve, blocked, deferred


def main():
    d = sys.argv[1]
    pat = sys.argv[2] if len(sys.argv) > 2 else "*.json"
    sts = load_st()
    bad = 0
    for f in sorted(glob.glob(os.path.join(d, pat))):
        j = json.load(open(f))
        codes = set()
        for v in j["portfolios"].values():
            codes.update(v)
        stocks = {c: Stock(c, dates, days, last, sts.get(c, False))
                  for c, (dates, days, last) in load_bars(codes, j["start"], j["end"]).items()}
        nav, blocked, deferred = replay(True, j["dates"], j["portfolios"], stocks, j["fee"])
        old, _, _ = replay(False, j["dates"], j["portfolios"], stocks, j["fee"])
        eng = [p[0] for p in j["curve"]]
        worst = max(abs(a - b) for a, b in zip(nav, eng))
        ok = worst < 1e-9 and blocked == j["blocked_buys"] and deferred == j["deferred_sells"]
        bad += not ok
        print("%s %s~%s：%s（逐日净值最大差 %.1e）；买不进 %d/%d、延迟卖出 %d/%d；收益 引擎 %.4f%% / 复核 %.4f%% / 旧口径 %.4f%%" % (
            j["strategy"], j["start"], j["end"], "一致" if ok else "不一致", worst,
            j["blocked_buys"], blocked, j["deferred_sells"], deferred,
            j["total_return"], (nav[-1] - 1) * 100, (old[-1] - 1) * 100))
    sys.exit(1 if bad else 0)


if __name__ == "__main__":
    main()
