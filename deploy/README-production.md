# ============================================================
# AgentMate 生产部署说明
#
# 两种部署形态，按服务器现状二选一：
#   全新服务器（上面什么都没有）→ 走「零、全新服务器从零上线」，中间件由
#     deploy/middleware.compose.yml 起在服务器本机（端口全绑 127.0.0.1）；
#   服务器上已有共用中间件（与 Nucleus 共用那台）→ 跳过零节，直接从第一节
#     开始，只建自己的库、vhost、桶与专用账号等资源，按 agentmate 代号隔离。
# 其余章节两种形态通用。
# ============================================================

# AgentMate 生产部署说明

照 Nucleus 的方式部署：Go 二进制 + systemd + nginx + Let's Encrypt。
2026-11-30 首次生产上线的实际路径是零节（全新服务器从零起），下文已按
当时的实战结论回填。

## 零、全新服务器从零上线

服务器上没有任何现成中间件时走本节，按 0.1 → 0.9 顺序执行；命令可直接
复制执行（`<占位符>` 除外）。开发机先按第三节打好上线包并传到服务器。

### 0.1 装 Docker 与基础工具

```bash
sudo apt-get update
sudo apt-get install -y docker.io docker-compose-v2 nginx curl certbot
sudo systemctl enable --now docker
docker compose version   # 确认 compose v2 可用
```

（也可按 Docker 官方文档装 docker-ce 与 compose 插件，效果相同；nginx 与
certbot 也可以到 0.7 再装，一次装齐省事。）

### 0.2 上传并解压上线包

```bash
sudo mkdir -p /opt/agentmate
sudo tar -xzf agentmate-server-<短哈希>.tar.gz -C /opt/agentmate
# 本节后续步骤用的 deploy/ 文件都在 /opt/agentmate/deploy/ 下；
# 目录属主等到 0.5 建完系统用户再统一 chown
```

### 0.3 导入 MinIO 镜像

MinIO 用的是 Bitnami 归档镜像（`deploy/devdeps.compose.yml` 钉的摘要
`sha256:451fe6858cb7…` 就是它）。**该镜像在 Docker Hub 已不可拉取**
（repository does not exist），新服务器只能用从别的机器导出的镜像文件：

```bash
# —— 在已有这台 MinIO 的机器上导出（按镜像 ID）——
# 注意: Docker 29 对按摘要拉取的镜像，docker images 显示成 repo:latest，
# 但按「名字:标签」inspect / tag / save / run 都报 No such image，
# 必须按镜像 ID 引用（docker images --digests 里找）：
docker save <镜像ID> -o minio-image.tar

# —— 在新服务器上导入并打本地标签（编排文件按 agentmate/minio:local 引用，
#     并声明 pull_policy: never，compose up 绝不会去拉取）——
docker load -i minio-image.tar
docker images --digests | grep -i minio   # 找到刚导入的镜像 ID
docker tag <镜像ID> agentmate/minio:local
```

### 0.4 起中间件（PostgreSQL / Redis / RabbitMQ / MinIO）

```bash
sudo install -d -m 700 /opt/agentmate-middleware
sudo cp /opt/agentmate/deploy/middleware.env.example /opt/agentmate-middleware/.env
# 把全部口令一次性替换成随机值（过程不回显任何值）：
sudo bash -c '
set -e
f=/opt/agentmate-middleware/.env
for k in PG_PASSWORD REDIS_PASSWORD MQ_PASSWORD MINIO_ROOT_PASSWORD OSS_USER_PASSWORD; do
  sed -i "s|^$k=.*|$k=$(openssl rand -hex 24)|" "$f"
done
chown root:root "$f"; chmod 600 "$f"
'
sudo cp /opt/agentmate/deploy/middleware.compose.yml /opt/agentmate-middleware/compose.yaml
cd /opt/agentmate-middleware && sudo docker compose up -d
sudo docker compose ps    # postgres/redis/rabbitmq/minio 四个 healthy；
                          # minio-init 是一次性容器，exited(0) 即成功
```

说明：

- 首次启动自动完成：pgvector 扩展（镜像初始化脚本）、RabbitMQ 用户/密码/
  vhost（环境变量注入）、MinIO 私有桶 `agentmate` + 只授权该桶的专用用户
  `agentmate`（minio-init 一次性容器，策略 JSON 与 5.3 一致）。不需要再
  手工执行第一节的初始化块。
- 全部端口只绑 `127.0.0.1`，公网访问一律经 nginx；控制台端口
  （RabbitMQ 15673 / MinIO 9001）要看的话走 SSH 隧道。

### 0.5 系统用户与环境变量文件

```bash
sudo useradd -r -s /usr/sbin/nologin agentmate
sudo chown -R agentmate:agentmate /opt/agentmate
```

环境变量文件：先从模板落一份，再把中间件口令与随机生成的应用密钥回填
（过程不回显任何值；口令直接从 0.4 的 `.env` 里取，两边必然一致）：

