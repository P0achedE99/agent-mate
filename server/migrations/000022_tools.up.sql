-- 000022_tools: 自定义 HTTP 工具模块的表（tools）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users 但不建外键，模块之间只通过
-- service 接口协作。

-- tools 自定义 HTTP 工具：用户配置的「调用外部 HTTP 接口」的工具。
-- 列与契约 Tool schema 对应；契约里的 api_key 只写不读，明文不落库，
-- 只存 AES-GCM 密文（加密主密钥在配置里，与渠道密钥同一套主密钥）与
-- 脱敏掩码。definition 是工具的请求定义（ToolDefinition），用 JSONB 落库。
CREATE TABLE tools (
    id                 UUID         PRIMARY KEY,
    user_id            UUID         NOT NULL,                -- 所属用户（users.id）
    name               VARCHAR(64)  NOT NULL,                -- 工具名（给模型看的标识符），同一用户内唯一
    display_name       VARCHAR(128) NOT NULL,                -- 显示名
    description        TEXT         NOT NULL DEFAULT '',     -- 描述（告诉模型什么时候该用它）
    kind               VARCHAR(16)  NOT NULL,                -- 工具类别，目前固定 'http'
    definition         JSONB        NOT NULL,                -- 请求定义（对象），对应契约 ToolDefinition
    api_key_encrypted  TEXT,                                 -- 工具密钥的 AES-GCM 密文，不存明文；无密钥为 NULL
    api_key_masked     VARCHAR(64),                          -- 脱敏掩码（如 aB****xZ），仅展示用；无密钥为 NULL
    sensitive          BOOLEAN      NOT NULL DEFAULT FALSE,  -- 敏感工具：对话执行前需用户确认（由对话模块实现）
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ  NOT NULL DEFAULT now()
);

-- 同一用户的工具名唯一；按用户列最近更新的工具走这个复合索引
CREATE UNIQUE INDEX idx_tools_user_name ON tools (user_id, name);
CREATE INDEX idx_tools_user_updated ON tools (user_id, updated_at);

-- definition 必须是 JSON 对象；kind 目前只允许 http
ALTER TABLE tools ADD CONSTRAINT ck_tools_definition_object
    CHECK (jsonb_typeof(definition) = 'object');
ALTER TABLE tools ADD CONSTRAINT ck_tools_kind CHECK (kind IN ('http'));

COMMENT ON TABLE tools IS '自定义 HTTP 工具：用户配置的调用外部 HTTP 接口的工具，密钥加密存储';
COMMENT ON COLUMN tools.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN tools.name IS '工具名（给模型看的标识符）：字母或下划线开头、只含字母数字下划线，1-64 字符，同一用户内唯一，不得与内置工具名重复';
COMMENT ON COLUMN tools.display_name IS '显示名，1-128 字符';
COMMENT ON COLUMN tools.description IS '描述：告诉模型这个工具做什么、什么时候该用';
COMMENT ON COLUMN tools.kind IS '工具类别：http（调用外部 HTTP 接口）';
COMMENT ON COLUMN tools.definition IS '请求定义（JSONB 对象），对应契约 ToolDefinition：base_url、method、path、headers、query、body、auth、parameters、timeout_ms';
COMMENT ON COLUMN tools.api_key_encrypted IS '工具密钥的 AES-GCM 密文（与渠道密钥同一主密钥）；不存明文，无密钥为 NULL';
COMMENT ON COLUMN tools.api_key_masked IS '脱敏后的密钥掩码（如 aB****xZ），仅用于展示，不可用于调用；无密钥为 NULL';
COMMENT ON COLUMN tools.sensitive IS '是否敏感工具：标记后在对话里执行前需要用户确认（由对话运行时实现）';
