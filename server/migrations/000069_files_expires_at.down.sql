-- 000069_files_expires_at 的回滚：删除新索引与 expires_at 列，恢复 000066
-- 的扫描索引。已写入的保留期随列一起消失（回滚后过期判定退回「image/video
-- 按时间计算」的应用层口径，audio 与对话文档不再过期；此前已被清理的行
-- 保留 expired_at 审计痕迹，不受影响）。

DROP INDEX IF EXISTS idx_files_user_size;
DROP INDEX IF EXISTS idx_files_expire_scan;
CREATE INDEX idx_files_media_expire ON files (created_at)
    WHERE purpose IN ('image', 'video') AND expired_at IS NULL;
ALTER TABLE files DROP COLUMN IF EXISTS expires_at;
