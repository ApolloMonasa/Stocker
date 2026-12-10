CREATE TABLE IF NOT EXISTS sessions (
    digest BYTEA PRIMARY KEY CHECK (octet_length(digest) = 32),
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expiry ON sessions (expires_at);
-- 旧迁移显式插入了 id=1，空库的序列可能尚未前进。
SELECT setval('users_id_seq', GREATEST((SELECT max(id) FROM users), (SELECT last_value FROM users_id_seq)));
