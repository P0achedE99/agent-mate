-- 000018_conversation_summary 的回滚：与 up 严格互逆，恢复 000007 原有的
-- rolling_summary 列（含列注释）并删掉四个摘要新列。

ALTER TABLE conversations
    ADD COLUMN rolling_summary TEXT NOT NULL DEFAULT '',
    DROP COLUMN IF EXISTS summary_msg_count,
    DROP COLUMN IF EXISTS summary_claimed_at,
    DROP COLUMN IF EXISTS summary_upto_message_id,
    DROP COLUMN IF EXISTS summary_text;

COMMENT ON COLUMN conversations.rolling_summary IS
    '滚动摘要：历史消息超出上下文窗口时，被挤出的内容压缩成一段摘要存这里，随对话滚动更新';
