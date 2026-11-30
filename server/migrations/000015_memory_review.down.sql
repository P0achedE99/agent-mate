-- 000015_memory_review 的回滚：删掉本轮新增的三列。
ALTER TABLE memories DROP COLUMN IF EXISTS embedding_model;
ALTER TABLE memories DROP COLUMN IF EXISTS manually_edited;
ALTER TABLE memory_settings DROP COLUMN IF EXISTS cleared_at;
