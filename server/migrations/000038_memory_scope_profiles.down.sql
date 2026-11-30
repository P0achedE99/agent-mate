-- 000038_memory_scope_profiles 的回滚：删除 user_profiles 表，移除
-- memories.agent_id 与 agents.memory_scope，并把 memories 的唯一约束
-- 还原为 (user_id, content_hash)。

DROP TABLE IF EXISTS user_profiles;

DROP INDEX IF EXISTS idx_memories_user_agent_status;
ALTER TABLE memories DROP CONSTRAINT IF EXISTS uq_memories_user_agent_content_hash;

-- 还原原唯一约束 (user_id, content_hash) 前先清理跨池重复行：
-- 全局池（agent_id IS NULL）优先保留；其次保留最近更新的一条独立池记忆，
-- 删掉其余重复的独立池记忆，避免重建 uq_memories_user_content_hash 报唯一冲突。
DELETE FROM memories
WHERE id IN (
    SELECT id FROM (
        SELECT id,
               ROW_NUMBER() OVER (
                   PARTITION BY user_id, content_hash
                   ORDER BY (agent_id IS NULL) DESC, updated_at DESC, id DESC
               ) AS rn
        FROM memories
    ) ranked
    WHERE rn > 1
);

ALTER TABLE memories DROP COLUMN IF EXISTS agent_id;
ALTER TABLE memories ADD CONSTRAINT uq_memories_user_content_hash UNIQUE (user_id, content_hash);

COMMENT ON COLUMN memories.content_hash IS '规范化正文的 SHA-256 哈希，用于精确去重；(user_id, content_hash) 唯一';

-- 列上的 CHECK 约束随列一起消失
ALTER TABLE agents DROP COLUMN IF EXISTS memory_scope;
