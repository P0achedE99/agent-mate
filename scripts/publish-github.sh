#!/usr/bin/env bash
# ============================================================
# 发布「干净公开仓库」到 GitHub（镜像仓库，不带开发历史）
#
# 做什么：从当前提交（HEAD）导出一份快照（git archive，遵守 .gitattributes 的
#   export-ignore —— 整个 docs/ 内部文档不进入公开仓库，只放回 README 页首引用的品牌 Logo），
#   替换许可与 README 里的占位符，在指定目录里初始化一个全新的仓库（单提交，不带 gitee 历史），
#   可选推送到 GitHub。再次运行 = 在公开仓库上追加一个「快照」提交。
#
# 用法：
#   COPYRIGHT_HOLDER="版权署名" CONTACT="商用授权邮箱" \
#   SECURITY_CONTACT="安全反馈邮箱" GITHUB_REPO="owner/repo" \
#     scripts/publish-github.sh <github仓库地址> [--push] [--keep <目录>]
#
#   不带 --push 只生成并校验（干跑）。--keep 指定公开仓库所在目录；目录里已有
#   公开仓库时复用其 .git（增量快照提交），否则在该目录新建。
#   可选 PUBLIC_AUTHOR="名字 <邮箱>" 指定公开提交的作者（默认用本机 git 配置）。
#
# 约束：只导出已提交的内容；公开仓库里不得残留占位符，否则中止。
# ============================================================
set -euo pipefail

die() { echo "错误: $*" >&2; exit 1; }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REMOTE_URL="${1:-}"
PUSH=0
KEEP=""
shift || true
while [ $# -gt 0 ]; do
  case "$1" in
    --push) PUSH=1 ;;
    --keep) shift; KEEP="${1:-}"; [ -n "$KEEP" ] || die "--keep 需要目录" ;;
    *) die "未知参数: $1" ;;
  esac
  shift
done
[ -n "$REMOTE_URL" ] || die "用法: scripts/publish-github.sh <github仓库地址> [--push] [--keep <目录>]"
[ -n "${COPYRIGHT_HOLDER:-}" ] || die "缺少 COPYRIGHT_HOLDER"
[ -n "${CONTACT:-}" ] || die "缺少 CONTACT"
[ -n "${SECURITY_CONTACT:-}" ] || die "缺少 SECURITY_CONTACT"
[ -n "${GITHUB_REPO:-}" ] || die "缺少 GITHUB_REPO（owner/repo）"

[ -n "$KEEP" ] || KEEP="$(mktemp -d)"
mkdir -p "$KEEP"
WORK="$KEEP"
cd "$REPO_ROOT"

# 1) 公开仓库：目录里没有 .git 就新建；有则复用（增量快照）
if [ ! -d "$WORK/.git" ]; then
  git init -q -b main "$WORK"
fi

# 2) 用当前提交的快照覆盖工作树（保留 .git）
find "$WORK" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
git archive HEAD | tar -x -C "$WORK"
# 公开仓库只保留 README 页首引用的品牌 Logo；需求、规划书、问题清单、交接台账等
# 内部文档一律不出去。export-ignore 只在 .gitattributes 已随提交入库时才对 git archive
# 生效，所以这里不依赖它：整个 docs/ 清掉，再从当前提交单独取出 Logo
LOGO="docs/branding/export/web/icon-256.png"
rm -rf "$WORK/docs"
mkdir -p "$WORK/$(dirname "$LOGO")"
git show "HEAD:$LOGO" > "$WORK/$LOGO"
[ -f "$WORK/LICENSE" ] || die "快照里没有 LICENSE，中止"
extra_docs="$(find "$WORK/docs" -type f ! -path "$WORK/$LOGO")"
[ -z "$extra_docs" ] || die "快照里仍有 docs 文件，中止：$extra_docs"
# README 等公开文件不得再链接内部文档（链接过去也是死链）
if grep -rn -E '\]\((\.\./)*docs/[^)]+\.md\)' "$WORK" --include='*.md' --exclude-dir=.git; then
  die "公开仓库里有文件仍在链接 docs/ 下的文档，中止"
fi

# 3) 替换占位符（值里的 & \ / 需要 sed 转义）
esc() { printf '%s' "$1" | sed -e 's/[\\/&]/\\&/g'; }
H="$(esc "$COPYRIGHT_HOLDER")"; C="$(esc "$CONTACT")"; S="$(esc "$SECURITY_CONTACT")"; R="$(esc "$GITHUB_REPO")"
sed -i -e "s/<<COPYRIGHT_HOLDER>>/$H/g" -e "s/<<CONTACT>>/$C/g" -e "s/<<SECURITY_CONTACT>>/$S/g" -e "s/<<GITHUB_REPO>>/$R/g" \
  "$WORK/LICENSE" "$WORK/NOTICE" "$WORK/CONTRIBUTING.md" "$WORK/README.md"

# 4) 校验：公开仓库里不得残留占位符（本脚本自身含占位符字面量，排除自身）
if grep -rn -E '<<(COPYRIGHT_HOLDER|CONTACT|SECURITY_CONTACT|GITHUB_REPO)>>' "$WORK" --exclude-dir=.git --exclude=publish-github.sh; then
  die "公开仓库里仍有占位符，中止"
fi

# 5) 快照提交（作者取 PUBLIC_AUTHOR，缺省用本机 git 配置）
SHORT="$(git rev-parse --short HEAD)"
SUBJECT="$(git log -1 --format=%s | cut -c1-60)"
git -C "$WORK" add -A
# 可执行位：Windows 上 git 看不到文件执行位，快照仓库 add 时会沿用旧索引里的 100644，
# gradlew 与部署脚本在 Linux 克隆后会 Permission denied；按源仓库索引把 100755 逐一补回
while IFS= read -r -d '' entry; do
  [ "${entry:0:6}" = "100755" ] || continue
  p="${entry#*$'\t'}"
  [ -e "$WORK/$p" ] && git -C "$WORK" update-index --chmod=+x "$p"
done < <(git ls-files -s -z)
if [ -n "${PUBLIC_AUTHOR:-}" ]; then
  AUTHOR_NAME="${PUBLIC_AUTHOR%% <*}"
  AUTHOR_EMAIL="${PUBLIC_AUTHOR#*<}"; AUTHOR_EMAIL="${AUTHOR_EMAIL%>}"
  GIT_AUTHOR_NAME="$AUTHOR_NAME" GIT_AUTHOR_EMAIL="$AUTHOR_EMAIL" \
  GIT_COMMITTER_NAME="$AUTHOR_NAME" GIT_COMMITTER_EMAIL="$AUTHOR_EMAIL" \
    git -C "$WORK" commit -q --allow-empty -m "公开快照：$SHORT（$SUBJECT）"
else
  git -C "$WORK" commit -q --allow-empty -m "公开快照：$SHORT（$SUBJECT）"
fi
echo "公开仓库已就绪：$WORK"
echo "  提交：$(git -C "$WORK" rev-parse --short HEAD)  源提交：$SHORT"
echo "  文件数：$(git -C "$WORK" ls-files | wc -l)"

# 6) 推送
if [ "$PUSH" = "1" ]; then
  if git -C "$WORK" remote get-url github >/dev/null 2>&1; then
    git -C "$WORK" remote set-url github "$REMOTE_URL"
  else
    git -C "$WORK" remote add github "$REMOTE_URL"
  fi
  git -C "$WORK" push -u github main
  echo "已推送到 $REMOTE_URL（分支 main）"
else
  echo "干跑完成（未推送）。确认无误后加 --push 重跑。"
fi
