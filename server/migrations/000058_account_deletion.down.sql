-- 000058 的 down：先硬删已注销（deleted_at 非空）的用户行与其设备行——
-- 这些账号的业务数据已被部分或全部清理，无法恢复，「复活」只会留下一个
-- 能重新登录、数据残缺的账号，比删除更危险；邀请码里指向这些用户的
-- 引用一并置空；进度表随后整体收回。
UPDATE invites SET used_by = NULL
WHERE used_by IN (SELECT id FROM users WHERE deleted_at IS NOT NULL);

DELETE FROM devices
WHERE user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL);
DELETE FROM users WHERE deleted_at IS NOT NULL;

DROP INDEX IF EXISTS idx_account_purges_state;
DROP TABLE IF EXISTS account_purges;

ALTER TABLE users
    DROP COLUMN IF EXISTS deleted_at;
