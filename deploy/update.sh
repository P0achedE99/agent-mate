#!/usr/bin/env bash
# ============================================================
# AgentMate 服务器端一键更新脚本（照 Nucleus 同名脚本改）
#
# 用法：
#   ./update.sh /root/agentmate-xxx.tar.gz <md5>   # 常规更新（md5 校验和必填）
#   ./update.sh --check-only                       # 只对已安装的二进制做配置检查
#
#   包结构要求（与构建机打包一致，顶层必须含 server/、web/ 与环境变量文件模板）：
#     server/agentmate-server          # Go 接口服务二进制
#     server/agentmate-worker          # Go Worker 二进制
#     web/client/dist/                 # Vue 前端静态产物
#     deploy/agentmate.env.example     # 环境变量文件模板（假值，不含任何真实密钥）
#
# 自动化 README-production.md 的升级手册：
#   [1/8] 数据备份（/opt/apps/backup.sh，失败即中止——数据安全优先）
#   [2/8] 备旧（server/、web/client/dist、deploy/）到 /root/rollback-<时间戳>/（防覆盖）
#   [3/8] 校验包结构（路径穿越检查 + 条目白名单：仅普通文件与目录）并解压到暂存目录
#   [4/8] 环境变量文件兜底：/etc/agentmate/agentmate.env 缺失时用暂存的模板生成
#         （权限 600、属主 root；已存在则不动，绝不覆盖真实密钥）
#   [5/8] 配置检查（在暂存目录用新二进制跑 --check-config，环境变量按 systemd
#         EnvironmentFile 同语义加载；失败即中止——此刻安装目录未被动过，
#         旧版本仍在运行，生产零影响）
#   [6/8] 停服 → 在安装目录旁拼装完整新目录树（保留生产的 server/config/config.yaml，
#         web/ 整目录替换、旧的带哈希静态资源随之清理）→ 同文件系统 mv 目录级
#         原子切换 + chmod + restorecon；切换中途失败自动回滚
#         （先停服再覆盖：直接覆盖运行中的二进制会报 Text file busy）
#   [7/8] systemctl restart agentmate agentmate-worker
#   [8/8] 验证：healthz 重试 5 次，不通过自动回滚；迁移日志与 Worker healthz 复核
#
# 失败处理：
#   - --check-config 未通过 → 立即中止，安装目录保持原样（这是把检查提前到
#     覆盖之前的原因：先前的顺序是「先覆盖后检查」，检查失败时新二进制已经
#     落盘，一旦重启或进程崩溃就会跑起未经检查的版本，回滚保护形同虚设）
#   - 目录切换中途失败 → 自动回滚（停服 → 从步骤 2 的备份恢复 server/、
#     web/client/dist、deploy/ → 哈希比对确认）并以红色输出退出码 1
#   - restart 后 healthz 重试耗尽仍不通 → 自动回滚（停服 → 恢复 → 哈希比对 →
#     再重启）并以红色输出退出码 1
#   - 迁移日志 grep 不到 → 黄色警告，不中止（幂等迁移无变更时无日志属正常）
#
# 可测试性：
#   DRY_RUN=1        跳过 backup.sh / systemctl / curl / restorecon 实调，仅打印
#   APP_ROOT=...     应用根目录（默认 /opt/agentmate）
#   ROLLBACK_ROOT=...回滚目录父目录（默认 /root）
#   ENV_FILE=...     环境变量文件（默认 /etc/agentmate/agentmate.env）
#   ENV_TEMPLATE=... 环境变量文件模板（默认 $APP_ROOT/deploy/agentmate.env.example）
#   示例（本机干跑；md5 必填，可用 md5sum 现算）：
#     DRY_RUN=1 APP_ROOT=/tmp/agentmate-test ROLLBACK_ROOT=/tmp \
#       ./update.sh /tmp/fake-pkg.tar.gz "$(md5sum /tmp/fake-pkg.tar.gz | awk '{print $1}')"
# ============================================================
set -euo pipefail

