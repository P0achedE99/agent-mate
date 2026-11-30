-- 000041_usage_billing 的回滚：先删新表与新索引，再摘掉 usage_logs 的
-- 两列（列注释随列一起消失），与 up 严格互逆。

DROP INDEX IF EXISTS idx_usage_billing_entries_usage_log;
DROP TABLE IF EXISTS usage_billing_entries;
DROP TABLE IF EXISTS usage_billing_providers;

DROP INDEX IF EXISTS idx_usage_logs_provider_model_created;
ALTER TABLE usage_logs
    DROP COLUMN IF EXISTS billing_detail,
    DROP COLUMN IF EXISTS cost_source;
