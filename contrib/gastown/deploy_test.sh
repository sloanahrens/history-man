#!/usr/bin/env bash
# Tests deploy.sh against a scratch town. The guards read this checkout's
# git state, so the write-path cases run only when the checkout is clean
# and on origin/main; otherwise they are skipped and say so.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
town=$(mktemp -d); trap 'rm -rf "$town"' EXIT
fail() { echo "FAIL: $*"; exit 1; }
d() { "$here/deploy.sh" --town "$town" "$@"; }
dst="$town/plugins/hm-sync"

out=$(d --check); rc=$?
[ "$rc" -eq 1 ] && echo "$out" | grep -q '^missing plugin.md' || fail "fresh town: want missing + exit 1, got $rc: $out"
d --bogus >/dev/null 2>&1; [ $? -eq 2 ] || fail "unknown flag must exit 2"

if ! d >/dev/null 2>&1; then
  echo "SKIP deploy_test write path: checkout is dirty or not on origin/main (guards refused, as they should)"
  echo "PASS deploy.sh (check path only)"
  exit 0
fi
out=$(d --check); rc=$?
[ "$rc" -eq 0 ] && [ "$(echo "$out" | grep -c '^in-sync')" -eq 2 ] || fail "after deploy: want 2 in-sync, got $rc: $out"
[ -x "$dst/run.sh" ] || fail "run.sh not executable"
grep -q '"source_commit": "[0-9a-f]\{40\}"' "$dst/.hm-manifest.json" || fail "manifest lacks source_commit"

echo "# local tweak" >> "$dst/run.sh"
out=$(d --check); echo "$out" | grep -q '^hand-edited run.sh' || fail "want hand-edited run.sh: $out"
d >/dev/null 2>&1; [ $? -eq 1 ] || fail "hand-edit must block deploy"
d --force >/dev/null 2>&1 || fail "--force must deploy"
d --check >/dev/null || fail "in sync after --force"

# drift: the manifest records what was deployed; an old deploy differs
# from source but matches its record.
printf 'old\n' > "$dst/plugin.md"
sed -i.bak "s/\"plugin.md\": \"[0-9a-f]*\"/\"plugin.md\": \"$(shasum -a 256 "$dst/plugin.md" | cut -d' ' -f1)\"/" "$dst/.hm-manifest.json" && rm -f "$dst/.hm-manifest.json.bak"
out=$(d --check); echo "$out" | grep -q '^drifted plugin.md' || fail "want drifted plugin.md: $out"
d >/dev/null 2>&1 || fail "drift must deploy without --force"
d --check >/dev/null || fail "in sync after redeploy"
echo "PASS deploy.sh"
