-- 000014_conversation_memory 的回滚：删除记忆开关与抽取水位相关列和索引。
DROP INDEX IF EXISTS idx_conversations_memory_claim;
ALTER TABLE conversations
    DROP COLUMN IF EXISTS memory_extract_next_attempt_at,
    DROP COLUMN IF EXISTS memory_extract_failures,
    DROP COLUMN IF EXISTS memory_extract_scheduled_until,
    DROP COLUMN IF EXISTS memory_extracted_until,
    DROP COLUMN IF EXISTS memory_enabled;
