-- 000012_admin_users: 邀请制改造的后端数据。
--   must_change_password：管理员创建/重置密码后置真，用户首次登录必须
--   先改密码（改密成功置假）。引导与管理员创建的管理员账号为假。
--   last_login_at：最近登录时间（可空，尚未登录过为 NULL），登录成功时
--   尽力更新，失败不影响登录；管理员用户列表展示用。

ALTER TABLE users ADD COLUMN must_change_password BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN last_login_at TIMESTAMPTZ;

COMMENT ON COLUMN users.must_change_password IS '为真时登录后必须先改密码，除少数接口外全部拒绝（403/11109）';
COMMENT ON COLUMN users.last_login_at IS '最近一次成功登录的时间，尚未登录过为 NULL';
