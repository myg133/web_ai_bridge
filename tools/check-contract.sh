#!/usr/bin/env bash
# check-contract.sh — 检测平台契约是否有更新
#
# 用法：
#   ./tools/check-contract.sh                     # 对比 contracts.lock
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

INDEX_URL="$BASE_URL/contracts/external-module/v1/"
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT

if ! curl -fsS -m 20 "$INDEX_URL" -o "$TMP"; then
  echo "error: failed to fetch $INDEX_URL" >&2
  exit 1
fi

UPDATE=0
[[ "${1:-}" == "--update" ]] && UPDATE=1

python3 - "$LOCK" "$TMP" "$UPDATE" <<'PY'
import json, sys

# Windows 终端可能是 GBK，强制 stdout 用 UTF-8，避免输出非 ASCII 时崩
try:
    sys.stdout.reconfigure(encoding="utf-8")
except Exception:
    pass

lock_path, idx_path, update = sys.argv[1], sys.argv[2], sys.argv[3] == "1"

lock = json.load(open(lock_path, encoding="utf-8"))
idx = json.load(open(idx_path, encoding="utf-8"))
now = {f["path"]: f["sha256"] for f in idx["files"]}
old = lock.get("files", {})

added = sorted(set(now) - set(old))
removed = sorted(set(old) - set(now))
changed = sorted(p for p in set(now) & set(old) if now[p] != old[p])

ver_old, ver_new = lock.get("version"), idx.get("version")

print(f"contract: {idx.get('contract')}")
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
    open(lock_path, "w", encoding="utf-8").write(
        json.dumps(lock, indent=2, ensure_ascii=False) + "\n")
    print("\ncontracts.lock updated")
    sys.exit(0)

print("\n提示：改动会影响哪些实现，请先读对应的 CHANGELOG / v1.md 章节；")
print("      确认后再运行 `./tools/check-contract.sh --update` 更新 pin。")
sys.exit(1)
PY
