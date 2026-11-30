-- 000006_agents: 智能体模块的表（agents）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users、avatar_file_id 指向 files，
-- 但不建外键，模块之间只通过 service 接口协作。

-- agents 智能体：个性化人设与模型配置。列与契约 Agent schema 对应；
-- model_config 对应契约 AgentModelConfig（provider_id、model_id、
-- temperature、top_p、max_output_tokens），结构用 JSONB 落库。
CREATE TABLE agents (
    id                  UUID        PRIMARY KEY,
    user_id             UUID        NOT NULL,                          -- 所属用户（users.id）
    name                TEXT        NOT NULL,                          -- 名称
    description         TEXT        NOT NULL DEFAULT '',               -- 描述
    avatar_file_id      UUID,                                          -- 头像文件 ID（files 表），未设置时为 NULL
    system_prompt       TEXT        NOT NULL DEFAULT '',               -- 系统提示词
    model_config        JSONB       NOT NULL DEFAULT '{"provider_id":"","model_id":"","temperature":0.7,"top_p":1,"max_output_tokens":4096}'::jsonb, -- 模型配置，见列注释
    greeting            TEXT        NOT NULL DEFAULT '',               -- 开场白，新会话中首先展示
    suggested_questions JSONB       NOT NULL DEFAULT '[]'::jsonb,      -- 推荐问题（字符串数组）
    enabled_tools       JSONB       NOT NULL DEFAULT '[]'::jsonb,      -- 启用的工具标识（字符串数组）
    is_builtin          BOOLEAN     NOT NULL DEFAULT FALSE,            -- 是否内置，见列注释
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 按用户列智能体（内置置前、最近更新置前）走这个复合索引
CREATE INDEX idx_agents_user_builtin_updated ON agents (user_id, is_builtin, updated_at);

-- model_config 必须是含 provider_id 与 model_id 两个键的对象（契约里二者必填）
ALTER TABLE agents ADD CONSTRAINT ck_agents_model_config_object
    CHECK (jsonb_typeof(model_config) = 'object'
        AND model_config ? 'provider_id'
        AND model_config ? 'model_id');

-- 推荐问题与启用的工具必须是 JSON 数组
ALTER TABLE agents ADD CONSTRAINT ck_agents_suggested_questions_array
    CHECK (jsonb_typeof(suggested_questions) = 'array');
ALTER TABLE agents ADD CONSTRAINT ck_agents_enabled_tools_array
    CHECK (jsonb_typeof(enabled_tools) = 'array');

COMMENT ON TABLE agents IS '智能体：个性化人设（系统提示词、开场白、推荐问题）与模型配置';
COMMENT ON COLUMN agents.user_id IS '所属用户 ID（users.id）；内置智能体仍记创建者';
COMMENT ON COLUMN agents.avatar_file_id IS '头像文件 ID（files 表），未设置时为 NULL，展示时经文件接口换临时地址';
COMMENT ON COLUMN agents.model_config IS '模型配置（JSONB 对象），对应契约 AgentModelConfig：provider_id 渠道 ID、model_id 模型 ID、temperature 温度、top_p 核采样、max_output_tokens 最大输出 token 数';
COMMENT ON COLUMN agents.greeting IS '开场白，新会话中首先展示';
COMMENT ON COLUMN agents.suggested_questions IS '推荐问题（JSONB 字符串数组）';
COMMENT ON COLUMN agents.enabled_tools IS '启用的工具标识数组（JSONB 字符串数组），如 web_search、web_fetch、calculator、clock、weather';
COMMENT ON COLUMN agents.is_builtin IS '是否内置；内置智能体由代码定义、不落库（运行时拼装返回），本列仅作区分，实际不会存入 is_builtin 为 true 的行';