```bash
sudo install -d -m 700 /etc/agentmate
sudo cp /opt/agentmate/deploy/agentmate.env.example /etc/agentmate/agentmate.env
# 管理员邮箱改成真实值（这是唯一需要人工填的字段）：
sudo sed -i 's/^AGENTMATE_BOOTSTRAP_ADMIN_EMAIL=.*/AGENTMATE_BOOTSTRAP_ADMIN_EMAIL=<你的邮箱>/' \
  /etc/agentmate/agentmate.env
# 生成全部密钥并回填（只生成不打印）：
sudo bash -c '
set -e
app=/etc/agentmate/agentmate.env
mid=/opt/agentmate-middleware/.env
getm() { sed -n "s/^$1=//p" "$mid"; }
sed -i \
  -e "s|^AGENTMATE_DATABASE_PASSWORD=.*|AGENTMATE_DATABASE_PASSWORD=$(getm PG_PASSWORD)|" \
  -e "s|^AGENTMATE_REDIS_PASSWORD=.*|AGENTMATE_REDIS_PASSWORD=$(getm REDIS_PASSWORD)|" \
  -e "s|^AGENTMATE_RABBITMQ_PASSWORD=.*|AGENTMATE_RABBITMQ_PASSWORD=$(getm MQ_PASSWORD)|" \
  -e "s|^AGENTMATE_OSS_SECRET_KEY=.*|AGENTMATE_OSS_SECRET_KEY=$(getm OSS_USER_PASSWORD)|" \
  -e "s|^AGENTMATE_JWT_SECRET_KEY=.*|AGENTMATE_JWT_SECRET_KEY=$(openssl rand -base64 48)|" \
  -e "s|^AGENTMATE_SECURITY_ENCRYPT_KEY=.*|AGENTMATE_SECURITY_ENCRYPT_KEY=$(openssl rand -base64 32)|" \
  -e "s|^AGENTMATE_BOOTSTRAP_ADMIN_PASSWORD=.*|AGENTMATE_BOOTSTRAP_ADMIN_PASSWORD=$(openssl rand -hex 16)|" \
  "$app"
chown root:root "$app"; chmod 600 "$app"
'
```

初始管理员密码已生成在文件里，人工看一次（随后首次登录会强制改密，
改完这行即作废）：

```bash
sudo grep '^AGENTMATE_BOOTSTRAP_ADMIN_PASSWORD' /etc/agentmate/agentmate.env
```

启动前先检查配置（不连依赖，只打印来源摘要）：

```bash
cd /opt/agentmate && sudo deploy/update.sh --check-only
```

### 0.6 systemd 单元

```bash
sudo cp /opt/agentmate/deploy/systemd/agentmate.service        /etc/systemd/system/
sudo cp /opt/agentmate/deploy/systemd/agentmate-worker.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now agentmate agentmate-worker
```

两个单元一起 enable --now 是安全的：Worker 单元里有 `ExecStartPre` 等接口
服务 `/healthz` 通过（最多 120 秒）才起消费进程，不会再抢在数据库迁移完成
前开跑。需要 curl（Ubuntu 自带；Worker 单元前置里已写明）。

### 0.7 nginx 与证书（webroot 方式）

```bash
# 1. 先只放 80 端口块（conf 内「首次部署分割线」以上的部分，443 块引用的
#    证书此刻还不存在），并去掉系统默认站点：
sudo awk '{print} /首次部署分割线/{exit}' \
  /opt/agentmate/deploy/nginx/ai.agent-mate.top.conf \
  | sudo tee /etc/nginx/conf.d/ai.agent-mate.top.conf >/dev/null
sudo rm -f /etc/nginx/sites-enabled/default
sudo nginx -t && sudo systemctl reload nginx

# 2. DNS 四条记录（ai / oss / www / 裸域）都指向本服务器后，三次签发。
#    用 webroot：验证文件落在 /var/www/html/.well-known/acme-challenge/，
#    各 80 块已对该路径直读；不要用 --nginx 插件——它会改写我们的站点配置。
sudo certbot certonly --webroot -w /var/www/html -d ai.agent-mate.top
sudo certbot certonly --webroot -w /var/www/html -d oss.agent-mate.top
sudo certbot certonly --webroot -w /var/www/html -d agent-mate.top -d www.agent-mate.top

# 3. 放完整版 conf（80 + 443），再 reload：
sudo cp /opt/agentmate/deploy/nginx/ai.agent-mate.top.conf /etc/nginx/conf.d/ai.agent-mate.top.conf
sudo nginx -t && sudo systemctl reload nginx

# 4. 自动续期确认：
sudo certbot renew --dry-run
```

续期由 `certbot.timer` 自动执行（webroot 方式续期不会自动 reload nginx），
装一个 deploy 钩子让新证书生效（首次部署执行一次）：

```bash
sudo mkdir -p /etc/letsencrypt/renewal-hooks/deploy
printf '#!/bin/sh\nsystemctl reload nginx\n' \
  | sudo tee /etc/letsencrypt/renewal-hooks/deploy/reload-nginx.sh >/dev/null
sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/reload-nginx.sh
```

### 0.7.1 主机防火墙（ufw）

中间件与应用的端口全部只绑在 127.0.0.1，不开防火墙也不会暴露；但云厂商不一定
提供安全组，所以主机上再开一层 ufw 当第二道保险（云厂商有安全组的，两边都只放
22 / 80 / 443）。**当前 SSH 会话别关**，开完另开一个窗口确认能登再关旧的：

```bash
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow 22/tcp
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw enable          # 会问 y 确认；22 已放行，不会把自己锁在外面
sudo ufw status numbered # 应只有 22 / 80 / 443 三条（v4 与 v6 各一份）
```

开了之后从外网探测，内部端口应是**超时**（包被丢掉）；若是「连接被拒绝」，说明
主机上没有防火墙在挡、只是服务没监听那个地址。Docker 发布的端口会绕过 ufw——
给容器发布端口时一律写 `127.0.0.1:端口:端口`，不要直接发布到 `0.0.0.0`。

### 0.8 备份脚本与 cron

```bash
sudo install -d -m 755 /opt/apps
sudo install -m 700 /opt/agentmate/deploy/backup.sh /opt/apps/backup.sh
sudo tee /etc/cron.d/agentmate-backup >/dev/null <<'CRON'
30 3 * * * root /opt/apps/backup.sh >> /var/log/agentmate-backup.log 2>&1
CRON
sudo /opt/apps/backup.sh   # 立刻跑一次验证（备份目录 /opt/backups/agentmate/）
```

### 0.9 上线前清单

按第六节逐条过一遍（防火墙、端口探测、SSE、对象存储、客户端 IP 等）。

## 一、连接服务器上已有的中间件（规划书 3.6）

本节只适用于「服务器上已有共用中间件」的形态；全新服务器已由零节 0.4 的
`deploy/middleware.compose.yml` 一并起好，端口、库名、vhost、桶与专用用户
都与下表一致，无需再执行本节初始化。

