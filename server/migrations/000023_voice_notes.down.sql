-- 000023_voice_notes 的回滚：删除速记模块的两张表与标签形状检查函数。
-- 表内无跨模块外键，直接 DROP 即可。

DROP TABLE IF EXISTS voice_note_segments;
DROP TABLE IF EXISTS voice_notes;
DROP FUNCTION IF EXISTS voice_notes_tags_shape_ok(JSONB);
