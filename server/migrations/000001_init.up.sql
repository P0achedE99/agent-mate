-- 000001_init: 初始表结构。
-- 建系统设置表；启用 pgvector 扩展（本项目专用库，改动互不影响其他项目）。
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE system_settings (
    key        TEXT PRIMARY KEY,
    value      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE system_settings IS '系统级键值设置（引导标记、全局开关等）';
