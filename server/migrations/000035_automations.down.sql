-- 000035_automations 的回滚：先删运行记录表再删自动化表（与建表顺序互逆）。
DROP TABLE automation_runs;
DROP TABLE automations;
