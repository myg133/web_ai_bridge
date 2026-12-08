#!/usr/bin/env bash
# check-contract.sh — 检测平台契约是否有更新
#
# 用法：
#   ./tools/check-contract.sh              # 对比 contracts.lock（自动发现 stable 版本）
#   ./tools/check-contract.sh --update     # 更新 contracts.lock（人工确认后）
#
# 契约由平台托管。版本发现走**固定入口**：
#   GET /contracts/external-module/index.json
#     → { contract, stable, versions[{version, apiVersion, index, baseUrl, releasedAt}] }
# 每个版本的索引给出文件清单 + sha256，因此无需下载正文即可判断"哪些文件变了"。
#
# 退出码：0 = 无变化；1 = 有变化 / 发现新版本 / 探测失败。

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LOCK="$REPO_ROOT/contracts.lock"

BASE_URL="${PLATFORM_BASE_URL:-}"
if [[ -z "$BASE_URL" ]]; then
  BASE_URL="$(python3 -c "
import json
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

UPDATE=0
for a in "$@"; do [[ "$a" == "--update" ]] && UPDATE=1; done

TMPD="$(mktemp -d)"
trap 'rm -rf "$TMPD"' EXIT

# ---- 1. 读版本说明（固定入口）----
DISCOVERY="$BASE_URL/contracts/external-module/index.json"
if ! curl -fsS -m 20 "$DISCOVERY" -o "$TMPD/discovery.json" 2>/dev/null; then
  echo "warning: 版本发现端点不可用（$DISCOVERY），回退到 lock 里 pin 的版本" >&2
  echo '{}' > "$TMPD/discovery.json"
fi

if ! head -c 1 "$TMPD/discovery.json" | grep -q '{'; then
  echo '{}' > "$TMPD/discovery.json"
fi

STABLE="$(python3 -c "
import json
try:
    print(json.load(open('$TMPD/discovery.json')).get('stable') or '')
except Exception:
    print('')
")"

# 没有发现端点时，用 lock 里的 baseUrl 反推版本目录名
if [[ -z "$STABLE" ]]; then
  STABLE="$(python3 -c "
import json
try:
    b = json.load(open('$LOCK')).get('baseUrl','')
    print(b.rstrip('/').rsplit('/',1)[-1] if b else 'v1')
except Exception:
    print('v1')
")"
fi

INDEX_URL="$BASE_URL/contracts/external-module/$STABLE/index.json"
if ! curl -fsS -m 20 "$INDEX_URL" -o "$TMPD/index.json"; then
  echo "error: failed to fetch $INDEX_URL" >&2
  exit 1
fi
if ! head -c 1 "$TMPD/index.json" | grep -q '{'; then
  echo "error: $INDEX_URL did not return JSON (got: $(head -c 40 "$TMPD/index.json" | tr -d '\n')...)" >&2
  echo "提示：该版本可能尚未分发。先读 $DISCOVERY 确认 stable。" >&2
  exit 1
fi

# ---- 2. 对比 ----
python3 - "$LOCK" "$TMPD/index.json" "$TMPD/discovery.json" "$UPDATE" "$STABLE" <<'PY'
import json, sys, datetime

# Windows 终端可能是 GBK，强制 stdout UTF-8
try:
    sys.stdout.reconfigure(encoding="utf-8")
except Exception:
    pass

lock_path, idx_path, disc_path, update, stable = (
    sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4] == "1", sys.argv[5])

lock = json.load(open(lock_path, encoding="utf-8"))
idx = json.load(open(idx_path, encoding="utf-8"))
try:
    disc = json.load(open(disc_path, encoding="utf-8"))
except Exception:
    disc = {}

now = {f["path"]: f["sha256"] for f in idx["files"]}
old = lock.get("files", {})
added = sorted(set(now) - set(old))
removed = sorted(set(old) - set(now))
changed = sorted(p for p in set(now) & set(old) if now[p] != old[p])

lock_ver = lock.get("version")
lock_api = lock.get("apiVersion")
api_new = idx.get("apiVersion")

print(f"contract: {idx.get('contract')}")
print(f"stable:   {stable}   (pin: {lock_ver})")
print(f"apiVersion: {api_new}   (pin: {lock_api})")
print(f"files:    {len(old)} -> {len(now)}")

# 列出平台已知版本（便于看到升级）
vers = disc.get("versions") or []
if vers:
    print("platform versions: " + ", ".join(
        f"{v.get('version')}" + ("*" if v.get("version") == disc.get("stable") else "")
        for v in vers) + "   (* = stable)")

version_moved = (lock_ver != stable) or (lock_api and api_new and lock_api != api_new)

if not (added or removed or changed or version_moved):
    print("\n[OK] up to date (no changes)")
    sys.exit(0)

if version_moved:
    print("\n<<< VERSION CHANGED >>>  pin 需要升级")
for label, items in (("added", added), ("removed", removed), ("changed", changed)):
    if items:
        print(f"\n{label} ({len(items)}):")
        for p in items:
            print(f"  {p}")

if update:
    lock["version"] = stable
    lock["apiVersion"] = api_new or lock_api
    lock["files"] = now
    lock["pinnedAt"] = datetime.date.today().isoformat()
    lock["baseUrl"] = idx.get("baseUrl", lock.get("baseUrl", ""))
    open(lock_path, "w", encoding="utf-8").write(
        json.dumps(lock, indent=2, ensure_ascii=False) + "\n")
    print("\ncontracts.lock updated")
    sys.exit(0)

print("\n提示：改动会影响哪些实现，请先读对应的 CHANGELOG / v1.md 章节；")
print("      确认后再运行 `./tools/check-contract.sh --update` 更新 pin。")
sys.exit(1)
PY
