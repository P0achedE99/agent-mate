-- 000010_messages_attachment_ref_index 的回滚：只删本迁移建的索引，
-- 不动表结构。先删 GIN 再删 B 树，与 up 顺序相反。

DROP INDEX IF EXISTS idx_messages_attachments_pathops;

DROP INDEX IF EXISTS idx_messages_user_id;
