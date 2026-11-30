-- 000014_conversation_memory: 会话级记忆开关与抽取水位（记忆功能的对话侧挂钩）。
-- memory_enabled：会话级开关「本对话不使用记忆」，关闭后不领取抽取也不注入召回。
-- memory_extracted_until：已抽取到的消息水位（消息 ID，uuid v7 时间有序）。
-- memory_extract_scheduled_until：在途抽取任务的截止消息；非空表示有任务在途，
--   领取互斥靠「带此列 IS NULL 条件的更新语句看影响行数」实现。
-- memory_extract_failures / memory_extract_next_attempt_at：失败退避。

ALTER TABLE conversations
    ADD COLUMN memory_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN memory_extracted_until UUID,
    ADD COLUMN memory_extract_scheduled_until UUID,
    ADD COLUMN memory_extract_failures INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN memory_extract_next_attempt_at TIMESTAMPTZ;

-- 领取扫描的偏索引：开启记忆、无在途任务的会话才可能被领取
CREATE INDEX idx_conversations_memory_claim ON conversations (memory_extract_next_attempt_at)
    WHERE memory_enabled AND memory_extract_scheduled_until IS NULL;

COMMENT ON COLUMN conversations.memory_enabled IS '本对话是否使用记忆：为假时不领取记忆抽取、不注入召回；新建缺省为真，会话级开关供用户关闭单个对话的记忆';
COMMENT ON COLUMN conversations.memory_extracted_until IS '记忆已抽取到的消息水位（messages.id）；NULL 表示从未抽取过';
COMMENT ON COLUMN conversations.memory_extract_scheduled_until IS '在途抽取任务的截止消息 ID（messages.id）；非空表示任务在途，完成或失败后清除';
COMMENT ON COLUMN conversations.memory_extract_failures IS '连续抽取失败次数；成功清零，达到 3 次放弃这一批并推进水位';
COMMENT ON COLUMN conversations.memory_extract_next_attempt_at IS '下次允许领取抽取的时间（失败后按 2 的失败次数方分钟退避）；NULL 表示立即可领取';
