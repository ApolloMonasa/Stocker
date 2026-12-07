-- 0005_auth：账号体系——users 表增加口令散列与用户名唯一索引。
-- 明确不做验证码/邮箱：注册即写库、登录即发 token（课程设计范围）。
ALTER TABLE users ADD COLUMN IF NOT EXISTS password_hash TEXT NOT NULL DEFAULT '';

-- 用户名唯一（历史数据可能重名：先建普通索引去重后再加唯一约束不现实，
-- 个人系统默认无重名数据，直接建唯一索引；若线上已有重名会失败并提示人工处理）
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_name ON users (name);

-- 默认个人用户（v1 鉴权桩一直使用的 id=1），无口令不可登录
INSERT INTO users (id, name, password_hash) VALUES (1, 'default', '')
ON CONFLICT (id) DO NOTHING;
