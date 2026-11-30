-- 000020_agents_capabilities 的回滚：删掉三个能力列。
-- 列上的 CHECK 约束随列一起消失。
ALTER TABLE agents DROP COLUMN IF EXISTS knowledge_base_ids;
ALTER TABLE agents DROP COLUMN IF EXISTS memory_enabled;
ALTER TABLE agents DROP COLUMN IF EXISTS allow_subagent;
