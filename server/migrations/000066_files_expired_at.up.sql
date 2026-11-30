-- 000066_files_expired_at: files 表增加过期清理标记列（对话里的图片和视频只保留 7 天）。
-- 过期判定以时间为准：purpose IN ('image','video') 且 created_at + 7 天 < now()
-- 即不可再访问（应用层判定，7 天保留期是固定口径，不加配置项）。expired_at 是
-- 清理任务「删除对象后」写入的实际清理时刻：写入前对象可能仍在（清理任务每小时
-- 一轮），但访问已经被时间判定拦住（410/11309）；写入后行保留在表里供数据导出
-- 与排障，对象与元数据都不删。

ALTER TABLE files ADD COLUMN expired_at TIMESTAMPTZ NULL;

COMMENT ON COLUMN files.expired_at IS '实际清理时刻（清理任务删除对象后写入）；未过期为 NULL';

-- 清理任务的扫描索引：只覆盖「媒体用途且未清理」的行，按 created_at 正序扫
-- （先到期的先清理），ORDER BY created_at LIMIT 与索引顺序一致。
CREATE INDEX idx_files_media_expire ON files (created_at)
    WHERE purpose IN ('image', 'video') AND expired_at IS NULL;
