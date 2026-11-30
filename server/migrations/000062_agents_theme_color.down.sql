-- 000062_agents_theme_color 的回滚：摘掉 agents 的主题色列（列上的 CHECK
-- 约束随列一起消失）与 image_jobs 的头像目标列（部分索引随列一起消失）。

DROP INDEX IF EXISTS idx_image_jobs_agent;
ALTER TABLE image_jobs DROP COLUMN IF EXISTS avatar_applied_at;
ALTER TABLE image_jobs DROP COLUMN IF EXISTS agent_id;

ALTER TABLE agents DROP COLUMN IF EXISTS theme_color;
