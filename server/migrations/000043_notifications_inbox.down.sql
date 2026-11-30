-- 000043_notifications_inbox 的回滚：删掉收件箱的两个索引、枚举检查约束
-- 与三个状态列，恢复到 000028 的 notifications 表形状。归档与处理状态
-- 随列一起丢弃（回滚即放弃收件箱功能的数据）。

DROP INDEX IF EXISTS idx_notifications_user_type_resolved;
DROP INDEX IF EXISTS idx_notifications_user_archived_created;

ALTER TABLE notifications DROP CONSTRAINT IF EXISTS ck_notifications_resolution;

ALTER TABLE notifications
    DROP COLUMN IF EXISTS resolution,
    DROP COLUMN IF EXISTS resolved_at,
    DROP COLUMN IF EXISTS archived_at;
