-- 000053_voice_notes_text：速记支持「文字来源」（主对话第二棒）。
--   - voice_notes.source：速记的文字从哪来——audio 录音转写（现状默认）或
--     text 直接粘贴的文字（对话里说「记一下……」经 POST /voice-notes/from-text
--     落库）。文字速记没有录音段：segment_count=0、duration_ms=0，创建即
--     ready（transcribed_at 落创建时间），后续润色与会议纪要走既有路径。
--   - voice_notes.source_conversation_id：文字速记在哪个会话里记下的
--     （可空、无外键），供追溯与后续「回到对话」类功能定位来源。
--   - segment_count 的检查约束从 >= 1 放宽到 >= 0：原约束（000023 的列内
--     CHECK，自动命名为 voice_notes_segment_count_check）会把「没有录音的
--     速记」挡在库外。约束换成显式命名，down 按原名重建。

ALTER TABLE voice_notes
    ADD COLUMN source VARCHAR(16) NOT NULL DEFAULT 'audio',
    ADD COLUMN source_conversation_id UUID;

-- 文字来源只有两种取值；录音速记的存量行经 DEFAULT 落成 audio
ALTER TABLE voice_notes ADD CONSTRAINT ck_voice_notes_source
    CHECK (source IN ('audio', 'text'));

-- 放宽段数下限：文字速记没有录音段（0 段合法）。先删 000023 的列内
-- CHECK（自动命名稳定为 voice_notes_segment_count_check），换显式命名
ALTER TABLE voice_notes DROP CONSTRAINT voice_notes_segment_count_check;
ALTER TABLE voice_notes ADD CONSTRAINT ck_voice_notes_segment_count
    CHECK (segment_count >= 0);

-- 按来源会话找速记（追溯「这条速记是在哪个对话里记的」）
CREATE INDEX idx_voice_notes_source_conversation ON voice_notes (source_conversation_id);

COMMENT ON COLUMN voice_notes.source IS '文字来源：audio 录音转写（默认）/ text 直接粘贴的文字（无录音段，创建即就绪）';
COMMENT ON COLUMN voice_notes.source_conversation_id IS '记下该速记的会话 ID（conversations.id，不建外键）；对话里创建时记录，页面手动创建为 NULL';
