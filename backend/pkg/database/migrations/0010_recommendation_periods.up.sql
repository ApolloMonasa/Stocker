-- 同一 ISO 周可能同时有周一月末和周五两份名单。每份名单从自己的决策日找下一开市日。
CREATE OR REPLACE VIEW recommendation_periods AS
SELECT r.id AS run_id, r.strategy_id, r.week, d.date AS decision_date, n.buy_date,
       (n.buy_date IS NULL OR n.buy_date >= to_char(w.monday + 7, 'YYYY-MM-DD'))
       AND (SELECT max(date) FROM trade_calendar) >= to_char(w.monday + 4, 'YYYY-MM-DD') AS final_week_day
FROM strategy_runs r
JOIN trade_calendar d ON d.date = r.detail->>'data_date' AND d.is_open
CROSS JOIN LATERAL (SELECT date_trunc('week', d.date::date)::date AS monday) w
CROSS JOIN LATERAL (
    SELECT min(date) AS buy_date FROM trade_calendar WHERE is_open AND date > d.date
) n
WHERE r.status = 'success' AND r.week = to_char(d.date::date, 'IYYY-"W"IW');

-- 升级与每日跟踪共用此计算。缺少正确的开盘时也更新，清除原来用错日期的旧收益。
CREATE OR REPLACE FUNCTION refresh_recommendation_returns(as_of text, monthly_only boolean)
RETURNS bigint LANGUAGE sql AS $$
    WITH open_days AS (
        SELECT date, lead(date, 5) OVER days AS week_end, lead(date, 20) OVER days AS month_end
        FROM trade_calendar WHERE is_open AND date <= as_of
        WINDOW days AS (ORDER BY date)
    ), prices AS (
        SELECT r.id, b.open * b.adj_factor AS basis, last_bar.adj_factor AS latest_factor,
               w.close * w.adj_factor AS week_close, m.close * m.adj_factor AS month_close,
               last_bar.close * last_bar.adj_factor AS latest_close
        FROM recommendations r JOIN strategies s ON s.id = r.strategy_id
        LEFT JOIN recommendation_periods p ON p.run_id = r.run_id AND p.strategy_id = r.strategy_id AND p.week = r.week
        LEFT JOIN open_days d ON d.date = p.buy_date
        LEFT JOIN daily_bars b ON b.stock_code = r.stock_code AND b.trade_date = d.date
                              AND b.open > 0 AND b.adj_factor > 0
        LEFT JOIN daily_bars w ON w.stock_code = r.stock_code AND w.trade_date = d.week_end
                              AND w.close > 0 AND w.adj_factor > 0
        LEFT JOIN daily_bars m ON m.stock_code = r.stock_code AND m.trade_date = d.month_end
                              AND m.close > 0 AND m.adj_factor > 0
        LEFT JOIN LATERAL (
            SELECT close, adj_factor FROM daily_bars
            WHERE stock_code = r.stock_code AND trade_date BETWEEN d.date AND as_of
              AND close > 0 AND adj_factor > 0
            ORDER BY trade_date DESC LIMIT 1
        ) last_bar ON true
        WHERE s.rebalance = 'monthly' OR (NOT monthly_only AND p.final_week_day)
    ), returns AS (
        SELECT id, coalesce(basis / latest_factor, 0) AS buy_price,
               (week_close / basis - 1) * 100 AS ret_1w, (month_close / basis - 1) * 100 AS ret_1m,
               (latest_close / basis - 1) * 100 AS ret_to_date FROM prices
    ), updated AS (
        UPDATE recommendations r
        SET buy_price = v.buy_price, ret_1w = v.ret_1w, ret_1m = v.ret_1m, ret_to_date = v.ret_to_date
        FROM returns v WHERE r.id = v.id
          AND (r.buy_price, r.ret_1w, r.ret_1m, r.ret_to_date)
              IS DISTINCT FROM (v.buy_price, v.ret_1w, v.ret_1m, v.ret_to_date)
        RETURNING r.id
    ) SELECT count(*) FROM updated;
$$;

SELECT refresh_recommendation_returns(to_char(now() AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD'), true);
