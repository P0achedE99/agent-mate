-- 000068_drop_global_providers 的回滚：恢复全局渠道与两个渠道开关。
-- 依据 up 留下的簿记表精确还原：
--   * 被归还的渠道行：user_id 置回 NULL、恢复原名、默认标记清空（全局渠道
--     历史上恒无默认标记；改名后缀也一并去掉）。注意：会覆盖迁移后管理员
--     对被归还渠道的改名与默认标记——这是精确还原全局行原状的代价；
--   * 被删除的设置行：按簿记的原值插回。

UPDATE providers p
SET user_id = NULL,
    is_default = false,
    name = b.old_name,
    updated_at = now()
FROM mig_000068_reclaimed_providers b
WHERE p.id = b.provider_id;

INSERT INTO system_settings (key, value)
SELECT key, value FROM mig_000068_removed_settings
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now();

-- 列注释还原 000060 的全局渠道语义
COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）；NULL 表示全局渠道（所有用户可用，仅管理员可管理）';

DROP TABLE IF EXISTS mig_000068_removed_settings;
DROP TABLE IF EXISTS mig_000068_reclaimed_providers;
