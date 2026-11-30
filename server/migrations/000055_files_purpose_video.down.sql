-- 000055 的回滚：恢复 000005 的用途约束（不含 video）。
-- 回滚前先删掉 purpose = video 的文件记录——否则重建原约束会失败；对象存储里
-- 对应的成片对象不在这里删除（需要时由运维清理），这是不可逆的部分。

DELETE FROM files WHERE purpose = 'video';

ALTER TABLE files DROP CONSTRAINT ck_files_purpose;
ALTER TABLE files ADD CONSTRAINT ck_files_purpose CHECK (purpose IN ('image', 'document', 'avatar', 'audio'));

COMMENT ON CONSTRAINT ck_files_purpose ON files IS '文件用途';