生产配置按环境变量注入，下表的值填进 `/etc/agentmate/agentmate.env`
（密码找服务器运维记录，不写进文档）：

| 中间件 | 地址 | 本项目使用的资源 | 配置节 |
|---|---|---|---|
| PostgreSQL 16 | `127.0.0.1:5432` | 新建库 `agentmate` 和同名角色，启用 `vector` 扩展 | `database` |
| Redis 7 | `127.0.0.1:6379` | 3 号库（Nucleus 用 2 号），key 统一加前缀 `am:` | `redis` |
| RabbitMQ 3 | `127.0.0.1:5673` | 新建 vhost `agentmate` 和同名专用用户，队列名统一以 `agentmate.` 开头 | `rabbitmq` |
| MinIO | `127.0.0.1:9000` | 专用用户（只授权桶 `agentmate`）+ 私有桶 `agentmate`，对外走独立域名 `https://oss.agent-mate.top` | `oss` |

初始化这四项资源（在各容器内执行一次）：

```bash
# PostgreSQL：建角色、建库、启用 pgvector
docker exec -i <pg容器名> psql -U postgres <<'SQL'
CREATE ROLE agentmate LOGIN PASSWORD '<填密码>';
CREATE DATABASE agentmate OWNER agentmate;
\c agentmate
CREATE EXTENSION IF NOT EXISTS vector;
SQL

# RabbitMQ：建专用用户并授权 vhost
docker exec <mq容器名> rabbitmqctl add_user agentmate '<填密码>'
docker exec <mq容器名> rabbitmqctl add_vhost agentmate
docker exec <mq容器名> rabbitmqctl set_permissions -p agentmate agentmate ".*" ".*" ".*"

# MinIO：建私有桶 + 专用用户（只授权该桶；策略 JSON 与完整步骤见 5.3）
docker exec <minio容器名> mc alias set local http://127.0.0.1:9000 '<root用户>' '<root密码>'
docker exec <minio容器名> mc mb --ignore-existing local/agentmate
docker exec <minio容器名> mc anonymous set private local/agentmate
docker exec <minio容器名> mc admin user add local agentmate '<填专用密码>'
#   建策略并绑定：mc admin policy create local agentmate <策略文件>
#                 mc admin policy attach local agentmate --user agentmate
#                 （策略 JSON 见 5.3 第 2 步）
```

注意：现有 PostgreSQL 镜像是 `postgres:16-alpine`，不带 pgvector。
M2A 上线前把镜像换成 `pgvector/pgvector:pg16` 并重启容器（同一大版本，
数据目录通用）。操作前先备份，Nucleus 会中断几十秒。

## 二、配置来源与环境变量文件

配置注入照 Nucleus 的方式：环境变量优先（`AGENTMATE_` 前缀，逐字段覆盖），
`config/config.yaml` 兜底；配置文件可以不放，环境变量把必填项给全即可启动。
环境变量命名与全部配置项的对照表见 `server/config/config.example.yaml` 文件头，
环境变量文件模板见 `deploy/agentmate.env.example`（只有假值，随仓库进版本库；
真实密钥只存在于服务器上的 `/etc/agentmate/agentmate.env`，那个文件不进版本库）。

```bash
sudo mkdir -p /etc/agentmate
sudo cp deploy/agentmate.env.example /etc/agentmate/agentmate.env
sudo vim /etc/agentmate/agentmate.env
#   AGENTMATE_DEPLOYMENT_PRODUCTION=true；
#   按上表填中间件；
#   AGENTMATE_SERVER_TRUSTED_PROXIES_JSON='["127.0.0.1/32"]'；
#   AGENTMATE_SERVER_BASE_URL=https://ai.agent-mate.top；
#   替换全部 CHANGE_ME 占位（JWT 密钥、加密主密钥、数据库/Redis/RabbitMQ 密码、
#   MinIO 密钥、初始管理员密码）
sudo chown root:root /etc/agentmate/agentmate.env
sudo chmod 600 /etc/agentmate/agentmate.env
```

值里含空格、`$`、反引号、引号，或本身就是 JSON（`_JSON` 后缀的变量），
一律用**单引号**把值包起来。不要用双引号：双引号内的 `$` 与反引号会被
shell 展开或执行；单引号在任何加载方式下都原样保留。

生产模式校验对环境变量来的值同样生效：加密主密钥是 32 字节 base64 且非模板值、
sslmode 不是 disable（allow/prefer/require 都放行：本机容器数据库没有 TLS，
`prefer` 先试 TLS 再回退明文即可连上；跨主机部署应把数据库放到 TLS 之后并选
require 及以上）、base_url 是 https、可信代理非空且不含 /0 全网段。
JWT 密钥至少 32 字节的长度要求在所有模式下都强制（不只生产）。

启动前先检查配置（不连接任何依赖；合法退出码 0，失败非 0 并指出字段）。
检查用 update.sh 的 `--check-only`：它按 systemd `EnvironmentFile` 同样的
语义逐行解析环境变量后注入子进程，**不要**用 `source`/`. ` 以 root 身份
加载环境变量文件（会展开 `$`/反引号、吃掉值内引号）：

```bash
sudo /opt/agentmate/deploy/update.sh --check-only
# 打印「配置来源：环境变量 N 项、配置文件 M 项」摘要（只列字段名，不含任何取值）
```

本地开发沿用老习惯：只放 `config/config.yaml`、不带任何环境变量，行为与从前
完全一致（`go run ./cmd/server --migrate` 照常可用）。若生产也放兜底文件，
路径是 `/opt/agentmate/server/config/config.yaml`（属主 agentmate、权限 600、
不进版本库），环境变量里出现过的字段以环境变量为准。

## 三、构建与上传

用 `deploy/pack-release.sh` 一条命令出上线包（交叉编译两个 Go 二进制、
`pnpm build` 网页、收集 deploy/ 部署文件、打包并校验结构、输出 md5）：

