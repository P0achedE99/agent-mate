-- 000001_init 的回滚。
-- 本库为本项目专用，drop 扩展不影响其他项目；如曾在本库外使用该扩展请自行评估。
DROP TABLE IF EXISTS system_settings;
DROP EXTENSION IF EXISTS vector;
