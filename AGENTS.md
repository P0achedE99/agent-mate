# AgentMate 开发规约（给在本仓库工作的 AI agent 与人）

本文件是仓库级硬规约。任务简报与本文冲突时，先向编排者确认，不要自行取舍。

## 目录与命名

- 顶层骨架固定：`server/`（后端）、`web/client/`（网站，Vue；管理员功能并入这里，不另建后台应用）、`mobile/android/`（安卓）、`deploy/`（部署）、`docs/`（文档）。目录名不得改写成同义词；不提前建空的占位目录。
- 后端目录职责：`cmd/<name>/`（入口，只做装配与退出，不写业务）、`internal/config/`、`internal/pkg/`（通用基础能力）、`internal/infra/`（外部依赖连接与健康检查）、`internal/module/`（业务模块）、`migrations/`（SQL 迁移）、`api/`（接口契约）。
- Go 代码：标识符用英文，注释用中文且只解释"为什么"；日志与给用户看的错误信息用中文。文件名小写下划线（`access_log.go`）。
- 配置文件：模板 `server/config/config.example.yaml` 进版本库；真实 `config.yaml` 不进版本库。

## 配置规则

- 进程读取**当前工作目录**下的 `config/config.yaml` 作为兜底（相对路径写死）；环境变量优先，逐字段合并。命名规则 `AGENTMATE_<节名>_<字段名>`（大写蛇形，如 `AGENTMATE_DATABASE_PASSWORD`），列表与映射类型加 `_JSON` 后缀（值是一段 JSON）。配置文件不存在时，环境变量把必填项给全即可启动；文件存在但解析失败要报错。
- 配置节固定十二个 + `bootstrap`：`server`、`deployment`、`jwt`、`security`、`cors`、`database`、`redis`、`rabbitmq`、`oss`、`worker`、`agent`、`log`、`bootstrap`。加节或字段先改 `internal/config` 与模板，保持一一对应。
- 新增配置必须：模板补默认值与环境变量名对照表 → 结构体补字段与 yaml tag → `Validate()` 补校验（错误信息指出具体字段，且不得包含密码密钥值）。守卫测试 `TestTemplateEnvTableComplete` 保证模板不漏项。
- 生产模式额外校验（`deployment.production=true`）不得删弱，且对环境变量来的值同样生效：JWT 密钥 ≥ 32 字符、加密主密钥 32 字节 base64 且非模板值、`database.sslmode != disable`、`server.base_url` 是 https、`server.trusted_proxies` 非空。
- 开发默认端口与 `deploy/devdeps.compose.yml` 一一对应：接口服务 18090、Worker 18091、PG 5433、Redis 6380、RabbitMQ 5674、MinIO 9100。改一处必须同步另一处。

## 密钥纪律（最高优先级）

- 任何密钥（密码、JWT 密钥、加密主密钥、API Key）只能进本机不进版本库的 `config/config.yaml`，或服务器上不进版本库的环境变量文件（systemd `EnvironmentFile` 注入，模板见 `deploy/agentmate.env.example`）。
- 不得写进：代码、测试、注释、日志、文档、compose 文件（生产）、issue、提交信息。
- 日志里绝不打印密码或密钥值；错误信息只报字段名不报值，环境变量类型/解析错误同理。
- 测试一律用明显的假密钥（如 `unit-test-secret`）。

## 业务模块规范（internal/module）

- 每个业务模块一个目录 `internal/module/<name>/`，固定四件套：
  - `handler.go`：Gin 路由与参数绑定，只做协议转换；
  - `service.go`：业务逻辑；
  - `repo.go`：数据访问（GORM），仅本模块可用；
  - `model.go`：表模型与传输对象。
