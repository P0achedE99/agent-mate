-- 000059_agents_tone 的回滚：摘掉 agents 的语气两列（列上的 CHECK 约束随列一起消失）。

ALTER TABLE agents DROP COLUMN IF EXISTS tone_custom;
ALTER TABLE agents DROP COLUMN IF EXISTS tone;
