-- 000020_agents_capabilities: 智能体能力配置（规划书 M2A-C5）。
-- knowledge_base_ids 是挂载知识库的 UUID 字符串数组（JSONB）；去重与
-- 「最多 20 个」由应用层校验，列上只保证 JSON 形状。memory_enabled 控制
-- 该智能体的会话是否召回与抽取记忆；allow_subagent 标记是否允许派发子
-- agent（本期只保存，约束在 M3 生效）。三个默认值与接口契约一致。

ALTER TABLE agents ADD COLUMN knowledge_base_ids JSONB   NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE agents ADD COLUMN memory_enabled    BOOLEAN  NOT NULL DEFAULT TRUE;
ALTER TABLE agents ADD COLUMN allow_subagent    BOOLEAN  NOT NULL DEFAULT FALSE;

-- 与 000006 里 suggested_questions / enabled_tools 的数组约束同一写法
ALTER TABLE agents ADD CONSTRAINT ck_agents_knowledge_base_ids_array
    CHECK (jsonb_typeof(knowledge_base_ids) = 'array');

COMMENT ON COLUMN agents.knowledge_base_ids IS '挂载的知识库 ID 数组（JSONB 字符串数组，去重、最多 20 个，应用层校验；知识库可用性经知识库模块的窄接口校验）';
COMMENT ON COLUMN agents.memory_enabled IS '是否启用记忆：该智能体的会话是否召回与抽取记忆';
COMMENT ON COLUMN agents.allow_subagent IS '是否允许把任务派发给子 agent；本期只保存，派发约束在 M3 生效';
