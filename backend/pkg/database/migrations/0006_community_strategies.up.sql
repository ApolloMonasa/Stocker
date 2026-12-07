-- 0006: 社区策略落地所需的数据表与列
--   daily_bars.pre_close     昨收（除权后口径），用于链式推导复权因子与涨跌停价
--   etf_bars                 ETF 日线（择时 / 轮动 / 配置 / 网格类策略的行情）
--   stock_basics             每日指标截面（股息率 / 市值 / 估值），红利与小市值策略使用
--   strategies 新增列        策略注册表的展示与调度信息（类别、调仓频率、规则说明等）

ALTER TABLE daily_bars ADD COLUMN IF NOT EXISTS pre_close DOUBLE PRECISION NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS etf_bars (
    etf_code   VARCHAR(16) NOT NULL,
    trade_date VARCHAR(10) NOT NULL,
    open       DOUBLE PRECISION NOT NULL,
    high       DOUBLE PRECISION NOT NULL,
    low        DOUBLE PRECISION NOT NULL,
    close      DOUBLE PRECISION NOT NULL,
    volume     BIGINT         NOT NULL DEFAULT 0,
    amount     DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (etf_code, trade_date)
);

CREATE TABLE IF NOT EXISTS stock_basics (
    stock_code    VARCHAR(16) NOT NULL,
    trade_date    VARCHAR(10) NOT NULL,
    close         DOUBLE PRECISION NOT NULL DEFAULT 0,
    pe_ttm        DOUBLE PRECISION NOT NULL DEFAULT 0,
    pb            DOUBLE PRECISION NOT NULL DEFAULT 0,
    dv_ratio      DOUBLE PRECISION NOT NULL DEFAULT 0,
    dv_ttm        DOUBLE PRECISION NOT NULL DEFAULT 0,
    total_share   DOUBLE PRECISION NOT NULL DEFAULT 0,
    float_share   DOUBLE PRECISION NOT NULL DEFAULT 0,
    total_mv      DOUBLE PRECISION NOT NULL DEFAULT 0,
    circ_mv       DOUBLE PRECISION NOT NULL DEFAULT 0,
    turnover_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (stock_code, trade_date)
);
CREATE INDEX IF NOT EXISTS idx_stock_basics_date ON stock_basics (trade_date);

ALTER TABLE strategies
    ADD COLUMN IF NOT EXISTS kind        VARCHAR(16)  NOT NULL DEFAULT 'stock',
    ADD COLUMN IF NOT EXISTS category    VARCHAR(32)  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS rebalance   VARCHAR(16)  NOT NULL DEFAULT 'weekly',
    ADD COLUMN IF NOT EXISTS description VARCHAR(512) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source      VARCHAR(256) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS rule        VARCHAR(512) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS risk        VARCHAR(512) NOT NULL DEFAULT '';