```bash
bash deploy/pack-release.sh
# 产物: agentmate-server-<git短哈希>.tar.gz 与同名 .md5（仓库根目录；
#   Git Bash 下换输出目录用 OUT_DIR=/c/... 形式，C:/ 会被 tar 当远程主机）
scp agentmate-server-<短哈希>.tar.gz root@<服务器>:/root/
```

包内顶层含 `server/`、`web/client/dist/` 与 `deploy/`（env 模板、update.sh、
backup.sh、systemd 单元、nginx conf、中间件编排与口令模板都在包里——
update.sh 只校验结构并要求关键产物齐全）。

上传到服务器后解压到 `/opt/agentmate/`，目标布局：

```
/opt/agentmate/
├── server/agentmate-server
├── server/agentmate-worker
├── server/config/config.yaml               # 可选兜底；纯环境变量运行可不放
├── web/client/dist/
└── deploy/
    ├── agentmate.env.example               # 环境变量文件模板（假值）
    ├── update.sh                           # 一键更新脚本
    ├── backup.sh                           # 备份脚本（安装到 /opt/apps/backup.sh）
    ├── pack-release.sh                     # 开发机打包脚本（服务器上用不到，随包带着无妨）
    ├── README-production.md                # 本文件
    ├── middleware.compose.yml              # 全新服务器的中间件编排
    ├── middleware.env.example              # 中间件口令模板
    ├── systemd/agentmate.service
    ├── systemd/agentmate-worker.service
    └── nginx/ai.agent-mate.top.conf
```

## 四、系统用户与 systemd

前置：服务器要有 `curl`（Ubuntu 自带）——Worker 单元的 `ExecStartPre` 用它
等接口服务 `/healthz` 通过（最多 120 秒）再起消费进程；接口服务负责数据库
迁移，这样两个单元一起启动也不会出现 Worker 抢跑迁移的
`relation "worker_failures" does not exist` 日志（2026-11-30 首次上线踩过，
一次性、无害，但已修掉）。沙箱选项与 curl 探测不冲突，无需改单元。

```bash
sudo useradd -r -s /usr/sbin/nologin agentmate
sudo chown -R agentmate:agentmate /opt/agentmate
sudo chmod 755 /opt/agentmate/server/agentmate-server /opt/agentmate/server/agentmate-worker
sudo cp deploy/systemd/agentmate.service        /etc/systemd/system/
sudo cp deploy/systemd/agentmate-worker.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now agentmate agentmate-worker   # 两个一起起是安全的
```

## 五、nginx、TLS 证书与账号创建

全新服务器走零节 0.7 也行，内容与本节一致。证书一律用 **webroot** 方式签发
（`certonly --webroot`）：certbot 只往 `/var/www/html/.well-known/acme-challenge/`
写验证文件，各 80 端口块已对该路径直读；**不要用 `--nginx` 插件**——它会
自动改写我们的站点配置，与「之后放完整版 conf」互相打架
（2026-11-30 上线前演练时确认，最终线上就是 webroot 签的）。

```bash
# 1. 只放 nginx/ai.agent-mate.top.conf 里「首次部署分割线」以上的各 80 块
#    （该文件含 ai / oss / www / 裸域四个主机名，DNS 四条记录都指向本
#    服务器后再签发；443 块引用的证书此刻还不存在，一起放 nginx -t 会失败）
sudo awk '{print} /首次部署分割线/{exit}' \
  deploy/nginx/ai.agent-mate.top.conf \
  | sudo tee /etc/nginx/conf.d/ai.agent-mate.top.conf >/dev/null
sudo nginx -t && sudo systemctl reload nginx
# 2. 三次签发（webroot，证书只落到 /etc/letsencrypt，不碰站点配置）：
sudo certbot certonly --webroot -w /var/www/html -d ai.agent-mate.top
#   → /etc/letsencrypt/live/ai.agent-mate.top/
sudo certbot certonly --webroot -w /var/www/html -d oss.agent-mate.top
#   → /etc/letsencrypt/live/oss.agent-mate.top/
sudo certbot certonly --webroot -w /var/www/html -d agent-mate.top -d www.agent-mate.top
#   → 裸域与 www 合用一张证书（SAN 两个名字），lineage 按首个域名叫
#     /etc/letsencrypt/live/agent-mate.top/
# 3. 放完整版 conf（80 + 443），再 reload
sudo cp deploy/nginx/ai.agent-mate.top.conf /etc/nginx/conf.d/ai.agent-mate.top.conf
sudo nginx -t && sudo systemctl reload nginx
# 4. 自动续期确认
sudo certbot renew --dry-run
```

续期由 `certbot.timer` 自动执行；续期后的新证书要让 nginx 生效，装一个
deploy 钩子（首次部署执行一次；webroot 模式续期不会自动 reload）。
注意重定向要用 `tee`——`sudo printf ... > 文件` 的重定向是当前用户做的，
对 root 才可写的目录会报 Permission denied：

```bash
sudo mkdir -p /etc/letsencrypt/renewal-hooks/deploy
printf '#!/bin/sh\nsystemctl reload nginx\n' \
  | sudo tee /etc/letsencrypt/renewal-hooks/deploy/reload-nginx.sh >/dev/null
sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/reload-nginx.sh
```

### 5.1 SSE 的 nginx 结论（对话流与同步通道都在这组指令下工作）

`location /api/` 的最终形态（逐项都不能少，缺一条就可能出现「回答卡到
最后一次性出现」）：

```nginx
proxy_http_version 1.1;
proxy_set_header Connection "";   # nginx 默认对上游发 Connection: close
proxy_buffering off;              # 关闭代理缓冲（响应亦带 X-Accel-Buffering: no）
proxy_read_timeout 3600s;         # 同步通道是长连接
proxy_send_timeout 3600s;
```

`gzip_types` 不含 `text/event-stream`（SSE 不压缩，压缩会攒缓冲）；
服务端每 15~25 秒发一次心跳，但代理层配置仍需正确——两者各管一头的超时。

### 5.2 上传体积分层

后端允许的最大文件：文档 50 MB、音频 20 MB、图片 10 MB、头像 2 MB
（`server/internal/module/file/validate.go`）。nginx 侧分层放宽：

