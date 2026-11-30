# migrations

golang-migrate 的 SQL 迁移目录，`*.up.sql` 与 `*.down.sql` 成对出现，经 `embed.FS` 打进二进制（`cmd/server --migrate` 启动时执行）。不用 GORM AutoMigrate。

## 编号规则（重要）

- 文件名格式 `NNNNNN_描述.up.sql` / `NNNNNN_描述.down.sql`，六位序号从 1 递增。
- **六位序号由编排者统一分配。并行开发时禁止自行挑号**：两人同时挑 `000002` 会造成冲突，合并后序号乱序。
- 描述用小写英文与下划线，例如 `000002_users.up.sql`。

## 编写规则

- 每个迁移必须有可执行的 down 文件；up/down 严格对称。
- **禁止建跨模块的外键**：模块之间只通过 service 接口协作，表之间不做外键耦合（同模块内的外键允许）。
- 本项目共用 PostgreSQL 且启用了 pgvector：扩展相关语句统一写进 `000001_init` 这类初始化迁移，业务迁移不重复执行 `CREATE EXTENSION`。
- 迁移执行顺序由序号决定，已有迁移文件一经合入不得修改内容，只允许新增。

## 本地手工执行（调试用）

正常路径是 `go run ./cmd/server --migrate`。如需在 SQL 客户端里核对：

```bash
# 查看当前版本
docker exec -i $(docker ps -qf name=agentmate-postgres) psql -U agentmate -d agentmate -c "select version, dirty from schema_migrations;"
```
