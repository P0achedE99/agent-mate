-- 000023_voice_notes: 口述速记模块的表（voice_notes、voice_note_segments）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users、file_id 指向 files，但按仓库规约
-- 不建跨模块外键，模块之间只通过 service 接口协作。

-- voice_notes 一篇速记：若干段录音按顺序转写拼成的一篇文字。
CREATE TABLE voice_notes (
    id                UUID         PRIMARY KEY,
    user_id           UUID         NOT NULL,                 -- 所属用户（users.id）
    title             VARCHAR(200) NOT NULL DEFAULT '',      -- 标题；未命名时客户端可显示正文首行
    status            VARCHAR(16)  NOT NULL,                 -- pending/transcribing/ready/failed，见检查约束
    error_message     VARCHAR(1024),                         -- 转写失败的中文原因，可空
    segment_count     INTEGER      NOT NULL CHECK (segment_count >= 1), -- 录音段数
    duration_ms       BIGINT       NOT NULL DEFAULT 0,       -- 各段时长相加（毫秒）
    text              TEXT         NOT NULL DEFAULT '',      -- 转写全文；未完成或失败时为空串
    refined_text      TEXT,                                  -- 助手润色/总结的结果，可空
    refine_status     VARCHAR(16)  NOT NULL DEFAULT 'none',  -- none/pending/processing/ready/failed，见检查约束
    refine_instruction VARCHAR(500),                         -- 用户给助手的处理要求，可空（有默认提示词）
    refine_error      VARCHAR(1024),                         -- 润色失败的中文原因，可空
    refine_attempts   INTEGER      NOT NULL DEFAULT 0 CHECK (refine_attempts >= 0), -- 润色已自动重试次数，超限后等用户手动重试
    tags              JSONB        NOT NULL DEFAULT '[]'::jsonb, -- 标签字符串数组（每项 1-30 字，最多 20 个，去重），形状见检查约束
    claimed_at        TIMESTAMPTZ,                           -- 转写领取时间；卡住释放与幂等判定用它
    refine_claimed_at TIMESTAMPTZ,                           -- 润色领取时间；卡住释放与幂等判定用它
    transcribed_at    TIMESTAMPTZ,                           -- 全部段转写完成的时间
    created_at        TIMESTAMPTZ NOT NULL,
    updated_at        TIMESTAMPTZ NOT NULL,
    CONSTRAINT ck_voice_notes_status CHECK (status IN ('pending', 'transcribing', 'ready', 'failed')),
    CONSTRAINT ck_voice_notes_refine_status CHECK (refine_status IN ('none', 'pending', 'processing', 'ready', 'failed'))
);

-- 标签必须是字符串数组、至多 20 项。CHECK 里不能写子查询，形状判断
-- 放进 IMMUTABLE 函数再引用（同一迁移成对提供，down 里删除）。
CREATE FUNCTION voice_notes_tags_shape_ok(t JSONB) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_typeof(t) = 'array'
       AND jsonb_array_length(t) <= 20
       AND NOT EXISTS (
           SELECT 1 FROM jsonb_array_elements(t) AS e WHERE jsonb_typeof(e) <> 'string'
       )
$$;

ALTER TABLE voice_notes
    ADD CONSTRAINT ck_voice_notes_tags CHECK (voice_notes_tags_shape_ok(tags));

-- 列表主维度：按用户查看、创建时间倒序
CREATE INDEX idx_voice_notes_user_created ON voice_notes (user_id, created_at DESC);

-- 周期任务找待转写项的部分索引（领取查询按 created_at 排序，一并放进键）
CREATE INDEX idx_voice_notes_transcribe_pending ON voice_notes (created_at)
    WHERE status IN ('pending', 'transcribing');

-- 周期任务找待润色项的部分索引
CREATE INDEX idx_voice_notes_refine_pending ON voice_notes (created_at)
    WHERE refine_status IN ('pending', 'processing');

