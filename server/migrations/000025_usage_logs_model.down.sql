-- 000025_usage_logs_model 的回滚：删掉 model 列（含列注释随列一起消失），
-- 与 up 严格互逆。

ALTER TABLE usage_logs
    DROP COLUMN model;
