#!/usr/bin/env bash
# ============================================================
# AgentMate 上线包打包脚本（在开发机仓库根目录或任意位置执行均可）
#
# 用法:
#   bash deploy/pack-release.sh                    # 产物落在仓库根目录
#   OUT_DIR=/c/Users/me/packs bash deploy/pack-release.sh
#
# 产物:
#   agentmate-server-<git短哈希>.tar.gz   上线包
#   agentmate-server-<git短哈希>.tar.gz.md5   md5 校验和（update.sh 必填参数）
#
# 路径注意（Git Bash / Windows）: OUT_DIR 含盘符的路径必须写成 /c/... 形式，
# 不能写 C:/... ——GNU tar 把 C: 当成远程主机名，报「C: is not a remote host」。
# Linux 上不受影响。mktemp 的临时目录不受此影响。
#
# 包内结构（顶层三个目录；deploy/update.sh 按同一套规则校验）:
#   server/agentmate-server        Linux amd64 接口服务二进制
#   server/agentmate-worker        Linux amd64 Worker 二进制
#   web/client/dist/               网页静态产物
#   deploy/                        部署文件（下列清单，缺一即报错）:
#     agentmate.env.example  update.sh  backup.sh  pack-release.sh
#     README-production.md  middleware.compose.yml  middleware.env.example
#     systemd/agentmate.service  systemd/agentmate-worker.service
#     nginx/ai.agent-mate.top.conf
#
# 步骤: [1]交叉编译（CGO_ENABLED=0 GOOS=linux GOARCH=amd64，-trimpath
#       -ldflags "-s -w"）→ [2]pnpm build 网页 → [3]收集 deploy/ 部署文件
#       → [4]tar 打包 → [5]结构校验（只允许普通文件与目录、无绝对路径与
#       .. 段，与 update.sh 的包检查同口径）并输出 md5。
# 依赖: go、pnpm、git、GNU tar、md5sum。
# ============================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

OUT_DIR="${OUT_DIR:-$REPO_ROOT}"
SHORT_HASH="$(git rev-parse --short HEAD)"
OUT_TAR="$OUT_DIR/agentmate-server-$SHORT_HASH.tar.gz"
OUT_MD5="$OUT_TAR.md5"

for tool in go pnpm git tar md5sum; do
  command -v "$tool" >/dev/null 2>&1 || { echo "错误: 缺依赖 $tool" >&2; exit 1; }
done

if [ -n "$(git status --porcelain)" ]; then
  echo "提示: 工作树有未提交改动，按当前磁盘内容打包（短哈希 $SHORT_HASH 指向最近一次提交）" >&2
fi

STAGE="$(mktemp -d)"
LIST="$(mktemp)"
VERBOSE="$(mktemp)"
trap 'rm -rf "$STAGE" "$LIST" "$VERBOSE"' EXIT

echo "[1/5] 交叉编译 Linux amd64 二进制…"
mkdir -p "$STAGE/server"
(
  cd server \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" \
      -o "$STAGE/server/agentmate-server" ./cmd/server \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" \
      -o "$STAGE/server/agentmate-worker" ./cmd/worker
)

echo "[2/5] 构建网页（pnpm build）…"
(
  cd web/client && pnpm build
)
mkdir -p "$STAGE/web/client"
cp -a web/client/dist "$STAGE/web/client/dist"

echo "[3/5] 收集 deploy/ 部署文件…"
mkdir -p "$STAGE/deploy/systemd" "$STAGE/deploy/nginx"
for f in agentmate.env.example update.sh backup.sh pack-release.sh \
  README-production.md middleware.compose.yml middleware.env.example; do
  cp -a "deploy/$f" "$STAGE/deploy/$f"
done
cp -a deploy/systemd/agentmate.service deploy/systemd/agentmate-worker.service "$STAGE/deploy/systemd/"
cp -a deploy/nginx/ai.agent-mate.top.conf "$STAGE/deploy/nginx/"

echo "[4/5] 打包…"
mkdir -p "$OUT_DIR"
# 相对成员名打包（-C 到暂存目录），包内不含前导 /；tar 会为目录写独立条目
tar -czf "$OUT_TAR" -C "$STAGE" server web deploy

echo "[5/5] 校验包结构…"
# 与 update.sh 步骤 3 同口径：清单加 --absolute-names 让绝对路径条目原形毕露，
# verbose 清单逐行核对条目类型白名单（普通文件 - 与目录 d）
tar --absolute-names -tzf "$OUT_TAR" > "$LIST"
tar --absolute-names -tvzf "$OUT_TAR" > "$VERBOSE"
if grep -q '^/' "$LIST"; then
  echo "错误: 包内含绝对路径条目: $(grep -m1 '^/' "$LIST")" >&2
  exit 1
fi
if grep -qE '(^|/)\.\.(/|$)' "$LIST"; then
  echo "错误: 包内含 .. 路径段: $(grep -E -m1 '(^|/)\.\.(/|$)' "$LIST")" >&2
  exit 1
fi
if grep -qvE '^[-d]' "$VERBOSE"; then
  echo "错误: 包内含白名单外条目（只允许普通文件与目录）: $(grep -vE '^[-d]' "$VERBOSE" | head -n 1)" >&2
  exit 1
fi
for required in \
  '^server/$' '^web/$' '^server/agentmate-server$' '^server/agentmate-worker$' \
  '^web/client/dist/$' '^deploy/$' '^deploy/agentmate\.env\.example$' \
  '^deploy/update\.sh$' '^deploy/backup\.sh$' '^deploy/pack-release\.sh$' \
  '^deploy/README-production\.md$' \
  '^deploy/middleware\.compose\.yml$' '^deploy/middleware\.env\.example$' \
  '^deploy/systemd/agentmate\.service$' '^deploy/systemd/agentmate-worker\.service$' \
  '^deploy/nginx/ai\.agent-mate\.top\.conf$'; do
  grep -qE "$required" "$LIST" || { echo "错误: 包结构缺 $required" >&2; exit 1; }
done

md5sum "$OUT_TAR" | awk '{print $1}' > "$OUT_MD5"
echo "----------------------------------------------"
echo "上线包:   $OUT_TAR"
echo "大小:     $(du -h "$OUT_TAR" | cut -f1)"
echo "条目数:   $(wc -l < "$LIST" | tr -d ' ')"
echo "md5:      $(cat "$OUT_MD5")"
echo "结构校验: 通过（仅普通文件与目录；无绝对路径与 .. 段）"
echo "md5 已写入: $OUT_MD5"