- `location /api/` 整体 2m（JSON 接口后端自限 1 MB，留余量）；
- 嵌套精确 `location = /api/v1/files`（上传路由）64m（50 MB + multipart 表单开销）。

### 5.3 MinIO 对外地址：共用 MinIO、独立桶、独立域名（关键）

本节的「共用」口径指与 Nucleus 共用同一实例的部署形态；全新服务器的
MinIO 由仓库的 `deploy/middleware.compose.yml` 自带一个（零节 0.4 起的
`agentmate-middleware` 编排里，minio-init 一次性容器已把桶与专用用户建好，
本节第 1、2 步无需再做），行为约束与下面完全相同。

对象存储与 Nucleus 共用同一个 MinIO 实例（`127.0.0.1:9000`），本项目只用
自己的私有桶 `agentmate`，对外访问走独立域名
`https://oss.agent-mate.top`（反代配置是本仓库
`deploy/nginx/ai.agent-mate.top.conf` 里的 oss 站点块，把该域转到
`127.0.0.1:9000`）。
预签名 URL 由后端用 `oss.external_endpoint` 签发，签名覆盖 **Host 与路径**，
形如 `https://oss.agent-mate.top/agentmate/<对象键>?X-Amz-...`
（MinIO 路径式寻址，桶名即路径前缀）。**不要给 AgentMate 用 root 密钥**：
给它建只授权单个桶的专用用户，泄露面最小，后端启动探活也只按桶检查。

1. **建私有桶**（第 1 节初始化块已含）：

   ```bash
   docker exec <minio容器名> mc alias set local http://127.0.0.1:9000 '<root用户>' '<root密码>'
   docker exec <minio容器名> mc mb --ignore-existing local/agentmate
   docker exec <minio容器名> mc anonymous set private local/agentmate
   ```

2. **建专用 MinIO 用户与策略，只授权桶 `agentmate`**。
   把下面的策略 JSON 存成宿主机文件（如 `/root/agentmate-policy.json`），
   对象级动作授权 `<桶>/*`，桶级动作（列举、位置、分段上传清单）授权
   `<桶>` 本身——后端上传（含分段）、读取、删除、探活所需动作全在这一份里：

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {
         "Effect": "Allow",
         "Action": [
           "s3:GetObject",
           "s3:PutObject",
           "s3:DeleteObject",
           "s3:AbortMultipartUpload",
           "s3:ListMultipartUploadParts"
         ],
         "Resource": ["arn:aws:s3:::agentmate/*"]
       },
       {
         "Effect": "Allow",
         "Action": [
           "s3:ListBucket",
           "s3:GetBucketLocation",
           "s3:ListBucketMultipartUploads"
         ],
         "Resource": ["arn:aws:s3:::agentmate"]
       }
     ]
   }
   ```

   （密钥一律用占位符，执行前替换；不要把真实值写进文档、提交记录或
   本文件。）拷进容器、建策略、绑定用户：

   ```bash
   docker cp /root/agentmate-policy.json <minio容器名>:/tmp/agentmate-policy.json
   docker exec <minio容器名> mc admin policy create local agentmate /tmp/agentmate-policy.json
   docker exec <minio容器名> mc admin policy attach local agentmate --user agentmate
   # 老版 mc 没有 attach 子命令时用：
   #   docker exec <minio容器名> mc admin policy set local agentmate user=agentmate
   ```

   建好后把 `AGENTMATE_OSS_ACCESS_KEY=agentmate` 与该用户的密码填进 env
   （见第 3 步）。桶不存在时后端启动会明确报错
   「桶 <名> 不存在，且当前密钥无权创建，请先用管理员建桶」——专用用户
   没有建桶权限是预期行为，桶由本步提前建好。

3. **env 怎么填**（`/etc/agentmate/agentmate.env` 的 oss 节）：

   ```bash
   AGENTMATE_OSS_ENDPOINT=127.0.0.1:9000          # 后端内网直连（上传/删除走它）
   AGENTMATE_OSS_ACCESS_KEY=agentmate             # 第 2 步建的专用用户
   AGENTMATE_OSS_SECRET_KEY='<专用用户密码>'
   AGENTMATE_OSS_BUCKET=agentmate
   AGENTMATE_OSS_EXTERNAL_ENDPOINT=https://oss.agent-mate.top  # 预签名按它签发
   AGENTMATE_OSS_USE_SSL=false                    # endpoint 是本机回环，不走 TLS
   ```

   后端自己也会下载这个地址（图片附件先取回再发给模型），所以服务器必须
   能解析并访问 `oss.agent-mate.top`——公网 DNS 正常即可；若 nginx 未就绪
   就要联调，先在 `/etc/hosts` 加一行 `127.0.0.1 oss.agent-mate.top` 兜底。

4. **`oss.agent-mate.top` 那份 nginx 的要求**（配置在**本仓库**
   `deploy/nginx/ai.agent-mate.top.conf` 的 oss 站点块，已按下述要求写好，
   无需改动）：

   - 443 反代 `127.0.0.1:9000`，且 `proxy_set_header Host $host`——签名
     覆盖 Host，必须原样透传，不能改写；
   - 只读即可：`limit_except GET HEAD { deny all; }`（浏览器只做 GET，
     上传与删除走后端 API 内网直连 MinIO，不经过该域）。

   该站点块同时内置了加固项，不用再另配：对象一年强缓存
   （`Cache-Control: public, max-age=31536000, immutable`）、
   `X-Content-Type-Options: nosniff`，以及沙箱头——对象被当文档打开时
   （如用户上传的 HTML/SVG）也在不透明源里禁脚本：

   ```nginx
   # 已写在 oss 站点块的 location / 内，此处仅说明其作用
   add_header Content-Security-Policy "sandbox; default-src 'none'" always;
   ```

5. **跨域**：**不需要**。网站前端（`web/client`）只在 `<img>`/`<audio>` 的
   src 属性里引用预签名地址，不做 fetch/XHR，浏览器加载 `<img>`/`<audio>`
   不受 CORS 约束；安卓端是原生 HTTP 客户端，本就没有跨域概念。桶上无需
   配 CORS 规则，网站侧只需 CSP 放行（`ai.agent-mate.top.conf` 的
   `img-src`/`media-src` 已含 `https://oss.agent-mate.top`）。若日后前端
   改成 fetch/XHR 拉对象内容，再给桶配跨域规则（宿主机存 XML 后执行）：

   ```bash
   # /root/agentmate-cors.json 内容：
   # <?xml version="1.0" encoding="UTF-8"?>
   # <CORSConfiguration>
   #   <CORSRule>
   #     <AllowedOrigin>https://ai.agent-mate.top</AllowedOrigin>
   #     <AllowedMethod>GET</AllowedMethod>
   #     <AllowedHeader>*</AllowedHeader>
   #   </CORSRule>
   # </CORSConfiguration>
   docker cp /root/agentmate-cors.json <minio容器名>:/tmp/agentmate-cors.json
   docker exec <minio容器名> mc cors set local/agentmate /tmp/agentmate-cors.json
   # 注意：`mc cors` 与桶级 CORS 支持需要较新的 mc 与 MinIO 版本；没有时
   # 走 MinIO 控制台或 awscli s3api put-bucket-cors 配置
   ```

