-- 000004_providers: 服务渠道模块的表（providers）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users 但不建外键，模块之间只通过
-- service 接口协作。

-- providers 服务渠道：用户配置的外部模型服务接入。列与契约 Provider
-- schema 对应；契约里的 api_key 只写不读，明文不落库，只存 AES-GCM
-- 密文（加密主密钥在配置里）与脱敏掩码。
CREATE TABLE providers (
    id                 UUID        PRIMARY KEY,
    user_id            UUID        NOT NULL,                     -- 所属用户（users.id）
    name               TEXT        NOT NULL,                     -- 渠道名称，同一用户内唯一
    type               TEXT        NOT NULL,                     -- 渠道类型，见列注释
    base_url           TEXT        NOT NULL,                     -- 接口地址
    api_key_encrypted  TEXT        NOT NULL,                     -- AES-GCM 密文，不存明文
    api_key_masked     TEXT        NOT NULL DEFAULT '',          -- 脱敏掩码（如 aB****xZ），仅展示用
    capabilities       JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 能力字符串数组
    models             JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 模型对象数组，见列注释
    is_default         BOOLEAN     NOT NULL DEFAULT FALSE,       -- 该用户在该能力下的默认渠道
    status             TEXT        NOT NULL DEFAULT 'enabled',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 同一用户的渠道名唯一；按用户列渠道走这个复合索引
CREATE UNIQUE INDEX idx_providers_user_name ON providers (user_id, name);
CREATE INDEX idx_providers_user ON providers (user_id);

-- 状态只允许启用或停用
ALTER TABLE providers ADD CONSTRAINT ck_providers_status CHECK (status IN ('enabled', 'disabled'));

COMMENT ON TABLE providers IS '服务渠道：用户配置的外部模型服务接入';
COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN providers.type IS '渠道类型：openai_compatible OpenAI 兼容协议、anthropic Anthropic、gemini Gemini、deepseek_tools DeepSeek 工具接口（语音识别、语音合成、搜索、抓取、OCR）';
COMMENT ON COLUMN providers.api_key_encrypted IS '渠道密钥的 AES-GCM 密文，加密主密钥在配置里；不存明文';
COMMENT ON COLUMN providers.api_key_masked IS '脱敏后的密钥掩码（如 aB****xZ），仅用于列表展示，不可用于调用';
COMMENT ON COLUMN providers.capabilities IS '渠道提供的能力（JSONB 字符串数组）：chat 对话、embedding 向量、rerank 重排序、asr 语音识别、tts 语音合成、search 联网搜索、fetch 网页抓取、ocr 文字识别';
COMMENT ON COLUMN providers.models IS '模型列表（JSONB 对象数组），每项含 id（模型 ID）、label（显示名）、capabilities（该模型支持的能力），对应契约 ProviderModel';
COMMENT ON COLUMN providers.is_default IS '是否为该用户在某能力下的默认渠道；每能力至多一个，由应用层保证';
COMMENT ON COLUMN providers.status IS '状态：enabled 启用、disabled 停用';
