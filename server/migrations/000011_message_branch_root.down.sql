-- 000011_message_branch_root 的回滚：删除父消息索引与分支链根标记列。
DROP INDEX IF EXISTS idx_messages_parent_message_id;
ALTER TABLE messages DROP COLUMN IF EXISTS is_root;
