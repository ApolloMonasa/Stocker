-- 0007: 每日指标（Tushare daily_basic）的调用记账与截面完成标记。
-- 该接口免费档限 1 次/分钟、1 次/小时、5 次/天（滚动 24 小时），且被拒的调用同样计数：
--   api_calls         每次调用记一行，按最近 24 小时统计——CLI 与服务、重启前后共用同一本账
--   api_backoffs      被接口限频后的退避期限
--   stock_basic_days  每个截面日期的行数与是否取完（超过单次 6000 行上限时要分多次取）
CREATE TABLE IF NOT EXISTS api_calls (
    id        BIGSERIAL PRIMARY KEY,
    api_name  VARCHAR(32) NOT NULL,
    called_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_api_calls_api_time ON api_calls (api_name, called_at);

-- 接口限频后的退避：到 until 之前不再调用（定时任务每次先看它，避免反复被拒）
CREATE TABLE IF NOT EXISTS api_backoffs (
    api_name VARCHAR(32) PRIMARY KEY,
    until_at  TIMESTAMPTZ NOT NULL,
    reason    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS stock_basic_days (
    trade_date VARCHAR(10) PRIMARY KEY,
    rows       INTEGER NOT NULL DEFAULT 0,
    complete   BOOLEAN NOT NULL DEFAULT FALSE,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT to_timestamp(0)
);

-- 此前已经整日入库的截面视为已完成
INSERT INTO stock_basic_days (trade_date, rows, complete, fetched_at)
SELECT trade_date, COUNT(*), TRUE, NOW() FROM stock_basics GROUP BY trade_date
ON CONFLICT (trade_date) DO NOTHING;
