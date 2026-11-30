-- 000054_automation_once 的回滚：删掉 run_at 列，触发器类型收回
-- schedule/webhook 两种。一次性自动化在旧形状里没有合法表示（000035 的
-- 类型约束），回滚即放弃这部分数据——运行记录无外键，先手动级联删除，
-- 再删自动化本身，最后重建 000035 的原约束。

DELETE FROM automation_runs
WHERE automation_id IN (SELECT id FROM automations WHERE "trigger"->>'type' = 'once');
DELETE FROM automations WHERE "trigger"->>'type' = 'once';

ALTER TABLE automations DROP CONSTRAINT IF EXISTS ck_automations_run_at_only_once;
ALTER TABLE automations DROP CONSTRAINT IF EXISTS ck_automations_trigger_once_run_at;
ALTER TABLE automations DROP CONSTRAINT ck_automations_trigger_type;
ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_type
    CHECK (jsonb_typeof("trigger") = 'object'
           AND "trigger"->>'type' IN ('schedule', 'webhook'));
ALTER TABLE automations DROP COLUMN IF EXISTS run_at;
