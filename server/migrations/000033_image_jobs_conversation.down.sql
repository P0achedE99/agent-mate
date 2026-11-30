-- 000033 的回滚：删除会话关联列与反查索引，与 up 顺序相反。

DROP INDEX IF EXISTS idx_image_jobs_conversation;

ALTER TABLE image_jobs
    DROP COLUMN IF EXISTS message_id,
    DROP COLUMN IF EXISTS conversation_id;
