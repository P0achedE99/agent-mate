-- 000032_mcp_servers: MCP 服务器模块的表（mcp_servers）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users 但不建外键，模块之间只通过
-- service 接口协作。

-- mcp_servers：用户登记的 MCP 服务器（Model Context Protocol）连接信息。
-- 列与契约 McpServer schema 对应。只支持 Streamable HTTP 与 SSE 两种传输，
-- 不支持 stdio：连接由服务端代用户发起，不能替用户在本机拉起子进程。
-- 契约里的 auth_header 只写不读，明文不落库，只存 AES-GCM 密文（加密主
-- 密钥在配置里，与渠道/工具密钥同一套主密钥）与脱敏掩码。tools 是最近
-- 一次发现（discover）到的工具清单；是否仍可用以再次发现为准。
CREATE TABLE mcp_servers (
    id                     UUID         PRIMARY KEY,
    user_id                UUID         NOT NULL,                -- 所属用户（users.id）
    name                   VARCHAR(64)  NOT NULL,                -- 名称，同一用户内唯一
    description            TEXT         NOT NULL DEFAULT '',     -- 描述
    transport              VARCHAR(16)  NOT NULL,                -- 传输协议：streamable_http / sse
    url                    VARCHAR(2048) NOT NULL,               -- MCP 服务器的 http(s) 端点地址
    auth_header_encrypted  TEXT,                                 -- Authorization 头值的 AES-GCM 密文；未配置为 NULL
    auth_header_masked     VARCHAR(64),                          -- 脱敏掩码（如 Bearer ey****9x），仅展示用；未配置为 NULL
    sensitive              BOOLEAN      NOT NULL DEFAULT FALSE,  -- 敏感：对话里执行该服务器的工具前需用户确认
    tools                  JSONB        NOT NULL DEFAULT '[]'::jsonb, -- 最近一次发现的工具清单（McpServerTool 数组）
    status                 VARCHAR(16)  NOT NULL DEFAULT 'never_connected', -- 最近一次发现的连接结果
    last_error             TEXT,                                 -- 最近一次发现失败的中文原因（不含鉴权头内容）
    discovered_at          TIMESTAMPTZ,                          -- 最近一次成功发现的时间；从未成功为 NULL
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 同一用户的服务器名唯一；按用户列最近更新的服务器走这个复合索引
CREATE UNIQUE INDEX idx_mcp_servers_user_name ON mcp_servers (user_id, name);
CREATE INDEX idx_mcp_servers_user_updated ON mcp_servers (user_id, updated_at);

-- transport 只允许两种（不支持 stdio）；status 只允许三种；tools 必须是 JSON 数组
ALTER TABLE mcp_servers ADD CONSTRAINT ck_mcp_servers_transport
    CHECK (transport IN ('streamable_http', 'sse'));
ALTER TABLE mcp_servers ADD CONSTRAINT ck_mcp_servers_status
    CHECK (status IN ('never_connected', 'ok', 'error'));
ALTER TABLE mcp_servers ADD CONSTRAINT ck_mcp_servers_tools_array
    CHECK (jsonb_typeof(tools) = 'array');

COMMENT ON TABLE mcp_servers IS 'MCP 服务器：用户登记的 Model Context Protocol 服务器连接信息，鉴权头加密存储';
COMMENT ON COLUMN mcp_servers.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN mcp_servers.name IS '名称，同一用户内唯一，1-64 字符';
COMMENT ON COLUMN mcp_servers.description IS '描述，最长 1024 字符';
COMMENT ON COLUMN mcp_servers.transport IS '传输协议：streamable_http（Streamable HTTP，单端点）或 sse（HTTP + SSE，旧式双端点）；不支持 stdio';
COMMENT ON COLUMN mcp_servers.url IS 'MCP 服务器的 http(s) 端点地址，最长 2048 字符';
COMMENT ON COLUMN mcp_servers.auth_header_encrypted IS 'Authorization 请求头值的 AES-GCM 密文（AAD=服务器 ID，与工具密钥同一主密钥）；不存明文，未配置为 NULL';
COMMENT ON COLUMN mcp_servers.auth_header_masked IS '脱敏后的鉴权头掩码（如 Bearer ey****9x），仅用于展示，不可用于连接；未配置为 NULL';
COMMENT ON COLUMN mcp_servers.sensitive IS '是否敏感：标记后对话里执行该服务器的工具前需要用户确认（由对话运行时实现）';
COMMENT ON COLUMN mcp_servers.tools IS '最近一次发现到的工具清单（JSONB 数组，元素对应契约 McpServerTool：name/description/input_schema），单个 input_schema 截到 32 KiB、最多 128 个工具';
COMMENT ON COLUMN mcp_servers.status IS '最近一次发现的连接结果：never_connected（从未连接）/ ok（最近一次成功）/ error（最近一次失败，原因见 last_error）';
COMMENT ON COLUMN mcp_servers.last_error IS '最近一次发现失败的中文原因（不含鉴权头内容）；status 为 error 时有值';
COMMENT ON COLUMN mcp_servers.discovered_at IS '最近一次成功发现的时间；从未成功为 NULL';
