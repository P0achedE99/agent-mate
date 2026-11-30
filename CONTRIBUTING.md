# 参与开发（CONTRIBUTING）

## 反馈问题

- 一般问题与功能建议：GitHub Issues，分别使用「Bug 反馈」与「功能建议」表单。
- 安全漏洞：**不要**公开提 issue。请发邮件到 `1474914588@qq.com`，我们在修复发布前不公开细节。

## 开发环境

环境搭建（Go / Node / pnpm / Android SDK / Docker）见 [README.md](README.md)。
开发依赖栈（PostgreSQL 16 + pgvector、Redis、RabbitMQ、MinIO）：

```bash
docker compose -f deploy/devdeps.compose.yml up -d
```

四个服务的端口与 `server/config/config.example.yaml` 的开发默认值一一对应，`docker compose ... ps` 四个服务应 healthy。

## 三端门禁（提交前逐条跑过）

后端（`server/`）：

```bash
go build ./...
go vet ./...
go test ./...
```

网页（`web/client/`）：

```bash
pnpm build          # 含 vue-tsc 类型检查
pnpm lint
pnpm test
pnpm format:check
```

安卓（`mobile/android/`）：

```bash
./gradlew build
```

## 代码约定

完整的仓库级规约见 [AGENTS.md](AGENTS.md)，要点：

- 后端业务模块固定四件套（`handler.go` / `service.go` / `repo.go` / `model.go`），模块在 `internal/module/registry` 自注册，不改装配点与别人的注册文件；
- 跨模块只调用对方 service 接口，禁止直接访问对方 repo；
- 业务 ID 一律为字符串形式的 UUID（UUID v7，应用侧用 `internal/pkg/idgen` 生成，数据库不生成 ID）；
- 动接口先改 `server/api/openapi.yaml`，契约先行，前端用 `pnpm gen:api` 重新生成客户端；
- 数据库迁移 up/down 成对，已合入的迁移不改内容，迁移里禁止跨模块外键；
- RabbitMQ 队列名以 `agentmate.` 开头，拓扑统一在 `internal/infra/mq` 声明；
- 密钥纪律（最高优先级）：任何密码、JWT 密钥、加密主密钥不进代码、测试、注释、日志、文档与提交信息，测试只用明显假密钥。

## 提交 PR

1. 从 `main` 拉分支（建议命名 `feature/<主题>` 或 `fix/<主题>`）。
2. 动了对外接口的，先更新 `server/api/openapi.yaml` 并重跑 `pnpm gen:api`。
3. 按 `.github/PULL_REQUEST_TEMPLATE.md` 填写描述：动机、改动点、影响面。
4. 跑完上面的三端门禁，在模板自检清单逐项勾选后再提交审查。
5. 涉及数据库变动的，迁移 up/down 成对；涉及新配置的，同步 `server/config/config.example.yaml` 与环境变量对照表。

## 验收口径

每个切片完成的标准：构建过、vet 过、相关测试过、对照验收口径逐条自检。测试一律不连真实外部服务；集成测试用 testcontainers 拉真实依赖。