6. **验证**：预签名地址是按 **GET** 签名的（响应头覆盖参数也在签名里），
   `HEAD`/`curl -sI` 会因签名方法不匹配返回 403——验证一律用 GET：

   ```bash
   # 先从后端换一个预签名地址（管理员或普通用户令牌均可，换本人文件）
   URL=$(curl -s -H "Authorization: Bearer <令牌>" \
     "https://ai.agent-mate.top/api/v1/files/<文件ID>/url" | jq -r .url)
   curl -s -o /dev/null -w '%{http_code}\n' "$URL"      # 期待 200
   # 响应头带一年强缓存（独立域名上的 nginx 配置）
   curl -s -D - -o /dev/null "$URL" | grep -i cache-control
   ```

   备选回退方案（同域名路径代理）：恢复 `ai.agent-mate.top.conf` 里注释掉的
   `location /agentmate/` 块，并把
   `AGENTMATE_OSS_EXTERNAL_ENDPOINT` 改回 `https://ai.agent-mate.top`，同时
   把三个 CSP 里的 `https://oss.agent-mate.top` 撤掉（同域路径已被
   `'self'` 覆盖）。三处必须同步改，否则签名不匹配或 CSP 拦截。

### 5.4 安全头与 CSP 取舍

已启用：HSTS（一年，无 includeSubDomains，不波及其他子域）、
`X-Content-Type-Options: nosniff`、`Referrer-Policy: strict-origin-when-cross-origin`、
`X-Frame-Options: DENY`、CSP、`server_tokens off`。

CSP 当前值是不破坏功能的最严可行版：

```text
default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline';
img-src 'self' data: blob: https://oss.agent-mate.top;
media-src 'self' https://oss.agent-mate.top; font-src 'self' data:; connect-src 'self';
worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self';
frame-ancestors 'none'
```

- `style-src 'unsafe-inline'`：Vue 行内 style、KaTeX 与 Mermaid 运行时生成
  内联样式，无法 nonce 化，去掉会直接毁掉排版与公式/图表渲染。
- `script-src 'unsafe-inline'`：index.html 有一段主题防闪内联脚本（先于应用
  执行防首屏闪白）。**报告模式**：把该脚本移入独立文件或按构建产物算
  sha256 哈希钉进 CSP（`script-src 'self' 'sha256-...'`），每次构建回填哈希，
  可去掉 unsafe-inline；需要构建流水线配合，暂不做。
- KaTeX 字体是自托管构建产物（`font-src 'self' data:` 即可），无第三方 CDN；
  预签名对象在独立域 `oss.agent-mate.top`（见 5.3），前端只在 `<img>`/
  `<audio>` 的 src 里引用、不做 fetch/XHR，所以 `img-src`/`media-src` 放行
  该域即可，`connect-src` 仍保持 `'self'`。
- 更收紧项（如需）：`upgrade-insecure-requests`、把 `data:` 从 img-src 拿掉
  （先确认无内联 base64 图）。

### 5.5 账号创建流程（注册接口已移除）

- **首个管理员**：env 的 `AGENTMATE_BOOTSTRAP_ADMIN_EMAIL/PASSWORD` 填好，
  接口服务首次启动自动创建（引导幂等，`must_change_password=false`）。
  该密码只用于首次创建；建议上线后立即在网站里改密
  （`PUT /users/me/password`），env 里的值随之作废。
- **给用户建账号**：管理员登录网站 →「用户管理」页 → 创建账号：填邮箱
  （可选昵称与角色），系统生成 16 位随机初始密码**只在创建成功的那次
  弹窗里显示一次**，请当场交给用户；新账号首次登录必须先改密码。
  忘记密码走「重置密码」，同样生成只显示一次的新初始密码。
- 注册接口与邀请码体系已整体移除，账号一律由管理员创建。

### 5.6 出站请求不支持经环境变量代理（HTTP_PROXY 不生效）

所有由用户配置目标地址的出站请求——模型渠道、知识库 URL 导入、内置工具
（联网搜索等）、MCP、自动化 webhook——都**不走** `HTTP_PROXY / HTTPS_PROXY /
NO_PROXY` 环境变量，设了也不生效。原因：出站防护（防 SSRF）在真正拨号那一刻
校验解析出的全部目标 IP 必须是公网地址，经代理时拨号层只能看到代理地址而
看不到真实目标，逐 IP 校验会被整体绕过，所以这类客户端一律直连、代理固定
为空。

需要出网代理才能访问境外模型服务的网络，请在网关层做**透明代理**
（iptables/nftables REDIRECT、策略路由等），让应用仍然直连「目标域名」、
由网络层转发；不要指望应用读环境变量。数据库、Redis 等基础设施连接属于
内网可信流量，同样不经环境代理（libpq 等客户端各有自己的代理语义，本部署
全在本机内网，与外部出网代理无关）。

