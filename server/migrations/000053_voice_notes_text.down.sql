-- 000053_voice_notes_text 的回滚：删掉文字来源相关的列、约束与索引，
-- 恢复 000052 时代的表形状。文字速记（source=text）在旧形状里没有合法
-- 表示（segment_count >= 1 且必有录音段），回滚即放弃这部分数据——
-- 先删它们的会议纪要（无外键，手动级联），再删速记本身。

DELETE FROM voice_note_minutes
WHERE voice_note_id IN (SELECT id FROM voice_notes WHERE source = 'text');
DELETE FROM voice_notes WHERE source = 'text';

DROP INDEX IF EXISTS idx_voice_notes_source_conversation;
ALTER TABLE voice_notes DROP CONSTRAINT IF EXISTS ck_voice_notes_segment_count;
ALTER TABLE voice_notes DROP CONSTRAINT IF EXISTS ck_voice_notes_source;
ALTER TABLE voice_notes
    DROP COLUMN IF EXISTS source_conversation_id,
    DROP COLUMN IF EXISTS source;

-- 恢复 000023 的列内 CHECK（含原名与原下限 1）
ALTER TABLE voice_notes ADD CONSTRAINT voice_notes_segment_count_check
    CHECK (segment_count >= 1);