-- 按标签过滤：jsonb 包含（tags @> '["某标签"]'）走 GIN（jsonb_path_ops，
-- 只索引路径哈希，体积与维护开销小于默认 jsonb_ops，见 000010 的同款做法）
CREATE INDEX idx_voice_notes_tags_gin ON voice_notes USING GIN (tags jsonb_path_ops);

COMMENT ON TABLE voice_notes IS '口述速记：若干段录音按顺序转写拼成的一篇文字，可打标签、可交给助手润色';
COMMENT ON COLUMN voice_notes.status IS '转写状态：pending 待转写 / transcribing 转写中 / ready 就绪 / failed 失败';
COMMENT ON COLUMN voice_notes.error_message IS '转写失败的中文原因；成功或处理中为 NULL';
COMMENT ON COLUMN voice_notes.duration_ms IS '各段录音时长相加（毫秒），随转写落库';
COMMENT ON COLUMN voice_notes.text IS '转写全文，段与段之间用换行拼接；未就绪时为空串';
COMMENT ON COLUMN voice_notes.refine_status IS '润色状态：none 未请求 / pending 待处理 / processing 处理中 / ready 完成 / failed 失败';
COMMENT ON COLUMN voice_notes.refine_instruction IS '用户给助手的处理要求；为空时服务端用默认提示词';
COMMENT ON COLUMN voice_notes.refine_error IS '润色失败的中文原因；非失败状态为 NULL';
COMMENT ON COLUMN voice_notes.refine_attempts IS '本轮润色已自动重试的次数，超过上限后保持 failed 等用户手动重试';
COMMENT ON COLUMN voice_notes.tags IS '标签字符串数组：每项 1-30 字、最多 20 个、去重，按 @> 包含过滤';
COMMENT ON COLUMN voice_notes.claimed_at IS '本轮转写领取时间；超过阈值未结束由周期任务释放回 pending';
COMMENT ON COLUMN voice_notes.refine_claimed_at IS '本轮润色领取时间；超过阈值未结束由周期任务释放回 pending';
COMMENT ON COLUMN voice_notes.transcribed_at IS '全部段转写完成的时间；未完成为 NULL';

-- voice_note_segments 一段录音：一张速记里的第 position 段（从 0 起）。
CREATE TABLE voice_note_segments (
    id            UUID         PRIMARY KEY,
    voice_note_id UUID         NOT NULL,                -- 所属速记（voice_notes.id）
    user_id       UUID         NOT NULL,                -- 冗余所属用户，查询按用户收窄
    position      INTEGER      NOT NULL CHECK (position >= 0), -- 段序号，从 0 起，按录音先后
    file_id       UUID         NOT NULL,                -- 音频文件（files.id），预签名回听与识别下载用
    duration_ms   INTEGER      NOT NULL DEFAULT 0 CHECK (duration_ms >= 0), -- 本段时长（毫秒），客户端上报
    status        VARCHAR(16)  NOT NULL DEFAULT 'pending', -- pending/done/failed，见检查约束
    text          TEXT         NOT NULL DEFAULT '',     -- 本段转写文字
    error_message VARCHAR(1024),                        -- 本段失败的中文原因，可空
    created_at    TIMESTAMPTZ  NOT NULL,
    CONSTRAINT ck_voice_note_segments_status CHECK (status IN ('pending', 'done', 'failed'))
);

-- 按速记取段并按序拼接；按文件反查引用（删除文件时）
CREATE INDEX idx_voice_note_segments_note_pos ON voice_note_segments (voice_note_id, position);
CREATE INDEX idx_voice_note_segments_file ON voice_note_segments (file_id);

COMMENT ON TABLE voice_note_segments IS '口述速记的录音段：一段一个文件，按 position 顺序转写拼接';
COMMENT ON COLUMN voice_note_segments.position IS '段序号，从 0 起，按录音先后排列；拼接顺序即段序';
COMMENT ON COLUMN voice_note_segments.file_id IS '音频文件 ID（files.id，purpose=audio），不建外键';
COMMENT ON COLUMN voice_note_segments.status IS '段转写状态：pending 待转写 / done 完成 / failed 失败；重试只处理非 done 的段';
