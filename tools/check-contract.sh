#!/usr/bin/env bash
# check-contract.sh — 检测平台契约是否有更新
#
# 用法：
#   ./tools/check-contract.sh                     # 对比 contracts.lock 里 pin 的版本
#   ./tools/check-contract.sh --version v2        # 检查指定版本是否存在（升级探测）
#   ./tools/check-contract.sh --update            # 更新 contracts.lock（人工确认后）
#
# 契约由平台托管，索引端点返回 JSON（含每个文件的 sha256），
# 因此无需下载正文即可判断"哪些文件变了"。
#
# 退出码：0 = 无变化；1 = 有变化（或索引失败）。

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LOCK="$REPO_ROOT/contracts.lock"

BASE_URL="${PLATFORM_BASE_URL:-}"
if [[ -z "$BASE_URL" ]]; then
  # 从 contracts.lock 里取（它记录了自己 pin 的来源）
  BASE_URL="$(python3 -c "
import json,sys
try:
    print(json.load(open('$LOCK'))['source'].rsplit('/contracts/',1)[0])
except Exception:
    print('')
")"
fi
if [[ -z "$BASE_URL" ]]; then
  echo "error: PLATFORM_BASE_URL not set and contracts.lock has no source" >&2
  exit 1
fi

# 版本：默认取 contracts.lock 里 pin 的路径，可用 --version 覆盖。
# 平台目前**没有**版本发现端点（/contracts/external-module/latest/ 返回 SPA 页面），
# 因此无法自动发现新版本 —— 升级时需要人工指定 --version 探测。
PIN_VERSION="$(python3 -c "
import json
try:
    print(json.load(open('$LOCK')).get('version','v1'))
except Exception:
    print('v1')
")"
VERSION=""
ARGS=()
for a in "$@"; do
  case "$a" in
    --version) shift || true ;;
    --version=*) VERSION="${a#--version=}" ;;
    v1|v2|v3) VERSION="$a" ;;
    *) ARGS+=("$a") ;;
  esac
done
# 支持 `--version v2` 这种分离写法
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) VERSION="${2:-}"; shift 2 ;;
    *) shift ;;
  esac
done
[[ -z "$VERSION" ]] && VERSION="$PIN_VERSION"

if [[ "$VERSION" != "$PIN_VERSION" ]]; then
  echo "探测版本 $VERSION（当前 pin: $PIN_VERSION）"
fi

INDEX_URL="$BASE_URL/contracts/external-module/$VERSION/"
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT

if ! curl -fsS -m 20 "$INDEX_URL" -o "$TMP"; then
  echo "error: failed to fetch $INDEX_URL" >&2
  echo "提示：该版本可能不存在。平台目前没有版本发现端点，" >&2
  echo "      未发布的版本会被 SPA catch-all 接管并返回 HTML。" >&2
  exit 1
fi

# 校验返回的是契约索引 JSON 而非 SPA 页面。
# 平台对未发布的路径返回 index.html（HTTP 200），不校验会得到无意义的 JSON 解析错误。
if ! head -c 1 "$TMP" | grep -q '{'; then
  echo "error: $INDEX_URL did not return JSON (got: $(head -c 40 "$TMP" | tr -d '
')...)" >&2
  echo "提示：该版本可能尚未分发（平台对未知路径返回 SPA 页面）。" >&2
  exit 1
fi

UPDATE=0
for a in "${ARGS[@]:-}"; do [[ "$a" == "--update" ]] && UPDATE=1; done

python3 - "$LOCK" "$TMP" "$UPDATE" <<'PY'
import json, sys

# Windows 终端可能是 GBK，强制 stdout 用 UTF-8，避免输出非 ASCII 时崩
try:
    sys.stdout.reconfigure(encoding="utf-8")
except Exception:
    pass

lock_path, idx_path, update = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
probed_version = sys.argv[4] if len(sys.argv) > 4 else ""

lock = json.load(open(lock_path, encoding="utf-8"))
idx = json.load(open(idx_path, encoding="utf-8"))
now = {f["path"]: f["sha256"] for f in idx["files"]}
old = lock.get("files", {})

added = sorted(set(now) - set(old))
removed = sorted(set(old) - set(now))
changed = sorted(p for p in set(now) & set(old) if now[p] != old[p])

ver_old, ver_new = lock.get("version"), idx.get("version")

print(f"contract: {idx.get('contract')}  (probed: {probed_version or 'pin'})")
print(f"version:  {ver_old} -> {ver_new}" + ("" if ver_old == ver_new else "   <<< VERSION CHANGED"))
print(f"files:    {len(old)} -> {len(now)}")

if not (added or removed or changed):
    print("\n✓ up to date (no changes)")
    sys.exit(0)

for label, items in (("added", added), ("removed", removed), ("changed", changed)):
    if items:
        print(f"\n{label} ({len(items)}):")
        for p in items:
            print(f"  {p}")

if update:
    lock["version"] = idx["version"]
    lock["files"] = now
    lock["pinnedAt"] = __import__("datetime").date.today().isoformat()
    # 记录 pin 的版本路径，供下次默认探测
    lock["baseUrl"] = idx.get("baseUrl", lock.get("baseUrl", ""))
    open(lock_path, "w", encoding="utf-8").write(
        json.dumps(lock, indent=2, ensure_ascii=False) + "\n")
    print("\ncontracts.lock updated")
    sys.exit(0)

print("\n提示：改动会影响哪些实现，请先读对应的 CHANGELOG / v1.md 章节；")
print("      确认后再运行 `./tools/check-contract.sh --update` 更新 pin。")
sys.exit(1)
PY
