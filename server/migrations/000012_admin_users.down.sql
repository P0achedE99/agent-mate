-- 000012_admin_users 的回滚：只删本迁移加的两列，不动其余结构。

ALTER TABLE users DROP COLUMN IF EXISTS last_login_at;
ALTER TABLE users DROP COLUMN IF EXISTS must_change_password;
