-- 000008_folders 的回滚：删除文件夹相关列、索引与表。
DROP INDEX IF EXISTS idx_conversations_user_folder;
ALTER TABLE conversations DROP COLUMN IF EXISTS folder_id;
DROP INDEX IF EXISTS idx_folders_user;
DROP TABLE IF EXISTS folders;
