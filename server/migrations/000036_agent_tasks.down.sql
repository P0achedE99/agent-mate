-- 000036_agent_tasks 的回滚：先删列与索引再删表（与建表顺序互逆）。
DROP INDEX IF EXISTS idx_messages_task_id;
ALTER TABLE messages DROP COLUMN IF EXISTS task_id;
DROP TABLE agent_task_steps;
DROP TABLE agent_tasks;
