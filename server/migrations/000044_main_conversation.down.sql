-- 000044_main_conversation 的回滚：删掉本迁移加的索引与列，恢复到 000043
-- 的表形状。主对话标记、消息来源 / 卡片 / 幂等键、待办来源会话随列一起
-- 丢弃（回滚即放弃主对话与主动消息功能的数据）；automations 的两个预留列
-- 尚未启用，直接删除无数据损失。

DROP INDEX IF EXISTS idx_automations_deliver_conversation;
ALTER TABLE automations DROP COLUMN IF EXISTS deliver_to_conversation;
ALTER TABLE automations DROP COLUMN IF EXISTS conversation_id;

DROP INDEX IF EXISTS idx_tasks_source_conversation;
ALTER TABLE tasks DROP COLUMN IF EXISTS source_conversation_id;

DROP INDEX IF EXISTS idx_messages_conversation_dedupe;
ALTER TABLE messages DROP COLUMN IF EXISTS dedupe_key;
ALTER TABLE messages DROP COLUMN IF EXISTS card;
ALTER TABLE messages DROP CONSTRAINT IF EXISTS ck_messages_origin;
ALTER TABLE messages DROP COLUMN IF EXISTS origin;

DROP INDEX IF EXISTS idx_conversations_user_main;
ALTER TABLE conversations DROP COLUMN IF EXISTS is_main;
