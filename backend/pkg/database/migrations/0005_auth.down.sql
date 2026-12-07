DROP INDEX IF EXISTS idx_users_name;
ALTER TABLE users DROP COLUMN IF EXISTS password_hash;