- 模块实现 `Mount(r *gin.RouterGroup)`，由 `internal/app` 统一挂到 `/api/v1` 下，模块不自起 HTTP 服务。
- 跨模块只能调用对方的 service 接口，禁止直接访问对方 repo。
- 依赖用构造函数显式注入，不用包级全局变量（`internal/pkg/resp` 的默认 logger 注入是唯一例外）。
- 基础设施依赖经 `(*app.App).C()` / `(*app.Worker).C()` 拿 `app.Container`，不在模块间另开共享通道。
- 接口契约先行：动接口先改 `server/api/openapi.yaml`。

## 模块注册规范（internal/module/registry）

- `cmd/*/main.go` 与 `internal/app` 是固定装配点，业务模块**永远不改它们**，也不改别人的注册文件。
- 每个业务模块在 `internal/module/registry/<模块名>.go` 放一个 `init()`，调用
  `registry.Register(app.Definition{...})` 完成自我登记：
  - `Name` 用模块目录名，重复注册同名会 panic；
  - `Order` 决定装配与引导顺序，小的先执行，同级按 `Name` 升序；
  - `Server` 返回要挂载的 `module.Module` 列表，可为 nil；
  - `Bootstrap` 返回首次启动引导步骤，**步骤必须幂等**（标记位由 app 统一管理），可为 nil；
  - `Worker` 返回队列名到 `app.ConsumerFunc` 的映射，可为 nil。
- 两个入口在装配时调用 `app.BuildServer` / `app.BuildWorker`，按 `registry.Definitions()`
  的顺序完成模块挂载、引导步骤与消费者登记。新增模块只加自己的注册文件。
- 队列名统一以 `agentmate.` 开头且已在 `internal/infra/mq` 一次性声明，模块不自建拓扑。

## ID 与主键规范

- 业务实体 ID 一律是**字符串形式的 UUID**：Go 里用 `string` 传递（context、DTO、令牌声明同理），
  不用 `int64`。
- ID 由应用层在写入前用 `internal/pkg/idgen` 的 `NewID()` 生成（UUID v7，时间有序，对索引友好）；
  数据库不生成 ID，序列与自增主键一律不用。
- 数据库主键列统一用 `uuid` 类型；表之间的引用列也是 `uuid`，但迁移里禁止建跨模块外键。
- 令牌的 `jti`、请求 ID 等辅助标识同样用 `NewID()` 生成。

## 数据库迁移规则

- 用 golang-migrate，SQL 嵌入二进制（`migrations/migrate.go`），up/down 成对；禁止 GORM AutoMigrate。
- 文件名 `NNNNNN_描述.up.sql` / `NNNNNN_描述.down.sql`。**六位序号由编排者分配，并行开发时禁止自行挑号**。
- 迁移里禁止建跨模块的外键；模块之间只通过 service 接口协作。
- 已合入的迁移文件不得修改内容，只允许新增。
- 扩展（pgvector 等）只在初始化迁移里 `CREATE EXTENSION IF NOT EXISTS`。

## 队列命名

- RabbitMQ 队列名统一以 `agentmate.` 开头，声明统一走 `internal/infra/mq` 的 `DeclareTopology` 拓扑表，禁止散落在业务代码里直接声明。

## 常用命令

```bash
cd server
go build ./...                    # 编译
go vet ./...                      # 静态检查
go test ./...                     # 单元测试
gofmt -w .                        # 格式化（提交前）
go run ./cmd/server --migrate     # 迁移并启动接口服务 :18090
go run ./cmd/worker               # 启动 Worker :18091
go run ./cmd/server --check-config   # 只加载校验配置并打印来源摘要，不启动服务
docker compose -f deploy/devdeps.compose.yml up -d   # 起开发依赖
```

## 提交与验收

- 动手前读 `docs/需求.md`（做什么）与 `docs/规划书.md`（怎么做）；两者冲突以需求为准。这两份文档只在开发主仓里，公开镜像仓库不含 `docs/`，不要把它们复制或改写进公开文件。
- 每个切片完成的标准：构建过、vet 过、相关测试过、对照验收口径逐条自检。
- 测试里不连真实外部服务；集成测试用 testcontainers 拉真实依赖。
- 不执行 `git commit`/`push`，除非任务简报明确要求。
