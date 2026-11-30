-- 000068_drop_global_providers: 移除「全局渠道 / 全局兜底」功能的数据痕迹。
-- 产品决定：所有模型调用只用用户自己的渠道；全局渠道行不删行、不删密钥，
-- 一律归还给其创建者（管理员）变成私有渠道；两个渠道开关的设置行删除。
--
-- 全局渠道（providers.user_id IS NULL）没有记录创建人（管理员直接创建），
-- 统一归还给「最早创建的启用中管理员」（与引导建管理员的口径一致）。
-- 归还撞上该管理员同名渠道时（idx_providers_user_name 是 NULLS NOT
-- DISTINCT 唯一索引）追加剧后缀改名，保证迁移可完成且不丢行。
--
-- 为了让 down 能精确还原，迁移先建两张簿记表：记下被归还的渠道行（含
-- 改名前的原名）与被删除的设置行原值。

-- 簿记：被归还的全局渠道（id 为主键；old_name 是归还前的原名）。
CREATE TABLE mig_000068_reclaimed_providers (
    provider_id UUID PRIMARY KEY,
    old_name    TEXT NOT NULL
);

-- 簿记：被删除的设置行原值（down 按它还原）。
CREATE TABLE mig_000068_removed_settings (
    key   TEXT PRIMARY KEY,
    value JSONB NOT NULL
);

-- 先记后改：全局渠道行入库簿记（含撞名时要用到的原名）。
INSERT INTO mig_000068_reclaimed_providers (provider_id, old_name)
SELECT id, name FROM providers WHERE user_id IS NULL;

-- 先记后改：两个开关的设置行入库簿记（不存在的行为不产生簿记行）。
INSERT INTO mig_000068_removed_settings (key, value)
SELECT key, value FROM system_settings
WHERE key IN ('allow_user_providers', 'global_provider_fallback');

-- 删除两个开关的设置行（代码侧的注册表已移除这两个键）。
DELETE FROM system_settings
WHERE key IN ('allow_user_providers', 'global_provider_fallback');

-- 归还全局渠道给最早创建的启用中管理员；撞名时追加剧后缀改名。改名前先把
-- 原名按字符截到 50：后缀本身有 13 个字符（「（全局 ＋ 8 位短 ID ＋ ）」），
-- 应用层渠道名称上限 64 字符，不截断的话超长原名会拼出非法名称。
UPDATE providers p
SET user_id = a.id,
    is_default = false,  -- 全局渠道历史上恒无默认标记；归还不替用户选默认
    name = CASE WHEN EXISTS (
                SELECT 1 FROM providers q
                WHERE q.user_id = a.id AND q.name = p.name AND q.id <> p.id)
           THEN left(p.name, 50) || '（全局 ' || left(replace(p.id::text, '-', ''), 8) || '）'
           ELSE p.name END,
    updated_at = now()
FROM (
    SELECT id FROM users
    WHERE role = 'admin' AND status = 'active' AND deleted_at IS NULL
    ORDER BY created_at ASC, id ASC
    LIMIT 1
) a
WHERE p.user_id IS NULL;

-- 列注释去掉「NULL 表示全局渠道」的旧语义：归还后正常情况不再有 NULL 行；
-- 极端兜底留下的孤儿 NULL 行应用层已不再读取（见下方说明）。
COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）；全局渠道已随 000068 移除，残留的 NULL 行是极端兜底的孤儿行，应用层不再读取';

-- 极端兜底：库里没有任何启用中的管理员（理论上不可达——引导保证至少一个），
-- 这些行保持 user_id IS NULL；应用层已不再识别全局渠道，行不会被解析。
-- 不强行删行：产品决定是「不删行、不删密钥」。
