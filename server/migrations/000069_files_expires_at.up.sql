-- 000069_files_expires_at: files 表把「预计过期时刻」从应用层计算改为落库列，
-- 并把 7 天保留期从 image/video 扩展到 audio（速记录音等语音文件）与对话用的
-- document 附件；知识库引用的文档不过期（expires_at 置 NULL，由知识库模块经
-- 文件 service 的 MarkPersistent 写入）。过期判定以时间为准：expires_at 非空且
-- 已过时刻即不可再访问（应用层判定，7 天保留期是固定口径，不加配置项）。
-- expired_at 仍是清理任务「删除对象后」写入的实际清理时刻，含义不变。

ALTER TABLE files ADD COLUMN expires_at TIMESTAMPTZ NULL;

COMMENT ON COLUMN files.expires_at IS '预计过期时刻（created_at + 7 天）；NULL 表示长期保留（知识库文档、头像）';

-- 存量回填（幂等，只在迁移里跑一次）：
-- 1) 媒体用途（含此前不过期的 audio）一律给 7 天保留期——时间判定会让
--    已超过 7 天的旧文件即刻不可访问（与 000066 上线时 image/video 的口径一致）；
UPDATE files SET expires_at = created_at + INTERVAL '7 days'
 WHERE purpose IN ('image', 'video', 'audio');

-- 2) document 只给「当前没有被知识库文档引用」的行：知识库引用的源文件
--    长期保留（迁移不能建跨模块外键，这里只做一次性数据回填判断）。
UPDATE files f SET expires_at = f.created_at + INTERVAL '7 days'
 WHERE f.purpose = 'document'
   AND NOT EXISTS (SELECT 1 FROM knowledge_documents kd WHERE kd.file_id = f.id);

-- 清理任务的扫描索引换成按 expires_at 口径（000066 的条件只覆盖
-- image/video，不再匹配「audio + 对话文档」的新范围）：键列与扫描查询的
-- expires_at 过滤一致，行被清理（写 expired_at）后自动离开索引，扫描集
-- 始终是「待清理」的小子集，排序（created_at, id）在子集内内存完成。
DROP INDEX IF EXISTS idx_files_media_expire;
CREATE INDEX idx_files_expire_scan ON files (expires_at)
    WHERE expired_at IS NULL AND expires_at IS NOT NULL;

-- 单用户存储用量（SUM(size_bytes)）与按用户清单查询的覆盖索引。
CREATE INDEX idx_files_user_size ON files (user_id) INCLUDE (size_bytes);
