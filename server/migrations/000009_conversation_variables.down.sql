-- 000009_conversation_variables 的回滚：删除会话的提示词变量列。
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS ck_conversations_variables_object;
ALTER TABLE conversations DROP COLUMN IF EXISTS variables;
