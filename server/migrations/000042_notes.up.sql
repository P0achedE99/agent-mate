-- 000042_notes: 笔记收藏模块的表（notes）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id、source_conversation_id、source_message_id
-- 分别指向 users、conversations、messages，但按仓库规约一律不建外键，
-- 归属与存在性由服务层校验（来源字段只做跳回原对话的定位，允许悬挂）。

-- notes 笔记：用户把对话里的回答或片段（或手工内容）存成的笔记，
-- 打标签以便按标签查找；也是后续闪卡复习与全局搜索的数据来源。
CREATE TABLE notes (
    id                     UUID         PRIMARY KEY,
    user_id                UUID         NOT NULL,          -- 所属用户（users.id）
    title                  VARCHAR(200) NOT NULL,          -- 标题，1-200 字符
    content                TEXT         NOT NULL,          -- 正文，Markdown 纯文本原样存储，1-100000 字符
    tags                   TEXT[]       NOT NULL DEFAULT '{}', -- 标签数组，每项 1-20 字符、每条笔记最多 10 个、去重，大小写不同算不同标签
    source_conversation_id UUID,                            -- 来源会话 ID（conversations.id）；手工创建为 NULL
    source_message_id      UUID,                            -- 来源消息 ID（messages.id）；手工创建为 NULL
    source_excerpt         TEXT,                            -- 用户从源消息里截取的那一段正文；存整条回答为 NULL
    created_at             TIMESTAMPTZ  NOT NULL,
    updated_at             TIMESTAMPTZ  NOT NULL
);

-- 列表主维度：按用户过滤后 updated_at 倒序（键序 user_id + updated_at DESC）
CREATE INDEX idx_notes_user_updated ON notes (user_id, updated_at DESC);

-- 按标签过滤（tags @> ARRAY['某标签']）走默认的数组 GIN 操作类，
-- 只用 PostgreSQL 自带能力，不需要额外扩展
CREATE INDEX idx_notes_tags_gin ON notes USING GIN (tags);

-- 跳回原对话与按来源会话反查（如删除会话时的引用检查）用
CREATE INDEX idx_notes_source_conversation ON notes (source_conversation_id);

COMMENT ON TABLE notes IS '笔记收藏：用户把对话里的回答或片段（或手工内容）存成的笔记，打标签以便按标签与关键词查找；每用户最多 2000 条';
COMMENT ON COLUMN notes.id IS '笔记 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN notes.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN notes.title IS '标题，1-200 字符；从消息收藏未给标题时取正文前 40 字';
COMMENT ON COLUMN notes.content IS '正文，Markdown 纯文本原样存储（不解析、不渲染），1-100000 字符；从消息收藏时是整条回答或用户选中的片段';
COMMENT ON COLUMN notes.tags IS '标签数组（text[]）：每项去首尾空白后 1-20 字符、每条笔记最多 10 个、去重，大小写不同算不同标签';
COMMENT ON COLUMN notes.source_conversation_id IS '来源会话 ID（conversations.id）；手工创建为 NULL；只做定位不建外键，允许悬挂';
COMMENT ON COLUMN notes.source_message_id IS '来源消息 ID（messages.id）；手工创建为 NULL；只做定位不建外键，允许悬挂';
COMMENT ON COLUMN notes.source_excerpt IS '用户从源消息里截取的那一段正文（必须是源消息正文的子串）；未选片段、存整条回答时为 NULL';
COMMENT ON COLUMN notes.created_at IS '创建时间';
COMMENT ON COLUMN notes.updated_at IS '最近一次更新时间；列表与全局搜索按它倒序';
