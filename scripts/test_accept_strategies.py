"""验收脚本回归用例：通过注册表里三类策略的正常入口验证报告和退出码。"""
import importlib.util
import io
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("accept_strategies", Path(__file__).with_name("accept-strategies.py"))
accept = importlib.util.module_from_spec(spec)
spec.loader.exec_module(accept)


class BacktestAcceptanceTest(unittest.TestCase):
    def run_listing(self, report):
        strategies = [{"kind": kind, "code": kind, "name": kind} for kind in ("stock", "etf", "event")]

        def get(_base, path, **_kwargs):
            if path == "/strategies":
                data = {"strategies": strategies}
            elif path.startswith("/etf-strategies/"):
                data = {"signal": {"date": "2026-12-04", "kind": "cash"}, "backtest": report}
            elif path.startswith(("/backtest?", "/limit-up/backtest?")):
                data = report
            else:
                data = {}
            return data, None, 0

        output = io.StringIO()
        args = SimpleNamespace(base="", start="2026-11-02", end="2026-12-04", recommendation_samples=False)
        with patch.object(accept, "get", get), redirect_stdout(output), self.assertRaises(SystemExit) as exit_:
            accept.check_all(args)
        return exit_.exception.code, output.getvalue()

    def test_omitted_zero_matches_explicit_zero(self):
        report = {"ok": True, "equity_curve": [{"date": "2026-12-04", "strategy": 1}]}
        code, output = self.run_listing(report)
        self.assertEqual(code, 0)
        self.assertEqual(output.count("+0.0%"), 3)
        self.assertIn("空仓", output)
        self.assertEqual((code, output), self.run_listing(dict(report, total_return=0, max_drawdown=0)))
        self.assertEqual(self.run_listing(dict(report, total_return=2.5))[1].count("+2.5%"), 3)

    def test_failed_or_missing_report(self):
        for report in (None, {}, {"ok": True}, {"ok": True, "equity_curve": [{}]},
                       {"ok": False, "message": "数据不足"}, {"total_return": 1}):
            with self.subTest(report=report):
                code, output = self.run_listing(report)
                self.assertEqual(code, 1)
                self.assertIn("失败数：3", output)


    def test_reference_samples_detect_wrong_dates_and_returns(self):
        def get(_base, path):
            params = accept.urllib.parse.parse_qs(accept.urllib.parse.urlsplit(path).query)
            week, strategy = params["week"][0], params["strategy"][0]
            data = {"week": week}
            if strategy == "high_div":
                data.update(decision_date="2026-06-30", buy_date="2026-07-06",
                            recommendations=[{"stock_code": "601398", "ret_week": 0}])
            return data, None, 0
        with patch.object(accept, "get", get):
            errors = "\n".join(accept.recommendation_sample_errors(""))
        for field in ("buy_date", "601398 ret_week", "601398 ret_month", "601398 ret_to_date"):
            self.assertIn(f"high_div 2026-W27 {field}", errors)
        self.assertIn("low_vol 2026-W49 count", errors)
        self.assertNotIn("2026-W38", errors)


if __name__ == "__main__":
    unittest.main()
