-- 000038_memory_scope_profiles: 记忆范围（E5）与用户画像（E7）。
-- 1. agents 增加 memory_scope（global 全局池 / isolated 智能体独立池）；
-- 2. memories 增加可空的 agent_id（NULL 表示全局池），唯一约束改为按
--    (user_id, agent_id, content_hash) 唯一（NULLS NOT DISTINCT，PG 15+），
--    允许同一句话同时存在于全局池与不同智能体的独立池；
-- 3. 新建 user_profiles 表存放由全局池记忆自动汇总生成的 Markdown 画像。
-- 所有引用列不建跨模块外键，模块间只通过 service 接口协作。

ALTER TABLE agents ADD COLUMN memory_scope TEXT NOT NULL DEFAULT 'global';
ALTER TABLE agents ADD CONSTRAINT ck_agents_memory_scope
    CHECK (memory_scope IN ('global', 'isolated'));

COMMENT ON COLUMN agents.memory_scope IS '记忆范围：global 全局记忆池（默认）/ isolated 智能体独立记忆池';

ALTER TABLE memories ADD COLUMN agent_id UUID;

ALTER TABLE memories DROP CONSTRAINT IF EXISTS uq_memories_user_content_hash;
ALTER TABLE memories ADD CONSTRAINT uq_memories_user_agent_content_hash
    UNIQUE NULLS NOT DISTINCT (user_id, agent_id, content_hash);

CREATE INDEX idx_memories_user_agent_status ON memories (user_id, agent_id, status);

COMMENT ON COLUMN memories.agent_id IS '所属智能体 ID（agents.id，不建跨模块外键）；NULL 表示全局记忆池，非空表示该智能体的独立记忆池';
COMMENT ON COLUMN memories.content_hash IS '规范化正文的 SHA-256 哈希，用于池内精确去重；(user_id, agent_id, content_hash) NULLS NOT DISTINCT 唯一';

CREATE TABLE user_profiles (
    user_id      UUID        PRIMARY KEY,                    -- 所属用户（users.id，不建跨模块外键）
    content      TEXT        NOT NULL DEFAULT '',            -- Markdown 纯文本画像（≤ 4000 字）
    source       TEXT        NOT NULL DEFAULT 'auto',        -- auto 自动生成 / manual 用户手动修正
    generated_at TIMESTAMPTZ,                                -- 最近一次模型自动生成时间；未自动生成过时为 NULL
    updated_at   TIMESTAMPTZ NOT NULL,                       -- 最近一次更新时间
    CONSTRAINT ck_user_profiles_source CHECK (source IN ('auto', 'manual')),
    CONSTRAINT ck_user_profiles_content_len CHECK (char_length(content) <= 4000)
);

COMMENT ON TABLE user_profiles IS '用户画像：由全局池生效记忆自动汇总生成的 Markdown 纯文本，支持用户手动修正';
COMMENT ON COLUMN user_profiles.user_id IS '所属用户 ID（users.id），一用户一行';
COMMENT ON COLUMN user_profiles.content IS '画像正文（Markdown 纯文本，不超过 4000 字，通常分基本情况、偏好、近期在做的事）';
COMMENT ON COLUMN user_profiles.source IS '来源：auto 自动生成（每日整理可刷新）/ manual 用户手动修正（每日整理不覆盖）';
COMMENT ON COLUMN user_profiles.generated_at IS '最近一次由模型自动生成的时间；仅手动编辑过时为 NULL';
COMMENT ON COLUMN user_profiles.updated_at IS '最近一次更新时间（自动生成或用户手动修正都会刷新）';
