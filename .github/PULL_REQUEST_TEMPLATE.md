<!-- 提交前请逐项自检；勾选表示已在本机完成 -->

## 变更说明

<!-- 做了什么、为什么；动了对外接口的，注明对 server/api/openapi.yaml 的影响 -->

## 关联

<!-- 关联 issue / 需求条目，无则写「无」 -->

## 变更范围

- [ ] server
- [ ] web
- [ ] mobile
- [ ] deploy / docs

## 自检清单

- [ ] `go build ./...`、`go vet ./...`、`go test ./...` 通过（涉及后端）
- [ ] `pnpm build`、`pnpm lint`、`pnpm test`、`pnpm format:check` 通过（涉及网页）
- [ ] `./gradlew build` 通过（涉及安卓）
- [ ] 动了接口：`server/api/openapi.yaml` 已先行修改，`pnpm gen:api` 已重跑
- [ ] 数据库迁移 up/down 成对；未修改已合入的迁移文件
- [ ] 新增配置已同步 `server/config/config.example.yaml` 与环境变量对照表
- [ ] 未把任何密钥/口令写进代码、测试、文档与提交信息
- [ ] 队列/拓扑变更统一走 `internal/infra/mq` 声明
