-- 0008: ETF 日线的复权因子。
-- ETF 份额拆分在不复权价上就是"腰斩"（2026 年通信 ETF 拆了两次、半导体 ETF 拆了一次），
-- 分红、份额折算也会留下价格缺口；回测与信号要用前复权价（原始价 × 当日因子 ÷ 最新因子），网格计划用实际价格。
-- 因子 = 前复权收盘 ÷ 不复权收盘（必须是前复权：腾讯给 ETF 的后复权带加性分量，不是乘法口径）；0 表示还不知道。
ALTER TABLE etf_bars ADD COLUMN IF NOT EXISTS adj_factor DOUBLE PRECISION NOT NULL DEFAULT 0;
