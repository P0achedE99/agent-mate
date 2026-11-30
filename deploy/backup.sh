#!/usr/bin/env bash
# ============================================================
# AgentMate 生产数据备份（PostgreSQL 全库 + MinIO 数据 + 全部配置文件）
#
# 用途:
#   把数据库逻辑转储（pg_dump 定制格式）、MinIO 数据目录打包、应用环境变量
#   文件、中间件口令文件与 compose 编排一并收进
#   /opt/backups/agentmate/agentmate-<时间戳>/，保留 KEEP_DAYS 天，到期自动
#   清理旧备份。deploy/update.sh 的升级流程第一步调用它（失败即中止升级，
#   数据安全优先）。
#
# 安装（全新服务器，README-production.md 第零节 0.8；共用已有中间件的
# 部署按第一节把容器名与路径覆盖成实际值）:
#   sudo install -d -m 755 /opt/apps
#   sudo install -m 700 deploy/backup.sh /opt/apps/backup.sh
#   sudo tee /etc/cron.d/agentmate-backup >/dev/null <<'CRON'
#   30 3 * * * root /opt/apps/backup.sh >> /var/log/agentmate-backup.log 2>&1
#   CRON
#
# 恢复（先停两个应用单元: systemctl stop agentmate agentmate-worker）:
#   # 数据库: pg_dump -Fc 是定制格式，用 pg_restore 恢复；
#   #   --clean 先删后建对象，--if-exists 容忍目标库里尚不存在对象:
#   docker cp <备份目录>/db.dump agentmate-middleware-postgres-1:/tmp/agentmate.dump
#   docker exec agentmate-middleware-postgres-1 \
#     pg_restore -U agentmate -d agentmate --clean --if-exists /tmp/agentmate.dump
#   docker exec agentmate-middleware-postgres-1 rm -f /tmp/agentmate.dump
#   # MinIO: 先停容器，再把 tar 解回同名数据卷（agentmate-middleware_minio_data），
#   #   解完再起容器；-C /data 对应卷挂载点 /bitnami/minio/data:
#   docker compose -f /opt/agentmate-middleware/compose.yaml stop minio
#   docker run --rm -v agentmate-middleware_minio_data:/data \
#     -v <备份目录>:/backup:ro agentmate/minio:local \
#     tar -xzf /backup/minio.tar.gz -C /data
#   docker compose -f /opt/agentmate-middleware/compose.yaml start minio
#   # 配置文件按需拷回原位（agentmate.env / .env / compose.yaml）
#
# 可调参数（环境变量覆盖，共用已有中间件的部署改这里）:
#   PG_CONTAINER   PostgreSQL 容器名（默认 agentmate-middleware-postgres-1）
#   MINIO_CONTAINER MinIO 容器名（默认 agentmate-middleware-minio-1）
#   DEST_ROOT      备份根目录（默认 /opt/backups/agentmate）
#   KEEP_DAYS      保留天数（默认 14）
#   ENV_APP / ENV_MW / COMPOSE_FILE  两份配置与编排文件的路径
# ============================================================
set -euo pipefail
DEST_ROOT="${DEST_ROOT:-/opt/backups/agentmate}"
KEEP_DAYS="${KEEP_DAYS:-14}"
PG="${PG_CONTAINER:-agentmate-middleware-postgres-1}"
MINIO="${MINIO_CONTAINER:-agentmate-middleware-minio-1}"
ENV_APP="${ENV_APP:-/etc/agentmate/agentmate.env}"
ENV_MW="${ENV_MW:-/opt/agentmate-middleware/.env}"
COMPOSE_FILE="${COMPOSE_FILE:-/opt/agentmate-middleware/compose.yaml}"

DEST="$DEST_ROOT/agentmate-$(date +%Y%m%d-%H%M%S)"
mkdir -p "$DEST" && chmod 700 "$DEST_ROOT" "$DEST"

# 数据库：容器内转储 → 拷出 → 清理临时文件；转储为空视为失败（宁可中止，
# 也不留一份「看起来成功」的空备份）
docker exec "$PG" pg_dump -U agentmate -d agentmate -Fc -f /tmp/agentmate.dump
docker cp "$PG:/tmp/agentmate.dump" "$DEST/db.dump" >/dev/null
docker exec "$PG" rm -f /tmp/agentmate.dump
[ -s "$DEST/db.dump" ] || { echo "数据库转储为空" >&2; exit 1; }

# 对象存储：Bitnami 布局数据在 /bitnami/minio/data，容器内直接 tar 流出
docker exec "$MINIO" tar -czf - -C /bitnami/minio/data . > "$DEST/minio.tar.gz"
[ -s "$DEST/minio.tar.gz" ] || { echo "对象存储备份为空" >&2; exit 1; }

# 配置文件（密钥的唯一存放处，必须随备份走；缺失只警告不中止——
# 数据备份本身仍然有效，update.sh 依赖的是本脚本退出码）
for f in "$ENV_APP" "$ENV_MW" "$COMPOSE_FILE"; do
  if [ -f "$f" ]; then
    cp "$f" "$DEST/"
  else
    echo "警告: 配置文件不存在，未纳入本次备份: $f" >&2
  fi
done
chmod 600 "$DEST"/*

# 保留 KEEP_DAYS 天内的备份目录，其余整目录删除（备份目录名以日期开头）
find "$DEST_ROOT" -maxdepth 1 -type d -name 'agentmate-20*' -mtime +$KEEP_DAYS -exec rm -rf {} +

echo "备份完成：$DEST（$(du -sh "$DEST" | cut -f1)）"
