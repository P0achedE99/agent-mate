-- 000066_files_expired_at 的回滚：删除清理任务扫描索引与过期标记列。
-- 已标记的清理痕迹随列一起消失（该列只是审计信息，删除后清理任务不再
-- 重复扫描这些行——时间判定依然会拦住到期文件的访问）。

DROP INDEX IF EXISTS idx_files_media_expire;
ALTER TABLE files DROP COLUMN IF EXISTS expired_at;