### 5.7 首次切换域名要做的事（2026-11-30 起产品域名为 agent-mate.top）

产品访问地址已从 `ai.poachedegg.cn` 切换到 `ai.agent-mate.top`（对象存储
对外域名相应为 `oss.agent-mate.top`，产品介绍静态页为 `www.agent-mate.top`，
裸域 `agent-mate.top` 跳 `www`）。首次按新域名部署或迁移旧部署时，按顺序做：

1. **DNS**：四条记录都指向服务器——`ai`、`www`、`oss`、裸域
   `agent-mate.top`（A 记录或 CNAME 按服务器接入方式定）。没解析完
   certbot 签发会失败。
2. **证书**：三个主机名要证书（裸域并入 www 那张的 SAN），用 certbot 的
   **webroot** 方式按第五节的三条命令签发：
   `sudo certbot certonly --webroot -w /var/www/html -d ai.agent-mate.top`、
   `-d oss.agent-mate.top`、
   `-d agent-mate.top -d www.agent-mate.top`（也可用同等手段签发，证书
   路径与 conf 里的 `/etc/letsencrypt/live/<域名>/` 对上即可）。
3. **配置**：`/etc/agentmate/agentmate.env` 里 `AGENTMATE_SERVER_BASE_URL`
   填 `https://ai.agent-mate.top`，`AGENTMATE_OSS_EXTERNAL_ENDPOINT` 填
   `https://oss.agent-mate.top`；同源部署下跨域来源
   （`AGENTMATE_CORS_ALLOWED_ORIGINS_JSON`）留空 `[]` 即可（网页与接口
   同域名，不需要跨域）。
4. **可信代理**：nginx 在本机回环，`AGENTMATE_SERVER_TRUSTED_PROXIES_JSON`
   保持 `["127.0.0.1/32"]`；若前面加了 CDN/负载均衡，补其回源网段。
5. **客户端**：网页静态产物与安卓端的接口地址都要用新域名（安卓端
   `mobile/android` 的 `API_BASE_URL` 由该仓库自行同步）；发版后已登录
   用户需重新登录一次。
6. **旧域名**：保留一段时间做 301 跳转还是直接下线，由运维决定；若保留，
   另写一个只做跳转的 server 块即可，不要把旧域名塞进本文件的
   `server_name`（证书与 CSP 都按新域名签发与放行）。

## 六、上线前清单

- 防火墙只放行 22（SSH）、80 与 443（ufw 见 0.7.1，云厂商有安全组的同样只放这三个）；
  18090/18091/中间件端口一律不对公网开放。
  从**外网机器**逐个探测确认应不通（telnet 不通或超时才对；通了就回去
  补防火墙）：
  ```bash
  for p in 18090 18091 5432 6379 5673 15673 9000 9001; do
    timeout 3 bash -c "echo > /dev/tcp/<服务器公网IP>/$p" 2>/dev/null \
      && echo "$p: 通（必须修！）" || echo "$p: 不通（正确）"
  done
  ```
- `/etc/agentmate/agentmate.env` 权限 600、属主 root、不进版本库；
  两个 systemd 单元的 `EnvironmentFile` 都指向它。
- `--check-config` 两个二进制都通过（退出码 0，打印配置来源摘要）。
- `curl http://127.0.0.1:18090/healthz` 四项依赖全 healthy。
- 首次启动 journalctl 里能看到迁移与引导（bootstrap）日志。
- 备份：数据库和 MinIO 桶的备份脚本已装好——全新服务器直接用仓库的
  `deploy/backup.sh`：`sudo install -m 700 deploy/backup.sh /opt/apps/backup.sh`，
  再放 `/etc/cron.d/agentmate-backup`（每天 3:30，见零节 0.8）；
  `/etc/agentmate/agentmate.env` 也纳入备份（它是全部密钥的唯一存放处，
  backup.sh 已自动带上）。
- 若放了兜底文件 `server/config/config.yaml`：权限 600、属主 agentmate、不进版本库。
- **SSE 联调**：浏览器里发起一次对话，回答逐段出现（不是卡到最后一次性
  出现）；`curl -N -H "Accept: text/event-stream" -H "Authorization: Bearer <令牌>"   https://ai.agent-mate.top/api/v1/events` 能立刻收到事件行。
- **对象存储联调**：上传一张头像并在页面里能看到；预签名地址用 **GET**
  验证（地址按 GET 签名，HEAD/`curl -sI` 会 403，见 5.3 第 6 步）：
  `curl -s -o /dev/null -w '%{http_code}' "<预签名URL>"` 返回 200，
  `curl -s -D - -o /dev/null "<预签名URL>" | grep -i cache-control` 带
  一年强缓存（独立域 `oss.agent-mate.top`）。
- **客户端 IP**：日志里的请求 IP 是真实访客地址而不是 nginx 回环；伪造
  `X-Forwarded-For` 不影响日志与限流。验证（在你自己的机器上执行，然后
  看服务器访问日志与接口日志里的 IP）：
  ```bash
  curl -s -o /dev/null -H 'X-Forwarded-For: 1.2.3.4' https://ai.agent-mate.top/api/v1/users/me
  # 日志里应记你的真实出口 IP，而不是 1.2.3.4
  ```

## 七、更新

用 `deploy/update.sh`：传「更新包路径 + md5 校验和」两个参数（md5 必填，是包
内容完整性的唯一关口），按八步自动完成：

1. 数据备份（`/opt/apps/backup.sh`，失败即中止——数据安全优先）。
2. 备旧：把 `server/`、`web/client/dist`、`deploy/` 复制到
   `/root/rollback-<时间戳>/`。
3. 校验包结构并解压到**暂存目录**：拒绝绝对路径与 `..` 路径段（路径穿越）；
   条目类型走白名单——只接受普通文件与目录，符号链接、硬链接、管道、设备
   节点一律拒绝。
