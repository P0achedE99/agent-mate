-- 000046_voice_note_minutes 的回滚：先删检查约束与形状函数，再删表（回滚
-- 即放弃会议纪要数据；已建成的待办属于 todo 模块，不受影响）。

ALTER TABLE voice_note_minutes
    DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_topics,
    DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_decisions,
    DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_items;

DROP TABLE IF EXISTS voice_note_minutes;

DROP FUNCTION IF EXISTS voice_note_minutes_list_shape_ok(JSONB, INT, INT);
DROP FUNCTION IF EXISTS voice_note_minutes_items_shape_ok(JSONB);
