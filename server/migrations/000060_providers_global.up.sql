-- 000060_providers_global: 服务渠道支持全局渠道（providers.user_id 改为可空）。
-- user_id 为 NULL 表示全局渠道：所有用户可用、只读，仅管理员可管理与删除。
-- 用户渠道的语义不变。不建跨模块外键（模块间只经 service 接口协作）。

ALTER TABLE providers ALTER COLUMN user_id DROP NOT NULL;

-- user_id 可空后，全局渠道之间同名仍然要唯一：PG15+ 的 NULLS NOT DISTINCT
-- 让唯一索引把 NULL 也视为相等值（NULL == NULL 参与判重）；不同用户的同名
-- 渠道依旧互不冲突（非空值按原语义比较）。
DROP INDEX IF EXISTS idx_providers_user_name;
CREATE UNIQUE INDEX idx_providers_user_name ON providers (user_id, name) NULLS NOT DISTINCT;

-- 列注释随语义更新；is_default 原注释「每能力至多一个」与实现不符，一并改正：
-- 默认标记按用户隔离（每用户至多一个默认，应用层保证；设置新的会清除该用户
-- 其它渠道的默认标记，不限能力），全局渠道不参与默认标记
COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）；NULL 表示全局渠道（所有用户可用，仅管理员可管理）';
COMMENT ON COLUMN providers.is_default IS '是否为所属用户的默认渠道；每用户至多一个默认（设置新的会清除该用户其它渠道的默认标记，不限能力），由应用层保证；全局渠道不参与默认标记';
