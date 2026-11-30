# AgentMate 生产部署（单机 Docker Compose）

一台服务器跑整套：Postgres、Redis、RabbitMQ、MinIO、接口服务、Worker、网站、对外网关（nginx + TLS）。
只有网关对外发布 **80 / 443**，其余端口都只在 compose 内网里可达。

> 仓库里另有一份 `deploy/README-production.md`，是「二进制 + systemd + 宿主机 nginx、中间件与别的项目共用」的部署方案。
> 新服务器专机专用时用本目录这套即可，两者二选一。

## 镜像清单

| 服务 | 镜像 | 说明 |
|---|---|---|
| postgres | `pgvector/pgvector:pg16` | 必须带 pgvector 扩展（记忆与知识库的向量检索） |
| redis | `redis:7-alpine` | 锁、限流、缓存 |
| rabbitmq | `rabbitmq:3-management-alpine` | 异步任务队列；管理界面只绑在服务器本机 `127.0.0.1:15672` |
| minio | `bitnamilegacy/minio`（固定 digest） | 对象存储。官方 `minio/minio` 在国内镜像站拉不到，所以沿用开发环境验证过的社区构建 |
| minio-init | 同上（一次性容器） | 建私有桶、给应用建只能读写该桶的专用用户 |
| api / worker | 本地构建 `agentmate-server` | Go 二进制（`Dockerfile.server`），迁移 SQL 已嵌入 |
| web | 本地构建 `agentmate-web` | Vue 静态站点 + nginx（`Dockerfile.web`） |
| gateway | `nginx:1.27-alpine` | TLS 终止、反代接口 / 站点 / 对象存储 |

## 1. 准备服务器

- Docker 24+ 与 compose v2 插件（`docker compose version` 能输出版本）。
- 域名解析到服务器公网 IP；防火墙 / 安全组只放行 80、443（22 按需）。
- 建议配置：2 核 4G 起；首次构建要联网拉基础镜像与依赖。

## 2. 拉代码并填密钥

```bash
git clone <仓库地址> /opt/agentmate
cd /opt/agentmate/deploy/compose
cp .env.example .env
chmod 600 .env
vim .env        # 逐项替换；生成命令写在文件头部注释里
```

`.env` 是全部密钥的唯一存放处，已在 `.gitignore` 里，**不要**提交、不要贴到聊天或工单里。
`AGENTMATE_DOMAIN` 不带 `https://`，`AGENTMATE_BASE_URL` 带。

## 3. 证书

首次用 certbot 的 standalone 模式（此时 80 端口还空着）：

```bash
sudo apt install -y certbot        # CentOS: dnf install certbot
sudo certbot certonly --standalone -d 你的域名
sudo mkdir -p /opt/agentmate/deploy/compose/certs
sudo cp /etc/letsencrypt/live/你的域名/{fullchain.pem,privkey.pem} /opt/agentmate/deploy/compose/certs/
sudo chmod 600 /opt/agentmate/deploy/compose/certs/privkey.pem
```

续期（certbot 默认每天检查两次，到期前 30 天续）：网关已经占了 80，改用 webroot 模式——
网关把 `/.well-known/acme-challenge/` 指向 `/var/www/html`，续期钩子负责把新证书拷进 `certs/` 并重载网关：

```bash
sudo tee /etc/letsencrypt/renewal-hooks/deploy/agentmate.sh >/dev/null <<'EOF'
#!/bin/sh
R=/etc/letsencrypt/live/你的域名
D=/opt/agentmate/deploy/compose
cp "$R/fullchain.pem" "$R/privkey.pem" "$D/certs/" && chmod 600 "$D/certs/privkey.pem"
docker compose -f "$D/docker-compose.yml" --env-file "$D/.env" restart gateway
EOF
sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/agentmate.sh
```

已有别的证书（云厂商签发等）也可以：把 `fullchain.pem` 与 `privkey.pem` 放进 `certs/` 即可。

## 4. 启动

```bash
cd /opt/agentmate/deploy/compose
docker compose up -d --build
docker compose ps                 # 全部 Up（healthy），minio-init 显示 Exited (0)
docker compose logs -f api       # 首次启动能看到迁移与引导（建管理员）日志
```

接口服务带 `--migrate` 启动，数据库迁移自动执行（幂等）。

## 5. 验证

```bash
curl https://你的域名/api/v1/healthz         # {"code":0,...,"data":{"status":"ok"}}，四项依赖 healthy
# SSE 不断流：下面这条要立刻输出事件行并持续挂着
curl -N -H "Accept: text/event-stream" -H "Authorization: Bearer <登录拿到的令牌>" https://你的域名/api/v1/events
```

