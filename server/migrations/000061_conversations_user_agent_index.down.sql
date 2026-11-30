-- 000061_conversations_user_agent_index 的回滚：只新增了一个索引，直接删除。
DROP INDEX IF EXISTS idx_conversations_user_agent;
