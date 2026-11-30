-- 000005_files 的回滚：删除文件元数据表（MinIO 里的对象不受影响，
-- 需另行清理，本迁移只管数据库）。
DROP TABLE IF EXISTS files;
