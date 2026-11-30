-- 000060_providers_global 的回滚：全局渠道无处安放，先删除 user_id 为 NULL
-- 的行，再恢复 000004 时代的 NOT NULL 约束、旧唯一索引与列注释。
-- 注意：删除全局渠道行后，引用过它们的记录会悬空（指向已删除的渠道 ID），
-- 涉及 agents.model_config（JSONB）、knowledge_bases.embedding_provider_id、
-- image_jobs.provider_id、video_jobs.provider_id 与 usage_logs.provider_id
--（本就允许指向任意渠道 ID，无外键约束）。后果：解析会报 11205（没有可用
-- 渠道）、知识库重建索引会失败、用量统计的渠道名回退占位文案；回滚前应先
-- 在业务侧把这些引用改到用户的自有渠道。
DELETE FROM providers WHERE user_id IS NULL;

DROP INDEX IF EXISTS idx_providers_user_name;
CREATE UNIQUE INDEX idx_providers_user_name ON providers (user_id, name);

ALTER TABLE providers ALTER COLUMN user_id SET NOT NULL;

COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN providers.is_default IS '是否为该用户在某能力下的默认渠道；每能力至多一个，由应用层保证';