# ── 可调参数（环境变量覆盖）────────────────────────────────
APP_ROOT="${APP_ROOT:-/opt/agentmate}"
APP_ROOT="${APP_ROOT%/}"   # 去尾部斜杠：/proc/<pid>/exe 的指向比对要求精确路径
ROLLBACK_ROOT="${ROLLBACK_ROOT:-/root}"
BACKUP_SCRIPT="${BACKUP_SCRIPT:-/opt/apps/backup.sh}"
ENV_FILE="${ENV_FILE:-/etc/agentmate/agentmate.env}"
ENV_TEMPLATE="${ENV_TEMPLATE:-$APP_ROOT/deploy/agentmate.env.example}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:18090/healthz}"
WORKER_HEALTH_URL="${WORKER_HEALTH_URL:-http://127.0.0.1:18091/healthz}"
HEALTH_RETRIES="${HEALTH_RETRIES:-5}"
HEALTH_INTERVAL="${HEALTH_INTERVAL:-5}"
DRY_RUN="${DRY_RUN:-0}"

# ── 输出工具（零 emoji；非 tty 自动去色）────────────────
if [ -t 1 ]; then
  RED=$'\033[31m'; GREEN=$'\033[32m'; YELLOW=$'\033[33m'; OFF=$'\033[0m'
else
  RED=""; GREEN=""; YELLOW=""; OFF=""
fi
info()  { printf '%s\n' "$*"; }
ok()    { printf '%s%s%s\n' "$GREEN" "$*" "$OFF"; }
warn()  { printf '%s%s%s\n' "$YELLOW" "$*" "$OFF"; }
die()   { printf '%s%s%s\n' "$RED" "$*" "$OFF" >&2; exit 1; }

# 实调包装：DRY_RUN 下仅打印
exec_step() {
  if [ "$DRY_RUN" = "1" ]; then
    info "  [DRY_RUN] 跳过实调：$*"
  else
    "$@"
  fi
}

# ── 环境变量加载（与 systemd EnvironmentFile 同语义的严格解析）────────────
# 取舍：不用 `source`/`. ` 以 root 身份加载文件——bash 会展开值里的 $ 与
# 反引号（以 root 执行任意命令的风险）、剔掉值内引号（模板里的 JSON 值
# '["127.0.0.1/32"]' 会被吃成 [127.0.0.1/32]，--check-config 必报「不是合法
# JSON」）；也不用 systemd-run（要求 systemd 总线可用，且会产生瞬态单元，
# 失败时残留需清理）。这里逐行解析成 KEY=VALUE 后经 `env` 注入子进程，
# 语义对齐 systemd EnvironmentFile：跳过空行与 # 注释行、容忍可选的
# export 前缀、剥掉值两侧成对的单/双引号；其余字符原样保留、零展开。
env_load_strict() {
  local file="$1" line key value
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"                      # 容忍 Windows 换行
    # 去首尾空白
    line="${line#"${line%%[![:space:]]*}"}"   # ltrim
    line="${line%"${line##*[![:space:]]}"}"   # rtrim
    case "$line" in
      ''|'#'*)      continue ;;
      export\ *)    line="${line#export }" ;;
      *=*)          ;;
      *)            continue ;;
    esac
    key="${line%%=*}"
    value="${line#*=}"
    # 剥掉成对的单/双引号（对齐 systemd 对 EnvironmentFile 值的引号处理）
    case "$value" in
      \"*\") value="${value#\"}"; value="${value%\"}" ;;
      \'*\') value="${value#\'}"; value="${value%\'}" ;;
    esac
    printf '%s=%s\n' "$key" "$value"
  done < "$file"
}

# run_with_env 以严格解析出的环境变量运行命令（变量不进当前 shell）。
# 用法：run_with_env <工作目录> <命令...>
run_with_env() {
  local dir="$1"; shift
  local -a env_lines=()
  if [ -f "$ENV_FILE" ]; then
    mapfile -t env_lines < <(env_load_strict "$ENV_FILE")
  fi
  ( cd "$dir" && env "${env_lines[@]}" "$@" )
}

# check_config 对目录下的两个二进制各跑一次 --check-config。
# 用法：check_config <二进制所在目录>
check_config() {
  run_with_env "$1" ./agentmate-server --check-config \
    || die "错误: agentmate-server --check-config 未通过，更新中止"
  run_with_env "$1" ./agentmate-worker --check-config \
    || die "错误: agentmate-worker --check-config 未通过，更新中止"
}

