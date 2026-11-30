-- 000013_memory: 长期记忆模块的表（memories、memory_settings）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id / source_conversation_id / source_message_id 等
-- 引用列不建外键，模块之间只通过 service 接口协作。
-- vector 扩展已在 000001_init 创建，这里不再重复。

CREATE TABLE memories (
    id                     UUID         PRIMARY KEY,
    user_id                UUID         NOT NULL,               -- 所属用户（users.id）
    type                   TEXT         NOT NULL,               -- profile/preference/ongoing/event，见检查约束
    content                TEXT         NOT NULL,               -- 一句话正文（带时间锚点）
    content_hash           TEXT         NOT NULL,               -- 规范化正文的 SHA-256，精确去重；(user_id, content_hash) 唯一
    embedding              vector(1024),                        -- 正文向量（BAAI/bge-m3，1024 维）；未配置向量渠道时为 NULL
    importance             REAL         NOT NULL DEFAULT 0.5 CHECK (importance >= 0 AND importance <= 1),
    confidence             REAL         NOT NULL DEFAULT 0.8 CHECK (confidence >= 0 AND confidence <= 1),
    mention_count          INTEGER      NOT NULL DEFAULT 1,     -- 被提到（重复出现）的次数
    sensitive              BOOLEAN      NOT NULL DEFAULT FALSE, -- 健康、财务、感情、他人隐私等敏感信息
    explicit               BOOLEAN      NOT NULL DEFAULT FALSE, -- 用户明确要求保存
    pinned                 BOOLEAN      NOT NULL DEFAULT FALSE,
    status                 TEXT         NOT NULL DEFAULT 'active', -- active/archived/disabled，见检查约束
    source_conversation_id UUID,                                -- 来源会话（conversations.id），手动新增为 NULL
    source_message_id      UUID,                                -- 依据消息（messages.id），手动新增为 NULL
    last_mentioned_at      TIMESTAMPTZ,                         -- 最近被提到（重复出现）的时间
    last_used_at           TIMESTAMPTZ,                         -- 最近在召回中被用到的时间
    archived_at            TIMESTAMPTZ,                         -- 归档时间；归档满 30 天由每日整理删除
    created_at             TIMESTAMPTZ NOT NULL,
    updated_at             TIMESTAMPTZ NOT NULL,
    CONSTRAINT uq_memories_user_content_hash UNIQUE (user_id, content_hash)
);

-- 类型只允许规划书 E 节的四种；状态只允许生效中/已归档/已禁用
ALTER TABLE memories ADD CONSTRAINT ck_memories_type CHECK (type IN ('profile', 'preference', 'ongoing', 'event'));
ALTER TABLE memories ADD CONSTRAINT ck_memories_status CHECK (status IN ('active', 'archived', 'disabled'));

-- 列表与召回的过滤维度：按用户与状态取全部、按类型筛选、按置顶筛选
CREATE INDEX idx_memories_user_status_type ON memories (user_id, status, type);
CREATE INDEX idx_memories_user_status_pinned ON memories (user_id, status, pinned);

-- 语义检索：余弦距离的 HNSW 近邻索引（每次召回按 user_id 过滤后走该索引）
CREATE INDEX idx_memories_embedding_hnsw ON memories USING hnsw (embedding vector_cosine_ops);

COMMENT ON TABLE memories IS '长期记忆：一句话一条，带类型、重要度、向量与溯源信息';
COMMENT ON COLUMN memories.type IS '记忆类型：profile 画像 / preference 偏好 / ongoing 进行中的事 / event 事件';
COMMENT ON COLUMN memories.content_hash IS '规范化正文的 SHA-256 哈希，用于精确去重；(user_id, content_hash) 唯一';
COMMENT ON COLUMN memories.embedding IS '正文向量（1024 维，BAAI/bge-m3）；未配置向量渠道时为 NULL，只参与精确去重';
COMMENT ON COLUMN memories.importance IS '重要度 0 到 1：按类型给基础值，明确要求 +0.2，重复提到每次 +0.05';
COMMENT ON COLUMN memories.mention_count IS '被提到的次数：抽取或手动保存命中同一条（规范化后相同）时加一';
COMMENT ON COLUMN memories.explicit IS '用户在同一轮明确说了「记住」之类的话才为真';
COMMENT ON COLUMN memories.status IS '状态：active 生效中（参与召回）/ archived 已归档（保留 30 天后删除）/ disabled 已禁用';
COMMENT ON COLUMN memories.last_mentioned_at IS '最近被提到的时间；「进行中的事」90 天未提及由每日整理归档';

CREATE TABLE memory_settings (
    user_id    UUID        PRIMARY KEY,   -- 所属用户（users.id）
    enabled    BOOLEAN     NOT NULL DEFAULT TRUE, -- 记忆总开关：关闭后不召回、不抽取，已有记忆保留
    updated_at TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE memory_settings IS '用户的记忆总开关，一行一个用户；无行的用户按开启处理';
