<p align="center">
  <img src="docs/branding/export/web/icon-256.png" alt="AgentMate" width="120" height="120">
</p>

<h1 align="center">AgentMate · 开源自托管个人智能体</h1>

带网页端与安卓客户端的自托管个人智能体助手：流式对话、知识库问答、长期记忆、工具调用与 MCP、语音、自动化与自主任务。模型渠道与全部数据都由你自己掌握——部署在你自己的服务器上。

[![CI](https://img.shields.io/github/actions/workflow/status/P0achedE99/agent-mate/ci.yml?label=CI)](https://github.com/P0achedE99/agent-mate/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0%20with%20Additional%20Terms-blue.svg)](LICENSE)
[![在线站点](https://img.shields.io/badge/%E5%9C%A8%E7%BA%BF%E7%AB%99%E7%82%B9-ai.agent--mate.top-4f46e5.svg)](https://ai.agent-mate.top)

AgentMate is a self-hosted personal AI agent assistant with a web app and an Android client. Its agents stream answers, search the web, call custom HTTP tools and MCP servers, answer questions with citations from your own documents, keep long-term memories, run scheduled automations, pursue goals as background sub-agents, and help with daily trivia such as todos, expenses and voice notes. The backend is a modular Go monolith (Gin + GORM + PostgreSQL/pgvector + Redis + RabbitMQ + MinIO) shipped as one API server and one async worker; the web app is Vue 3 + TypeScript + Vite + Tailwind CSS, and the Android app is Kotlin + Jetpack Compose. Licensed under Apache-2.0 with additional terms — see [许可](#许可).

> 仓库说明：开发主仓在 Gitee，GitHub 为公开发布镜像，Go 模块路径保持 `gitee.com/poached-egg666/agentmate/server` 不变。从 GitHub 克隆后构建与运行完全正常，只是不能把 `server` 作为 Go 库 import 到其他项目。

## 功能特性

**对话与智能体**

- 流式对话（SSE）：消息分支与重新生成、会话文件夹 / 置顶 / 归档、每人一个长期主对话
- 自定义智能体：提示词、模型渠道、能力开关与技能包，会话内可切换
- 子 agent：聊天中把目标派给后台子 agent，主对话不被阻塞，完成后回会话汇报
- 会话公开分享链接、导出 Word

**知识与记忆**

- 知识库：文档上传与分块，pgvector 向量检索 + 全文检索，回答带可定位引用，支持扫描件识别
- 长期记忆：自动提取与人工管理，敏感信息不自动记，可在设置里查看 / 编辑 / 删除

**工具与联网**

- 自定义 HTTP 工具与 MCP 服务器
- 联网搜索与网页抓取
- 技能包：Markdown 编写，智能体按需加载

**主动服务**

- 自动化：定时、指定时间单次、Webhook 触发，带动作编排与运行记录
- 到点主动发消息：提醒与结果回到主对话，安卓端弹框提示；统一收件箱与通知中心
- 自主任务：给一个目标，子 agent 自己执行到完成并汇报，支持干预

**日常生活**

- 待办清单；轻量记账：一句话或语音记账、月度预算与超支提醒；笔记
- 口语速记：长录音分段转写，速记详情可生成会议纪要
- 用量统计与费用对账：能取到真实金额就按渠道账单展示

**语音与多模态**

- 语音输入、边生成边朗读、轮替式语音通话（可打断）
- 对话内生图与生视频（不设独立页面）

**账号与数据自主权**

- 模型渠道（对话 / 向量 / 语音识别 / 语音合成 / 搜索 / 抓取）全部由用户自配、互不可见
- 存储占用查看、导出全部数据（JSON）、清空对话、注销账号，高危操作二次确认
- 多用户邀请制：没有自助注册，账号由管理员创建，首次登录强制改密；管理员功能（开户、系统设置、运行监控）并入普通网站

**两端体验**

- Web 与 Android 登录同一账号、同一份数据；安卓端抽屉导航覆盖对话、智能体、知识库、记忆、自动化、自主任务、待办、记账、速记等，另有桌面小组件（对话速问 / 待办 / 语音）

## 架构概览

```
        ┌──────────────────┐       ┌─────────────────────┐
        │   Web（Vue 3）    │       │  Android（Compose）  │
        └────────┬─────────┘       └──────────┬──────────┘
                 │   REST + SSE（/api/v1）     │
                 └──────────────┬──────────────┘
                                ▼
          ┌─────────────────────────────────────────┐
          │  agentmate-server :18090  接口服务        │
          │  agentmate-worker :18091  异步 Worker     │
          └────┬──────────┬──────────┬──────────┬────┘
               ▼          ▼          ▼          ▼
          PostgreSQL    Redis     RabbitMQ     MinIO
          + pgvector   缓存/限流   异步队列     对象存储
```

- 接口服务（`server/cmd/server`）：Go 模块化单体，业务模块在 `server/internal/module/` 按 handler / service / repo / model 四件套组织，经 registry 自我登记统一装配；启动带 `--migrate` 先执行 golang-migrate SQL 迁移（迁移文件嵌入二进制）
- 异步 Worker（`server/cmd/worker`）：消费 RabbitMQ 队列（队列名统一 `agentmate.` 前缀），承担生成类与主动服务等后台任务
- 接口契约唯一来源：`server/api/openapi.yaml`
- 生产部署网页与接口同域，对象存储独立域名 `oss.agent-mate.top`

## 目录结构

```
agentmate/
├── server/                 # Go 后端
│   ├── cmd/server/         #   接口服务入口（--migrate 先迁移再服务）
│   ├── cmd/worker/         #   异步 Worker 入口
│   ├── config/             #   config.example.yaml 模板；真实 config.yaml 不进版本库
│   ├── internal/config/    #   配置加载与校验
│   ├── internal/pkg/       #   通用基础能力（日志/错误/响应/JWT/加密/SSE/分页）
│   ├── internal/infra/     #   PostgreSQL、Redis、RabbitMQ、MinIO 连接与健康检查
│   ├── internal/module/    #   业务模块（handler/service/repo/model 四件套）
│   ├── migrations/         #   golang-migrate SQL 迁移（嵌入二进制）
│   └── api/                #   OpenAPI 接口契约（唯一来源）
├── web/                    # pnpm workspace
│   ├── client/             #   Vue 3 + TypeScript 用户端
│   └── packages/design-tokens/  #   设计令牌包
├── mobile/android/         # 安卓客户端（Kotlin + Jetpack Compose）
├── deploy/                 # 开发依赖 compose、生产部署、systemd、nginx、脚本
├── docs/                   # 需求、规划书；docs/branding/ 为品牌资源
└── scripts/                # 品牌素材导出等脚本
```

## 快速开始（开发环境）

### 前置

| 工具 | 要求 |
|---|---|
| Go | 1.27 或更高 |
| Node | 22 或更高，pnpm 10（仓库 `packageManager` 钉住 pnpm@10.34.5，可用 `corepack enable` 启用） |
| Docker | 用于起开发依赖 |
| Android Studio | 仅跑安卓端需要 |

### 步骤

```bash
# 1. 起开发依赖（PostgreSQL/pgvector 5433、Redis 6380、RabbitMQ 5674、MinIO 9100）
docker compose -f deploy/devdeps.compose.yml up -d
docker compose -f deploy/devdeps.compose.yml ps   # 等四个服务都是 healthy

# 2. 复制并填写配置（开发默认值已与 compose 对齐，敏感项需替换 CHANGE_ME 占位）
cd server
cp config/config.example.yaml config/config.yaml
```

编辑 `server/config/config.yaml`：

- `jwt.secret_key`：至少 32 字节的强随机值（任何模式下短密钥都会拒绝启动）
- `security.encrypt_key`：32 字节 base64，用 `openssl rand -base64 32` 生成
- `bootstrap.admin_email` / `bootstrap.admin_password`：首个管理员的邮箱与初始密码（占位值必须替换）
- 数据库、Redis、RabbitMQ、MinIO 的开发默认值已与 `deploy/devdeps.compose.yml` 一一对应，无需改动

配置也可整体用环境变量注入（`AGENTMATE_节名_字段名`，列表与映射加 `_JSON` 后缀），环境变量优先、配置文件兜底；部署前可用 `go run ./cmd/server --check-config` 校验并查看来源摘要。

```bash
# 3. 迁移并启动接口服务（:18090）
go run ./cmd/server --migrate
#   GET http://127.0.0.1:18090/healthz 四项依赖应全 healthy

# 4. 另开终端启动 Worker（:18091）
go run ./cmd/worker
#   GET http://127.0.0.1:18091/healthz
```

两个进程都以 Ctrl+C（SIGTERM）优雅退出，接口服务会给进行中的流式连接留出收尾时间。

### 首个管理员与账号

- 接口服务**首次启动**时按 `bootstrap.admin_email` / `bootstrap.admin_password` 自动创建管理员（幂等步骤，见 `server/internal/module/registry/auth.go`）
- 没有自助注册：账号一律由管理员在网站里创建，系统生成随机初始密码且只向管理员展示一次；用户首次登录被强制要求设置新密码

### 跑网页端

```bash
cd web
pnpm install
cd client
pnpm dev
```

打开 <http://127.0.0.1:5173>。Vite dev server 已把 `/api` 代理到 `127.0.0.1:18090`，无需额外配置。

### 跑安卓端

用 Android Studio 打开 `mobile/android/`，直接 Run 到模拟器：debug 包默认连宿主机的 `http://10.0.2.2:18090/api/v1/`。真机调试先执行 `adb reverse tcp:18090 tcp:18090`，再用 `./gradlew :app:installDebug -PdevHost=127.0.0.1` 安装。

## 测试与质量门禁

```bash
# 后端
cd server
go build ./... && go vet ./... && gofmt -l . && go test ./... -count=1

# 网页（先在 web/ 安装依赖）
cd web && pnpm install && cd client
pnpm typecheck && pnpm lint && pnpm test

# 安卓
cd mobile/android
./gradlew :app:testDebugUnitTest :app:lintDebug
```

三端门禁在 GitHub Actions 上以三个独立作业并行执行（`.github/workflows/ci.yml`，push 到主分支（Gitee 的 master / GitHub 镜像的 main）与所有 PR 触发）。

## 部署

两种生产形态二选一，文档齐全：

- **二进制 + systemd + 宿主机 nginx + Let's Encrypt**：见 [deploy/README-production.md](deploy/README-production.md)，含「全新服务器从零上线」完整流程与上线前清单
- **单机 Docker Compose**（中间件、接口服务、Worker、网站、TLS 网关一套起齐）：见 [deploy/compose/README.md](deploy/compose/README.md)

在线站点：<https://ai.agent-mate.top>（对象存储 `oss.agent-mate.top`，产品介绍页 <https://www.agent-mate.top>）。

## 文档索引

| 文档 | 内容 |
|---|---|
| [docs/需求.md](docs/需求.md) | 做什么：已确认的需求、范围与验收口径 |
| [docs/规划书.md](docs/规划书.md) | 怎么做：技术选型、架构与里程碑 |
| [server/api/openapi.yaml](server/api/openapi.yaml) | 接口契约（唯一来源，动接口先改它） |
| [deploy/README-production.md](deploy/README-production.md) | 生产部署（二进制 + systemd + nginx） |
| [deploy/compose/README.md](deploy/compose/README.md) | 单机 Docker Compose 部署 |
| [CONTRIBUTING.md](CONTRIBUTING.md) | 贡献指南：开发环境、门禁与提交约定 |
| [AGENTS.md](AGENTS.md) | 给 AI 编码代理的仓库硬规约 |
| [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) | 第三方依赖许可清单 |

## 许可

本项目以 **Apache License 2.0 附加额外条款** 发布（`LICENSE`）：

- 未经版权所有者书面许可，不得「销售」本项目（包括收费的托管/在线服务、付费软件许可）；付费支持与集成服务除外；
- 项目名称、Logo 与品牌元素不随本许可授权，去除或修改前端品牌与版权标识需另行授权；
- 附加条款与 Apache-2.0 正文冲突时，以附加条款为准；
- 因此本许可**不是** OSI 定义的开源许可。

许可全文见 [LICENSE](LICENSE)，相关声明见 [NOTICE](NOTICE)，第三方依赖许可见 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。