# ── 安装与回滚辅助（步骤 6/8 用）──────────────────────────
# running_pids 输出正在运行目标二进制的进程号（按 /proc/<pid>/exe 指向判断）。
# 干跑据此给出提示（干跑跳过 exec_step，不检测就发现不了「服务运行时覆盖」
# 这类问题）；生产实调据此停服并在停服后复查残留进程。
running_pids() {
  local proc pid exe
  for proc in /proc/[0-9]*; do
    pid="${proc##*/}"
    if [ "$pid" = "$$" ]; then continue; fi
    exe="$(readlink "$proc/exe" 2>/dev/null)" || continue
    case "$exe" in
      "$APP_ROOT/server/agentmate-server"|"$APP_ROOT/server/agentmate-worker")
        printf '%s\n' "$pid" ;;
    esac
  done
}

# systemd_unit_exists 判断单元文件是否存在（systemctl 缺失或无 systemd 时为假）。
systemd_unit_exists() {
  command -v systemctl >/dev/null 2>&1 \
    && systemctl list-unit-files "$1" --no-legend --no-pager 2>/dev/null | grep -q .
}

# stop_services / restart_services 只操作真实存在的单元；stop 失败必须中止
# （覆盖运行中的二进制会报 Text file busy，绝不能带病继续切目录）。
stop_services() {
  local unit
  if ! command -v systemctl >/dev/null 2>&1; then
    warn "  警告: 未检测到 systemctl，跳过停止服务（无 systemd 环境）"
    return 0
  fi
  for unit in agentmate.service agentmate-worker.service; do
    if systemd_unit_exists "$unit"; then
      exec_step systemctl stop "$unit" || die "错误: systemctl stop $unit 失败，更新中止"
    else
      warn "  警告: 未找到 systemd 单元 $unit，跳过 stop"
    fi
  done
}

restart_services() {
  local unit
  if ! command -v systemctl >/dev/null 2>&1; then
    warn "  警告: 未检测到 systemctl，跳过重启服务（无 systemd 环境）"
    return 0
  fi
  for unit in agentmate.service agentmate-worker.service; do
    if systemd_unit_exists "$unit"; then
      exec_step systemctl restart "$unit" || die "错误: systemctl restart $unit 失败，请排查 systemctl status $unit"
    else
      warn "  警告: 未找到 systemd 单元 $unit，跳过 restart"
    fi
  done
}

# dir_manifest 输出目录内全部普通文件的「md5  相对路径」清单（按路径排序），
# 供回滚后与备份逐文件比对。注意 xargs -r：空目录时绝不许让 md5sum 去读 stdin。
dir_manifest() {
  ( cd "$1" && find . -type f -print0 | sort -z | xargs -0 -r md5sum )
}

# switch_install：server/、deploy/、web/ 三个目录整目录替换。NEWROOT 与 APP_ROOT
# 同文件系统，mv 是 rename(2)，原子生效；旧的带哈希静态资源随整目录替换清理。
# 用 && 串联——调用方处于 if ! 上下文，函数内 errexit 被抑制，必须显式短路。
switch_install() {
  exec_step rm -rf "$APP_ROOT/server" \
    && exec_step mv "$NEWROOT/server" "$APP_ROOT/server" \
    && exec_step rm -rf "$APP_ROOT/deploy" \
    && exec_step mv "$NEWROOT/deploy" "$APP_ROOT/deploy" \
    && exec_step rm -rf "$APP_ROOT/web" \
    && exec_step mv "$NEWROOT/web" "$APP_ROOT/web"
}

# install_apply：目录切换 + 收尾（.sh 可执行位、SELinux 标签），任一步失败返回
# 非零，由调用方负责回滚。
install_apply() {
  switch_install || return 1
  exec_step find "$APP_ROOT" -type f -name '*.sh' -exec chmod +x {} + || return 1
  if command -v restorecon >/dev/null 2>&1; then
    exec_step restorecon -R "$APP_ROOT" || return 1
  fi
  return 0
}

# verify_rollback_hashes 比对备份目录与恢复后安装目录的内容哈希，不一致即 die。
# 回滚绝不允许「打印一句已恢复就完事」——必须证明恢复结果与更新前逐文件一致。
verify_rollback_hashes() {
  local item bad=0
  for item in server deploy; do
    if [ -d "$ROLLBACK_DIR/$item" ] \
       && [ "$(dir_manifest "$ROLLBACK_DIR/$item")" != "$(dir_manifest "$APP_ROOT/$item")" ]; then
      warn "  哈希比对不一致: $item/"
      bad=1
    fi
  done
  if [ -d "$ROLLBACK_DIR/web/client/dist" ] \
     && [ "$(dir_manifest "$ROLLBACK_DIR/web/client/dist")" != "$(dir_manifest "$APP_ROOT/web/client/dist")" ]; then
    warn "  哈希比对不一致: web/client/dist"
    bad=1
  fi
  [ "$bad" -eq 0 ] || die "错误: 回滚恢复后哈希比对不一致，请人工核对 $ROLLBACK_DIR 与 $APP_ROOT"
}

