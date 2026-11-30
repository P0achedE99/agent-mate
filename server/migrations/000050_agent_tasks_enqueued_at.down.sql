-- 000050_agent_tasks_enqueued_at 的回滚：先删部分索引，再删两列
--（interrupted_count 的 DEFAULT 随列一起删除）。

DROP INDEX IF EXISTS idx_agent_tasks_queued_requeue;

ALTER TABLE agent_tasks
    DROP COLUMN IF EXISTS last_enqueued_at,
    DROP COLUMN IF EXISTS interrupted_count;
