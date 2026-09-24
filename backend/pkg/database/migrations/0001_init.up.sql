-- 初始 schema：全部业务表 + 默认用户 + 默认策略种子

CREATE TABLE IF NOT EXISTS users (
    id         BIGSERIAL PRIMARY KEY,
    name       VARCHAR(64) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS stocks (
    code       VARCHAR(16) PRIMARY KEY,
    name       VARCHAR(64) NOT NULL DEFAULT '',
    exchange   VARCHAR(8)  NOT NULL DEFAULT '',
    industry   VARCHAR(64) NOT NULL DEFAULT '',
    list_date  VARCHAR(10) NOT NULL DEFAULT '',
    is_st      BOOLEAN      NOT NULL DEFAULT FALSE,
    delisted   BOOLEAN      NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_stocks_exchange ON stocks (exchange);

CREATE TABLE IF NOT EXISTS daily_bars (
    stock_code VARCHAR(16) NOT NULL,
    trade_date VARCHAR(10) NOT NULL,
    open       DOUBLE PRECISION NOT NULL,
    high       DOUBLE PRECISION NOT NULL,
    low        DOUBLE PRECISION NOT NULL,
    close      DOUBLE PRECISION NOT NULL,
    volume     BIGINT         NOT NULL DEFAULT 0,
    amount     DOUBLE PRECISION NOT NULL DEFAULT 0,
    adj_factor DOUBLE PRECISION NOT NULL DEFAULT 1,
    PRIMARY KEY (stock_code, trade_date)
);

CREATE TABLE IF NOT EXISTS index_bars (
    index_code VARCHAR(16) NOT NULL,
    trade_date VARCHAR(10) NOT NULL,
    open       DOUBLE PRECISION NOT NULL,
    high       DOUBLE PRECISION NOT NULL,
    low        DOUBLE PRECISION NOT NULL,
    close      DOUBLE PRECISION NOT NULL,
    volume     BIGINT         NOT NULL DEFAULT 0,
    amount     DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (index_code, trade_date)
);

CREATE TABLE IF NOT EXISTS trade_calendar (
    date    VARCHAR(10) PRIMARY KEY,
    is_open BOOLEAN NOT NULL
);

CREATE TABLE IF NOT EXISTS financial_metrics (
    id            BIGSERIAL PRIMARY KEY,
    stock_code    VARCHAR(16) NOT NULL,
    report_period VARCHAR(10) NOT NULL,
    announce_date VARCHAR(10) NOT NULL DEFAULT '',
    eps           DOUBLE PRECISION NOT NULL DEFAULT 0,
    bps           DOUBLE PRECISION NOT NULL DEFAULT 0,
    roe           DOUBLE PRECISION NOT NULL DEFAULT 0,
    revenue_yoy   DOUBLE PRECISION NOT NULL DEFAULT 0,
    profit_yoy    DOUBLE PRECISION NOT NULL DEFAULT 0,
    gross_margin  DOUBLE PRECISION NOT NULL DEFAULT 0,
    CONSTRAINT uq_fin_code_period UNIQUE (stock_code, report_period)
);
CREATE INDEX IF NOT EXISTS idx_fin_announce ON financial_metrics (announce_date);

CREATE TABLE IF NOT EXISTS strategies (
    id      BIGSERIAL PRIMARY KEY,
    code    VARCHAR(64) NOT NULL,
    name    VARCHAR(128) NOT NULL DEFAULT '',
    params  JSONB        NOT NULL DEFAULT '{}',
    enabled BOOLEAN      NOT NULL DEFAULT TRUE,
    CONSTRAINT uq_strategies_code UNIQUE (code)
);

CREATE TABLE IF NOT EXISTS sync_runs (
    id          BIGSERIAL PRIMARY KEY,
    kind        VARCHAR(32) NOT NULL,
    status      VARCHAR(16) NOT NULL DEFAULT 'running',
    detail      JSONB,
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_sync_runs_kind ON sync_runs (kind);

CREATE TABLE IF NOT EXISTS strategy_runs (
    id          BIGSERIAL PRIMARY KEY,
    strategy_id BIGINT NOT NULL,
    week        VARCHAR(10) NOT NULL DEFAULT '',
    status      VARCHAR(16) NOT NULL DEFAULT 'running',
    detail      JSONB,
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_strategy_runs_sid ON strategy_runs (strategy_id);

CREATE TABLE IF NOT EXISTS recommendations (
    id           BIGSERIAL PRIMARY KEY,
    run_id       BIGINT NOT NULL,
    strategy_id  BIGINT NOT NULL,
    week         VARCHAR(10) NOT NULL,
    stock_code   VARCHAR(16) NOT NULL,
    user_id      BIGINT NOT NULL DEFAULT 1,
    score        DOUBLE PRECISION NOT NULL DEFAULT 0,
    factors      JSONB,
    price_at_rec DOUBLE PRECISION NOT NULL DEFAULT 0,
    buy_price    DOUBLE PRECISION NOT NULL DEFAULT 0,
    ret_1w       DOUBLE PRECISION,
    ret_1m       DOUBLE PRECISION,
    ret_to_date  DOUBLE PRECISION,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_rec_week_strategy_stock UNIQUE (week, strategy_id, stock_code)
);
CREATE INDEX IF NOT EXISTS idx_rec_run ON recommendations (run_id);
CREATE INDEX IF NOT EXISTS idx_rec_week ON recommendations (week);

-- 种子：默认个人用户与默认策略
INSERT INTO users (id, name) VALUES (1, 'apollo')
ON CONFLICT (id) DO NOTHING;

INSERT INTO strategies (code, name, params, enabled)
VALUES ('multi_factor', '多因子等权', '{
  "top_n": 15,
  "industry_cap": 3,
  "weights": {
    "momentum_20": 0.15,
    "momentum_60": 0.15,
    "value": 0.20,
    "quality": 0.20,
    "growth": 0.15,
    "low_vol": 0.15
  }
}'::jsonb, TRUE)
ON CONFLICT (code) DO NOTHING;
