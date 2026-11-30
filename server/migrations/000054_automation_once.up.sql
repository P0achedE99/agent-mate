-- 000054_automation_once：自动化支持「指定时间只跑一次」（主对话第二棒）。
-- 触发器沿用 000035 的 JSONB 形态：type 增加 once 取值；这次（唯一一次）
-- 的运行时间放独立的 run_at 列（只对 once 类型有值，时间比较与调度扫描
-- 用 SQL 类型比 JSON 字符串可靠）。到点触发一次后自动停用（enabled=false、
-- next_run_at 清空），运行记录照常保留；停机错过的（超 10 分钟）按既有
-- skipped 口径落记录并同样停用。

ALTER TABLE automations ADD COLUMN run_at TIMESTAMPTZ;

-- 触发器类型枚举放开 once（重建 000035 的同名约束）
ALTER TABLE automations DROP CONSTRAINT ck_automations_trigger_type;
ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_type
    CHECK (jsonb_typeof("trigger") = 'object'
           AND "trigger"->>'type' IN ('schedule', 'webhook', 'once'));

-- once 必须带 run_at；run_at 只属于 once（schedule/webhook 恒为 NULL）
ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_once_run_at
    CHECK ("trigger"->>'type' <> 'once' OR run_at IS NOT NULL);
ALTER TABLE automations ADD CONSTRAINT ck_automations_run_at_only_once
    CHECK ("trigger"->>'type' = 'once' OR run_at IS NULL);

COMMENT ON COLUMN automations.run_at IS 'once 触发器的运行时刻（唯一一次）：到点触发一次后自动化自动停用（enabled=false、next_run_at 清空）；schedule/webhook 触发器为 NULL';
