-- 000032 的回滚：删除 MCP 服务器表。
-- 先删约束再删表，与 up 顺序相反。

ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_tools_array;
ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_status;
ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_transport;

DROP TABLE IF EXISTS mcp_servers;