# rollback_restore：停服 → 从步骤 2 的备份整目录恢复 → 哈希比对。
# 不吞任何错误（旧实现写的是 cp -a ... 2>/dev/null || true，失败也照样打印
# 「已恢复」——回滚是最不能说谎的路径）；每一步失败都直接暴露给调用方。
rollback_restore() {
  local item missing=0
  for item in "$ROLLBACK_DIR/server" "$ROLLBACK_DIR/web/client/dist"; do
    if [ ! -e "$item" ]; then
      warn "  回滚备份缺失: $item"
      missing=1
    fi
  done
  if [ "$missing" -ne 0 ]; then
    die "错误: 回滚备份不完整（见上），无法自动回滚。请人工比对 $ROLLBACK_DIR 与 $APP_ROOT。"
  fi
  stop_services   # 新版本此刻可能正在运行：先停服，恢复同样会撞 Text file busy
  exec_step rm -rf "$APP_ROOT/server" "$APP_ROOT/deploy" "$APP_ROOT/web/client/dist"
  exec_step mkdir -p "$APP_ROOT/server" "$APP_ROOT/web/client/dist"
  exec_step cp -a "$ROLLBACK_DIR/server/." "$APP_ROOT/server/"
  if [ -d "$ROLLBACK_DIR/deploy" ]; then
    exec_step mkdir -p "$APP_ROOT/deploy"
    exec_step cp -a "$ROLLBACK_DIR/deploy/." "$APP_ROOT/deploy/"
  else
    info "  备份中无 deploy/（更新前不存在），保持移除"
  fi
  exec_step cp -a "$ROLLBACK_DIR/web/client/dist/." "$APP_ROOT/web/client/dist/"
  exec_step chmod 755 "$APP_ROOT/server/agentmate-server" "$APP_ROOT/server/agentmate-worker"
  if [ "$DRY_RUN" != "1" ]; then
    verify_rollback_hashes
  fi
  info "  已恢复 server/、web/client/dist、deploy/（与更新前哈希一致）"
}

# ── --check-only 模式：只检查已安装的二进制，不动任何文件 ────────────────
if [ "${1:-}" = "--check-only" ]; then
  [ -x "$APP_ROOT/server/agentmate-server" ] || die "错误: 未找到 $APP_ROOT/server/agentmate-server"
  info "配置检查（已安装二进制；环境变量 $ENV_FILE，systemd EnvironmentFile 同语义加载）"
  check_config "$APP_ROOT/server"
  ok "--check-config 两个二进制均通过"
  exit 0
fi