浏览器打开 `https://你的域名` → 用 `.env` 里的管理员邮箱与初始密码登录 → 「用户管理」里给用户建账号
（初始密码只显示一次；账号一律由管理员创建，不发放邀请码）。上线后立刻在网站里改掉管理员初始密码。

对象存储：上传一张头像能在页面里看到即可（预签名地址走同域名的 `/agentmate/` 前缀，由网关原样转发给 MinIO）。

网关的边缘规则（`nginx/gateway.conf.template`）：

- 对象存储路径 `/agentmate/` 只放行读方法（`GET`/`HEAD`）——上传一律走接口 `POST /api/v1/files`（边缘上限 64 MB，与后端一致），外部没有直写桶的通路；响应带沙箱安全头（`nosniff`、`Content-Security-Policy: sandbox`、`X-Frame-Options: DENY`），用户内容即便被当文档打开也在不透明源里执行不了脚本。
- 接口路径 `/api/` 响应带 `nosniff` 与 `X-Frame-Options`；语音转写上传 `POST /api/v1/voice/transcriptions` 单独放宽到 10 MB（后端上限约 8 MiB）。
- 公开分享路由 `/api/v1/shares/` 的令牌在 URL 路径里，该路径已关闭访问日志，令牌不落盘。

## 6. 更新与回滚

```bash
cd /opt/agentmate && git pull
cd deploy/compose && docker compose up -d --build     # 只重建有变化的镜像并滚动替换
docker image prune -f
```

迁移只向前；回滚代码前先用旧镜像起 Worker 与接口（数据库已升级的版本旧代码未必兼容），
重要升级前先做一次备份（见下）。

## 7. 备份

数据都在命名卷里（`pg_data`、`minio_data`、`redis_data`、`mq_data`），另加 `.env` 与 `certs/`。

```bash
cd /opt/agentmate/deploy/compose
# 数据库（用 .env 里的库与用户；密码由容器内的环境变量提供，不写在命令行里）
docker compose exec -T postgres sh -c 'pg_dump -U agentmate -d agentmate -Fc' > /opt/backup/agentmate-$(date +%F).dump
# 对象存储：直接打包卷
docker run --rm -v agentmate_minio_data:/data -v /opt/backup:/backup alpine tar czf /backup/minio-$(date +%F).tgz -C /data .
cp .env /opt/backup/agentmate.env && chmod 600 /opt/backup/agentmate.env
```

Redis 与 RabbitMQ 里只有锁、限流计数和在途任务，不需要备份。

## 8. 常见问题

- **`AGENTMATE_SERVER_TRUSTED_PROXIES_JSON` 与网段**：compose 把内网固定在 `172.28.0.0/16`，
  网关在这个网段里，所以可信代理就是它。要改网段时两处一起改。服务器前面再加 CDN / 负载均衡时，
  把它们的回源网段追加进这个数组，否则真实访客 IP 解析不出来（限流会按同一个 IP 算）。
- **后端访问自己的预签名地址**：接口与 Worker 会把站点域名解析到宿主机（`extra_hosts: host-gateway`），
  不依赖公网回环；服务器前面有 CDN 时这条解析会绕过 CDN 直连网关，功能不受影响。
- **出站请求不走环境代理**：模型渠道、知识库 URL 导入、工具、MCP、自动化 webhook 等由用户配置
  目标地址的出站请求**不支持** `HTTP_PROXY / HTTPS_PROXY`（出站防护要在拨号那一刻校验真实目标 IP）。
  需要出网代理的网络请在网关层做透明代理，详见 `deploy/README-production.md` 5.6。
- **RabbitMQ 管理界面**：`ssh -L 15672:127.0.0.1:15672 服务器` 后在本机浏览器打开 `http://127.0.0.1:15672`
  （用户 `agentmate`，密码 = `.env` 的 `RABBITMQ_PASSWORD`）。
- **MinIO 控制台**默认没有发布；需要时 `docker compose port minio 9001` 不可用时，
  临时加一条 `ports: ["127.0.0.1:9001:9001"]` 再 `up -d minio`。
- **国内拉不动镜像**：`pgvector`、`redis`、`rabbitmq`、`nginx`、`golang`、`node`、`alpine` 在主流镜像站都有；
  MinIO 已固定为可拉的社区构建。Go 构建走 `goproxy.cn`，服务器在海外可在 `Dockerfile.server` 里改回 `direct`。
- **日志**：`docker compose logs -f api` / `worker`；应用日志是 JSON 格式，便于采集。
