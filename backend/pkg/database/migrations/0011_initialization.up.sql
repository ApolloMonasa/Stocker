-- 只存能力开关，供策略服务判断提示语。凭证由行情服务独立保管。
CREATE TABLE IF NOT EXISTS market_source_status (
    provider TEXT PRIMARY KEY,
    enabled  BOOLEAN NOT NULL
);

-- 网关记录跨服务的初始化步骤，具体同步记录仍由行情服务维护。
CREATE TABLE IF NOT EXISTS initialization_runs (
    id BIGSERIAL PRIMARY KEY,
    status TEXT NOT NULL,
    steps JSONB NOT NULL DEFAULT '[]',
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_initialization ON initialization_runs(status) WHERE status = 'running';