4. 环境变量文件兜底：`/etc/agentmate/agentmate.env` 缺失时用包内模板生成
   （权限 600、属主 root）；已存在则不动，绝不覆盖真实密钥。
5. 配置检查：在暂存目录用**新二进制**跑 `--check-config`（环境变量按 systemd
   `EnvironmentFile` 同语义逐行解析注入，不 source）；不通过立即中止，此刻
   安装目录一个字节未动，旧版本仍在运行、生产零影响。
6. 停服（`systemctl stop` 两个单元）→ 在安装目录内拼装完整新目录树
   （`.update-newroot-<时间戳>`，同文件系统；保留生产的
   `server/config/config.yaml`；`web/` 整目录替换，旧的带哈希静态资源随之
   清理）→ `mv` 目录级原子切换 + chmod + restorecon。先停服再覆盖：服务
   运行时直接覆盖程序文件会报 Text file busy（旧版叠加式覆盖必死的问题
   已修）。切换中途失败自动回滚到更新前状态。
7. `systemctl restart agentmate agentmate-worker`。
8. 验证：`/healthz` 重试 5 次（间隔 5 秒）仍不通则自动回滚——停服 → 从备旧
   目录恢复 `server/`、`web/client/dist`、`deploy/` → 逐文件哈希比对 →
   再重启；迁移日志与 Worker healthz 仅复核提醒，不作为回滚依据。注意
   数据库迁移不随回滚。

详见脚本头注释；支持 `DRY_RUN=1` 干跑。

```bash
sudo ./update.sh /root/agentmate-yyyymmdd.tar.gz <md5>   # md5 必填
sudo ./update.sh --check-only                            # 只对已安装二进制做配置检查
# 本机干跑（md5 同样必填，现算即可）：
DRY_RUN=1 APP_ROOT=/tmp/agentmate-test ROLLBACK_ROOT=/tmp \
  ./update.sh /tmp/fake-pkg.tar.gz "$(md5sum /tmp/fake-pkg.tar.gz | awk '{print $1}')"
```

回滚目录里是 `server/` **整目录**的副本：若生产放了
`server/config/config.yaml` 兜底文件（含密钥），`cp -a` 会原样保留其权限
（600）与属主，且整个目录位于仅 root 可进入的 `/root` 下，密钥不外泄；
确认更新稳定后及时清理旧回滚目录（`rm -rf /root/rollback-<时间戳>/`）。

## 八、升级说明：移除全局渠道（迁移 000068，2026-11-30）

本次发布包含迁移 000068（随接口服务带 `--migrate` 启动时自动执行），把
「全局渠道 / 全局兜底」功能从数据里移除。存量库升级前须知：

- **全局渠道行不删行、不删密钥**：所有 `providers.user_id IS NULL` 的行
  一律归还给「最早创建的启用中管理员」，变成该管理员的私有渠道；与该
  管理员已有渠道撞名的追加「（全局 ＋ 8 位短 ID）」后缀改名（改名前先按
  字符截到 50，保证不超渠道名称 64 字符上限）。
- **此前靠全局兜底跑调用的普通用户**：升级后没有任何自配渠道时，对话会
  直接得到「还没有可用的对话渠道，请先到「服务渠道」完成配置」的提示
  （错误码 11502），需要自己配置渠道（或由管理员协助）后才能继续。
- **曾把智能体的模型或知识库的向量渠道显式绑定到全局渠道的用户**：这些
  绑定存的是渠道 ID，迁移后指向的是该全局渠道新归属的管理员的私有渠道，
  本人解析不到——对话报上面的 11502，文档摄取报「知识库绑定的向量渠道
  已不可用，请到知识库设置更换向量渠道后重新处理该文档」。光配好自己的
  渠道还不够：必须回到对应智能体改选模型、到知识库设置更换向量渠道，
  否则绑定仍挂在别人的渠道上。
- **库里会多出两张簿记表** `mig_000068_reclaimed_providers`（被归还的
  渠道与改名前原名）与 `mig_000068_removed_settings`（被删除的两个渠道
  开关设置行原值），供精确回滚用；`down` 迁移还原后会删除这两张表。
  注意 `down` 会覆盖迁移后管理员对被归还渠道的改名与默认标记。
- 极端情况（库里没有任何启用中的管理员）下全局渠道行保持
  `user_id IS NULL`：行保留、应用层不再读取，升级后可人工确认处置。

## 九、升级说明：网页端刷新令牌改由 HttpOnly Cookie 管理（2026-11-30）

本次发布起网页端的刷新令牌改由服务端经 HttpOnly Cookie（`am_refresh`，
`Path=/api/v1/auth`）下发与轮换，不再出现在响应体里；前端不读写刷新令牌。
无兼容窗口，`server/` 与 `web/client/dist` 必须随同一更新包同时发布（更新
脚本本就整体切换这两处）；已登录的网页用户在发版后需重新登录一次。
网关 `location /api/` 不改写路径，Cookie 的 Path 与浏览器看到的路径一致，
nginx 路由本身无需配合改动。

升级前运维前提（发版自查，缺一条都会导致登录被拒或会话异常）：

- **网关须原样转发 `Host` 与 `X-Forwarded-Proto`，并配好
  `server.trusted_proxies`**：刷新 Cookie 的同源校验按「Host 推算 / 
  `server.base_url` 白名单」判定来源，`trusted_proxies` 不含网关地址时
  服务端不信任转发头，https 请求会被按 http 推算而拒绝（11115）。
- **站点若有多个访问域名，须全部列入 `cors.allowed_origins`**：不在白名单
  也不与 Host/base_url 同源的登录请求一律 403/11115「来源不被允许」。
- **非默认端口部署时注意 nginx 的 `$host` 不带端口**：浏览器 Origin 含
  端口而网关转发的 Host 没有，同源推算对不上——这类部署必须把完整来源
  （含端口）列入 `cors.allowed_origins`，或依赖 `server.base_url` 兜住。
