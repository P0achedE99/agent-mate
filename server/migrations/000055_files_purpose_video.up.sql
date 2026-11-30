-- 000055_files_purpose_video: files 表的用途约束放开 video（服务端生成的成片）。
-- 生视频模块把成片经文件模块的 SaveBytes 以 purpose = video 入库，但 000005 的
-- ck_files_purpose 只允许 image / document / avatar / audio，真实联调时插入
-- files 触发 SQLSTATE 23514（约束冲突），成片下载成功却保存失败（任务置失败，
-- 而上游已经计费）。文件模块的校验规则早已包含 video（只允许内部 SaveBytes，
-- 对外上传接口拒绝 purpose = video），这里是补上缺失的数据库一侧。

ALTER TABLE files DROP CONSTRAINT ck_files_purpose;
ALTER TABLE files ADD CONSTRAINT ck_files_purpose
    CHECK (purpose IN ('image', 'document', 'avatar', 'audio', 'video'));

COMMENT ON CONSTRAINT ck_files_purpose ON files IS
    '文件用途：image 图片、document 文档、avatar 头像、audio 音频、video 服务端生成的成片（不对外开放上传）';
