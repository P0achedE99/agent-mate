-- 000046_voice_note_minutes: 会议纪要（规划书 S17，M5）。手机录音转写成速记
-- 之后，用对话模型把转写文字整理成结构化纪要（标题、摘要、讨论要点、决议、
-- 待办事项），用户可修改保存（source=manual），并把待办事项一键建成待办
-- （todo_id 回写在 action_items 里）。一篇速记最多一份纪要（voice_note_id
-- 唯一），重新生成覆盖同一行。不建跨模块外键（仓库规约）：user_id /
-- voice_note_id / action_items[].todo_id 都只是逻辑引用，归属校验在应用层，
-- 删除纪要或速记不影响已建成的待办。

CREATE TABLE voice_note_minutes (
    id            UUID PRIMARY KEY,
    user_id       UUID NOT NULL,             -- 所属用户（users.id），冗余收窄查询
    voice_note_id UUID NOT NULL,             -- 所属速记（voice_notes.id），一篇一份
    title         VARCHAR(200) NOT NULL DEFAULT '', -- 会议标题
    summary       TEXT NOT NULL DEFAULT '',  -- 会议摘要（应用层限 4000 字）
    topics        JSONB NOT NULL DEFAULT '[]'::jsonb, -- 讨论要点字符串数组（≤30 项，每项 ≤500 字）
    decisions     JSONB NOT NULL DEFAULT '[]'::jsonb, -- 决议字符串数组（同 topics 口径）
    action_items  JSONB NOT NULL DEFAULT '[]'::jsonb, -- 待办事项数组 [{id,title,owner,due_date,todo_id}]（≤50 项）
    source        VARCHAR(16) NOT NULL,      -- auto 模型生成 / manual 用户修改过
    usage         JSONB,                     -- 最近一次模型生成的令牌用量；手工保存为 NULL
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    CONSTRAINT uq_voice_note_minutes_note UNIQUE (voice_note_id),
    CONSTRAINT ck_voice_note_minutes_source CHECK (source IN ('auto', 'manual')),
    CONSTRAINT ck_voice_note_minutes_title_len CHECK (char_length(title) <= 200),
    CONSTRAINT ck_voice_note_minutes_summary_len CHECK (char_length(summary) <= 4000),
    -- usage 只允许 JSON 对象或 NULL
    CONSTRAINT ck_voice_note_minutes_usage CHECK (usage IS NULL OR jsonb_typeof(usage) = 'object')
);

-- topics / decisions 的形状：字符串数组、项数与单项长度受控。CHECK 里不能
-- 写子查询以外的自定义逻辑，形状判断放进 IMMUTABLE 函数再引用（同一迁移
-- 成对提供，down 里删除）。
CREATE FUNCTION voice_note_minutes_list_shape_ok(t JSONB, max_items INT, max_len INT) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_typeof(t) = 'array'
       AND jsonb_array_length(t) <= max_items
       AND NOT EXISTS (
           SELECT 1 FROM jsonb_array_elements(t) AS e
           WHERE jsonb_typeof(e) <> 'string' OR char_length(e #>> '{}') > max_len
       )
$$;

-- action_items 的形状：≤50 个对象，每个对象必须有非空字符串 id 与 title
--（键缺席时 e->'key' 是 SQL NULL，等值比较结果为 NULL 而漏判，必须先显式
-- 判 IS NULL），owner / due_date / todo_id 允许缺席、JSON null 或字符串
--（带长度上限；缺席同样落 NULL 三值逻辑，正好放行）。
CREATE FUNCTION voice_note_minutes_items_shape_ok(t JSONB) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_typeof(t) = 'array'
       AND jsonb_array_length(t) <= 50
       AND NOT EXISTS (
           SELECT 1 FROM jsonb_array_elements(t) AS e
           WHERE jsonb_typeof(e) <> 'object'
              OR (e->'id') IS NULL
              OR jsonb_typeof(e->'id') <> 'string'
              OR char_length(e->>'id') = 0
              OR char_length(e->>'id') > 64
              OR (e->'title') IS NULL
              OR jsonb_typeof(e->'title') <> 'string'
              OR char_length(e->>'title') = 0
              OR char_length(e->>'title') > 200
              OR jsonb_typeof(e->'owner') NOT IN ('string', 'null')
              OR char_length(e->>'owner') > 100
              OR jsonb_typeof(e->'due_date') NOT IN ('string', 'null')
              OR char_length(e->>'due_date') > 64
              OR jsonb_typeof(e->'todo_id') NOT IN ('string', 'null')
              OR char_length(e->>'todo_id') > 64
       )
$$;

ALTER TABLE voice_note_minutes
    ADD CONSTRAINT ck_voice_note_minutes_topics CHECK (voice_note_minutes_list_shape_ok(topics, 30, 500)),
    ADD CONSTRAINT ck_voice_note_minutes_decisions CHECK (voice_note_minutes_list_shape_ok(decisions, 30, 500)),
    ADD CONSTRAINT ck_voice_note_minutes_items CHECK (voice_note_minutes_items_shape_ok(action_items));

COMMENT ON TABLE voice_note_minutes IS '会议纪要（S17）：速记转写文字经对话模型整理成的结构化纪要，可修改保存并把待办事项建成待办';
COMMENT ON COLUMN voice_note_minutes.user_id IS '所属用户（users.id），无外键，归属校验在应用层';
COMMENT ON COLUMN voice_note_minutes.voice_note_id IS '所属速记（voice_notes.id），无外键；一篇速记最多一份纪要，重复生成覆盖';
COMMENT ON COLUMN voice_note_minutes.title IS '会议标题；模型没有给出时回退为速记标题';
COMMENT ON COLUMN voice_note_minutes.summary IS '会议摘要，≤4000 字，应用层校验';
COMMENT ON COLUMN voice_note_minutes.topics IS '讨论要点字符串数组：≤30 项、每项 ≤500 字，形状见检查约束';
COMMENT ON COLUMN voice_note_minutes.decisions IS '决议字符串数组：口径同 topics';
COMMENT ON COLUMN voice_note_minutes.action_items IS '待办事项数组 [{id,title,owner,due_date,todo_id}]：≤50 项；id 服务端生成，todo_id 是已建成的待办任务 ID（逻辑引用，无外键）';
COMMENT ON COLUMN voice_note_minutes.source IS '来源：auto 模型生成 / manual 用户修改保存过';
COMMENT ON COLUMN voice_note_minutes.usage IS '最近一次模型生成的令牌用量 JSON；手工保存与没有用量时为 NULL';
