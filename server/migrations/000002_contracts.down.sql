-- 000002_contracts 的回滚：删除用量日志与登录设备两张契约表。
DROP TABLE IF EXISTS devices;
DROP TABLE IF EXISTS usage_logs;