# ── 参数校验 ───────────────────────────────────────────────
# md5 校验和必填：它是包内容完整性的唯一关口，可选等于没关（包被传输损坏或
# 半路替换时，后面的包结构检查拦不住内容被换）。
if [ $# -ne 2 ]; then
  die "用法: $0 /root/agentmate-xxx.tar.gz <md5>  |  $0 --check-only（更新包的 md5 校验和必填）"
fi
PKG="$1"
EXPECT_MD5="$2"
[ -f "$PKG" ] || die "错误: 更新包不存在: $PKG"
[ -r "$PKG" ] || die "错误: 更新包不可读: $PKG"

ACTUAL_MD5="$(md5sum "$PKG" | awk '{print $1}')"
if [ "$ACTUAL_MD5" != "$EXPECT_MD5" ]; then
  die "错误: md5 校验不一致——期望 $EXPECT_MD5，实际 $ACTUAL_MD5。更新中止。"
fi
info "md5 校验通过: $ACTUAL_MD5"

# 生产实调必须 root（DRY_RUN 允许普通用户本机干跑）
if [ "$DRY_RUN" != "1" ] && [ "$(id -u)" -ne 0 ]; then
  die "错误: 请以 root 运行（systemctl / /opt / /root 写权限）"
fi

[ -d "$APP_ROOT" ] || die "错误: 应用根目录不存在: $APP_ROOT（首次部署请走 README-production.md）"

info "=============================================="
info " AgentMate 一键更新"
info "   更新包: $PKG"
info "   应用根: $APP_ROOT"
info "   模式:   $([ "$DRY_RUN" = "1" ] && echo 'DRY_RUN（干跑，不实际操作系统服务）' || echo '生产实调')"
info "=============================================="

# ── [步骤 1/8] 数据备份 ────────────────────────────────────
info "[步骤 1/8] 数据备份（$BACKUP_SCRIPT）"
if [ "$DRY_RUN" = "1" ]; then
  info "  [DRY_RUN] 跳过实调：$BACKUP_SCRIPT"
elif [ ! -x "$BACKUP_SCRIPT" ]; then
  die "错误: 备份脚本不存在或不可执行: $BACKUP_SCRIPT。数据安全优先，更新中止。"
else
  if ! "$BACKUP_SCRIPT"; then
    die "错误: 数据备份失败。数据安全优先，更新中止（应用未做任何变更）。"
  fi
  ok "  数据备份完成"
fi

# ── [步骤 2/8] 备旧（server/、web/client/dist、deploy/，带时间戳防覆盖）──
# 回滚范围必须含 deploy/（update.sh、env 模板等部署文件也随更新覆盖）；server/
# 整目录备份（含可选的 server/config/config.yaml，cp -a 保留权限与属主），
# 目录切换中途失败或 healthz 不通时用它整体还原。
TS="$(date +%Y%m%d-%H%M%S)"
ROLLBACK_DIR="$ROLLBACK_ROOT/rollback-$TS"
info "[步骤 2/8] 备旧（server/、web/client/dist、deploy/）→ $ROLLBACK_DIR"
exec_step mkdir -p "$ROLLBACK_DIR"

# server 整目录（两个二进制 + 可选兜底配置文件）
if [ -d "$APP_ROOT/server" ]; then
  exec_step cp -a "$APP_ROOT/server" "$ROLLBACK_DIR/server"
else
  warn "  警告: 旧 server/ 不存在，跳过该项备份"
fi
# client 静态产物
if [ -d "$APP_ROOT/web/client/dist" ]; then
  exec_step mkdir -p "$ROLLBACK_DIR/web/client"
  exec_step cp -a "$APP_ROOT/web/client/dist" "$ROLLBACK_DIR/web/client/dist"
else
  warn "  警告: 旧 web/client/dist 不存在，跳过该项备份"
fi
# deploy/（update.sh、环境变量模板等部署文件）
if [ -d "$APP_ROOT/deploy" ]; then
  exec_step cp -a "$APP_ROOT/deploy" "$ROLLBACK_DIR/deploy"
else
  warn "  警告: 旧 deploy/ 不存在，跳过该项备份"
fi
ok "  备旧完成: $ROLLBACK_DIR"

# ── [步骤 3/8] 校验包结构（含路径穿越检查）并解压到暂存目录 ──
# 解压目标是暂存目录而非安装目录：配置检查（步骤 5）通过之前，
# /opt/agentmate 一个字节都不动。
info "[步骤 3/8] 校验包结构并解压到暂存目录"
TAR_LIST="$(mktemp)"
TAR_VERBOSE="$(mktemp)"
STAGE="$(mktemp -d)"
NEWROOT=""
trap 'rm -rf "$STAGE" "$NEWROOT"; rm -f "$TAR_LIST" "$TAR_VERBOSE"' EXIT
if ! tar --absolute-names -tzf "$PKG" > "$TAR_LIST"; then
  die "错误: 更新包不是合法的 tar.gz: $PKG"
fi
# 清单加 --absolute-names：GNU tar 列表默认剥掉成员名的前导 /，那样
# 绝对路径条目（/etc/passwd 这类）在清单里看不出来，穿越检查会漏
tar --absolute-names -tvzf "$PKG" > "$TAR_VERBOSE"

# 包内路径校验：正常包的顶层只有 server/、web/、deploy/ 三个目录里的普通文件
# 与目录。绝对路径与 .. 段是路径穿越；条目类型走白名单——verbose 清单每一行
# 必须以 -（普通文件）或 d（目录）开头，符号链接（l）、硬链接（h）、管道（p）、
# socket（s）、设备节点（b/c）一律拒绝。宁可误杀（合法包不需要这些）也不放过
# （解压以 root 身份执行，特殊文件可能指向包外或占住系统路径）。
if grep -q '^/' "$TAR_LIST"; then
  die "错误: 包内含绝对路径条目，疑似路径穿越。更新中止（未解压）。"
fi
if grep -qE '(^|/)\.\.(/|$)' "$TAR_LIST"; then
  die "错误: 包内含 .. 路径段，疑似路径穿越。更新中止（未解压）。"
fi
if grep -qvE '^[-d]' "$TAR_VERBOSE"; then
  die "错误: 包内含白名单外条目（只允许普通文件与目录，拒绝符号链接/硬链接/管道/设备节点）: $(grep -vE '^[-d]' "$TAR_VERBOSE" | head -n 1)。更新中止（未解压）。"
fi

# 顶层结构 + 三个关键产物 + 环境变量文件模板必须都在，防止解压垃圾包覆盖生产目录
for required in '^server/$' '^web/$' '^server/agentmate-server$' '^server/agentmate-worker$' '^web/client/dist/$' '^deploy/agentmate\.env\.example$'; do
  if ! grep -qE "$required" "$TAR_LIST"; then
    die "错误: 包结构缺 $required，不是合法的 AgentMate 更新包。更新中止（未解压）。"
  fi
done
exec_step tar -xzf "$PKG" -C "$STAGE"
exec_step chmod 755 "$STAGE/server/agentmate-server" "$STAGE/server/agentmate-worker"
ok "  解压到暂存目录完成（$(wc -l < "$TAR_LIST" | tr -d ' ') 个条目）"

# ── [步骤 4/8] 环境变量文件兜底 ───────────────────────────
# systemd 单元声明了 EnvironmentFile（文件缺失会拒绝启动）；
# 首次部署或文件丢失时用模板补一份（优先用本次包带来的新模板）。
# 已存在则绝不动——里面有真实密钥。
info "[步骤 4/8] 环境变量文件检查（$ENV_FILE）"
if [ -f "$ENV_FILE" ]; then
  info "  已存在，跳过生成（不覆盖真实密钥）"
elif [ -f "$STAGE/deploy/agentmate.env.example" ]; then
  exec_step mkdir -p "$(dirname "$ENV_FILE")"
  exec_step cp "$STAGE/deploy/agentmate.env.example" "$ENV_FILE"
  exec_step chown root:root "$ENV_FILE"
  exec_step chmod 600 "$ENV_FILE"
  ok "  已从模板生成 $ENV_FILE（CHANGE_ME 占位未替换前，接口服务会在启动校验时报错，属预期保护）"
elif [ -f "$ENV_TEMPLATE" ]; then
  exec_step mkdir -p "$(dirname "$ENV_FILE")"
  exec_step cp "$ENV_TEMPLATE" "$ENV_FILE"
  exec_step chown root:root "$ENV_FILE"
  exec_step chmod 600 "$ENV_FILE"
  ok "  已从模板生成 $ENV_FILE（CHANGE_ME 占位未替换前，接口服务会在启动校验时报错，属预期保护）"
else
  warn "  警告: 环境变量文件与模板都不存在，若也没有 config/config.yaml 兜底，服务将无法启动"
fi

# ── [步骤 5/8] 配置检查（暂存目录里的新二进制）─────────────
# 重启前用新二进制做 --check-config（只加载校验配置，不连依赖）。
# 此刻安装目录未被动过：检查失败直接中止，旧版本原样运行。
# 兜底文件处理：生产允许在 server/config/ 放 config.yaml（相对 cwd 读取），
# 暂存目录里没有它，这里原样拷一份进暂存目录供检查，不动安装目录。
info "[步骤 5/8] 配置检查（--check-config，在暂存目录执行）"
if [ "$DRY_RUN" = "1" ]; then
  info "  [DRY_RUN] 跳过实调：agentmate-server --check-config && agentmate-worker --check-config"
else
  if [ -f "$APP_ROOT/server/config/config.yaml" ]; then
    mkdir -p "$STAGE/server/config"
    cp "$APP_ROOT/server/config/config.yaml" "$STAGE/server/config/config.yaml"
  fi
  [ -f "$ENV_FILE" ] || warn "  警告: $ENV_FILE 不存在，仅凭暂存的兜底配置文件检查"
  check_config "$STAGE/server"
  ok "  --check-config 两个二进制均通过"
fi

# ── [步骤 6/8] 停服 + 新目录树拼装 + 原子切换 + 权限 + SELinux ────
# 顺序：拼装（不动安装目录）→ 停服 → mv 目录级切换。
#  - 先停服再覆盖：直接覆盖运行中的二进制会报 Text file busy（已部署主机
#    每次更新都会死在旧的叠加式覆盖上）；
#  - NEWROOT 建在 APP_ROOT 内（同文件系统），mv 是 rename(2)，原子生效；
#  - web/ 整目录替换，旧的带哈希静态资源不残留（叠加式覆盖会无限累积）；
#  - 切换中途失败 → 自动回滚到更新前状态（见 install_apply 调用处）。
info "[步骤 6/8] 停服并原子切换 $APP_ROOT"

# 检测目标二进制是否正在运行：生产实调据此停服，干跑据此给出提示
mapfile -t LIVE_PIDS < <(running_pids)
if [ "${#LIVE_PIDS[@]}" -gt 0 ]; then
  if [ "$DRY_RUN" = "1" ]; then
    warn "  提示: 检测到目标二进制正在运行（PID: ${LIVE_PIDS[*]}）。生产实调会先 systemctl stop 两个单元，再以同文件系统 mv 目录切换——不会覆盖运行中的程序（直接 cp 覆盖会报 Text file busy）。"
  else
    info "  检测到目标二进制正在运行（PID: ${LIVE_PIDS[*]}），切换前先停止服务"
  fi
fi

# 6.1 在 APP_ROOT 内拼装完整新目录树（此刻安装目录一个字节都没动）
NEWROOT="$APP_ROOT/.update-newroot-$TS"
exec_step rm -rf "$NEWROOT"
exec_step mkdir -p "$NEWROOT/server" "$NEWROOT/web" "$NEWROOT/deploy"
exec_step cp -a "$STAGE/server/." "$NEWROOT/server/"
exec_step cp -a "$STAGE/web/." "$NEWROOT/web/"
exec_step cp -a "$STAGE/deploy/." "$NEWROOT/deploy/"
# 生产的兜底配置文件包里没有：随迁到新目录树（-p 保留属主与权限；
# 暂存目录在步骤 5 也拷过一份，这里以安装目录的原件为准覆盖它）
if [ -f "$APP_ROOT/server/config/config.yaml" ]; then
  exec_step mkdir -p "$NEWROOT/server/config"
  exec_step cp -p "$APP_ROOT/server/config/config.yaml" "$NEWROOT/server/config/config.yaml"
fi
exec_step chmod 755 "$NEWROOT/server/agentmate-server" "$NEWROOT/server/agentmate-worker"
ok "  新目录树就绪: $NEWROOT"

# 6.2 停服（单元不存在或无 systemd 时跳过；stop 失败立即中止）
stop_services
# 停服后复查：仍有进程占用目标二进制（如非 systemd 托管的残留进程）时提示
mapfile -t STILL_PIDS < <(running_pids)
if [ "${#STILL_PIDS[@]}" -gt 0 ]; then
  warn "  警告: 停服后仍有进程在运行目标二进制（PID: ${STILL_PIDS[*]}，可能非 systemd 托管）。mv 切换不受影响，但这些进程会继续跑旧版本，请人工处理。"
fi

# 6.3 目录级原子切换 + 收尾；任一步失败自动回滚到更新前状态
if ! install_apply; then
  printf '%s\n' "${RED}错误: 覆盖安装目录失败，自动回滚…${OFF}" >&2
  rollback_restore
  printf '%s\n' "${RED}已恢复到更新前状态（哈希比对通过）。请排查上方报错。${OFF}" >&2
  exit 1
fi
ok "  覆盖完成（停服 → mv 目录切换 → chmod → restorecon）"

# ── [步骤 7/8] 重启服务 ───────────────────────────────────
# 步骤 6 已停服，这里拉起新版本（单元不存在时跳过并警告）。
info "[步骤 7/8] 重启 systemd 服务"
if [ "$DRY_RUN" = "1" ]; then
  info "  [DRY_RUN] 跳过实调：systemctl restart agentmate agentmate-worker"
else
  restart_services
  ok "  systemctl restart agentmate agentmate-worker 已执行"
fi

# ── [步骤 8/8] 验证 ───────────────────────────────────────
info "[步骤 8/8] 更新后验证"

# 手动回滚命令提示（打印不执行）
print_rollback_hints() {
  info "  # 手动回滚到更新前版本（如需；自动回滚会做同样的恢复并做哈希比对）："
  info "  systemctl stop agentmate agentmate-worker"
  info "  rm -rf $APP_ROOT/server $APP_ROOT/deploy $APP_ROOT/web/client/dist"
  info "  mkdir -p $APP_ROOT/server $APP_ROOT/deploy $APP_ROOT/web/client/dist"
  info "  cp -a $ROLLBACK_DIR/server/. $APP_ROOT/server/"
  info "  cp -a $ROLLBACK_DIR/deploy/. $APP_ROOT/deploy/"
  info "  cp -a $ROLLBACK_DIR/web/client/dist/. $APP_ROOT/web/client/dist/"
  info "  chmod 755 $APP_ROOT/server/agentmate-server $APP_ROOT/server/agentmate-worker"
  info "  systemctl restart agentmate agentmate-worker"
}

# 8.1 接口服务 healthz 重试 5 次（失败 → 自动回滚）
health_ok=0
for i in $(seq 1 "$HEALTH_RETRIES"); do
  if [ "$DRY_RUN" = "1" ]; then
    info "  [DRY_RUN] 跳过实调：curl -fsS -m 5 $HEALTH_URL（第 $i/$HEALTH_RETRIES 次）"
    health_ok=1
    break
  fi
  if curl -fsS -o /dev/null -m 5 "$HEALTH_URL"; then
    health_ok=1
    break
  fi
  warn "  healthz 第 $i/$HEALTH_RETRIES 次未通过，${HEALTH_INTERVAL}s 后重试…"
  sleep "$HEALTH_INTERVAL"
done

if [ "$health_ok" -ne 1 ]; then
  printf '%s\n' "${RED}错误: 重启后 $HEALTH_URL 重试 $HEALTH_RETRIES 次仍不通，自动回滚…${OFF}" >&2
  rollback_restore   # 停服 → 恢复 server/、web/client/dist、deploy/ → 哈希比对确认
  warn "  注意: 数据库迁移不随回滚。本次启动已应用的新迁移（增量可空列/新表）对旧版本二进制兼容；跨多版本回滚需人工核对迁移兼容性。"
  if [ "$DRY_RUN" = "1" ]; then
    info "  [DRY_RUN] 跳过实调：systemctl restart agentmate agentmate-worker（回滚后重启）"
  else
    restart_services
  fi
  printf '%s\n' "${RED}已回滚到更新前版本并重启（哈希比对通过）。请排查: journalctl -u agentmate -e --no-pager${OFF}" >&2
  exit 1
fi
ok "  healthz 通过: $HEALTH_URL"

# 8.2 迁移日志（幂等迁移无变更时可能无 migrate 行 → 仅警告）。
# 日志文案是中文（「开始执行数据库迁移」「数据库迁移完成」），模式必须带上中文。
if [ "$DRY_RUN" = "1" ]; then
  info "  [DRY_RUN] 跳过实调：journalctl -u agentmate 迁移日志检查"
elif journalctl -u agentmate --since "5 minutes ago" --no-pager 2>/dev/null | grep -qiE "migrate|migration|迁移"; then
  ok "  迁移日志已确认（journalctl -u agentmate 含迁移记录）"
else
  warn "  警告: 近 5 分钟 journalctl -u agentmate 未见迁移记录（幂等无变更时属正常），请人工复核"
fi

# 8.3 Worker healthz（失败仅警告，不作为回滚依据）
if [ "$DRY_RUN" = "1" ]; then
  info "  [DRY_RUN] 跳过实调：curl -fsS -m 5 $WORKER_HEALTH_URL"
elif curl -fsS -o /dev/null -m 5 "$WORKER_HEALTH_URL"; then
  ok "  Worker healthz 通过: $WORKER_HEALTH_URL"
else
  warn "  警告: Worker healthz 未通过（$WORKER_HEALTH_URL），请排查 journalctl -u agentmate-worker"
fi

# ── 摘要 ──────────────────────────────────────────────────
info "=============================================="
ok " AgentMate 更新完成"
info "   更新包:   $PKG"
info "   备份目录: $ROLLBACK_DIR（保留，供回滚）"
print_rollback_hints
info "=============================================="
