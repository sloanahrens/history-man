#!/usr/bin/env bash
# Tests deploy.sh against a scratch town, from a scratch git checkout that
# holds a copy of contrib/gastown with a real origin/main, so the guards
# pass (or refuse) for real on any branch — no bypass switch.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*"; exit 1; }

repo="$tmp/repo"; town="$tmp/town"; mkdir -p "$repo/contrib" "$town"
cp -R "$here" "$repo/contrib/gastown"
git -C "$repo" init -q && git -C "$repo" -c user.email=t@t -c user.name=t add -A &&
  git -C "$repo" -c user.email=t@t -c user.name=t commit -qm init || fail "scratch repo"
d() { "$repo/contrib/gastown/deploy.sh" --town "$town" "$@"; }
dst="$town/plugins/hm-sync"

out=$(d --check); rc=$?
[ "$rc" -eq 1 ] && echo "$out" | grep -q '^missing plugin.md' || fail "fresh town: want missing + exit 1, got $rc: $out"
d --bogus >/dev/null 2>&1; [ $? -eq 2 ] || fail "unknown flag must exit 2"
"$repo/contrib/gastown/deploy.sh" --town "$tmp/nope" --check >/dev/null 2>&1; [ $? -eq 2 ] || fail "missing town must exit 2"
d --help | grep -q 'Usage: deploy.sh' || fail "--help must print the usage"

# guards
d >/dev/null 2>&1; [ $? -eq 2 ] || fail "no origin/main must refuse"
git -C "$repo" update-ref refs/remotes/origin/main HEAD
echo x >> "$repo/contrib/gastown/plugins/hm-sync/plugin.md"
d >/dev/null 2>&1; [ $? -eq 2 ] || fail "dirty checkout must refuse"
git -C "$repo" -c user.email=t@t -c user.name=t commit -qam wip
d >/dev/null 2>&1; [ $? -eq 2 ] || fail "HEAD off origin/main must refuse"
git -C "$repo" reset -q --hard origin/main

# deploy, then check
d >/dev/null || fail "deploy from a clean checkout on origin/main"
out=$(d --check); rc=$?
[ "$rc" -eq 0 ] && [ "$(echo "$out" | grep -c '^in-sync')" -eq 2 ] || fail "after deploy: want 2 in-sync, got $rc: $out"
[ -x "$dst/run.sh" ] || fail "run.sh not executable"
grep -q "\"source_commit\": \"$(git -C "$repo" rev-parse HEAD)\"" "$dst/.hm-manifest.json" || fail "manifest source_commit"

# hand-edit blocks until --force
echo "# local tweak" >> "$dst/run.sh"
out=$(d --check); echo "$out" | grep -q '^hand-edited run.sh' || fail "want hand-edited run.sh: $out"
d >/dev/null 2>&1; [ $? -eq 1 ] || fail "hand-edit must block deploy"
d --force >/dev/null || fail "--force must deploy"
d --check >/dev/null || fail "in sync after --force"

# drift: installed matches its manifest record but not source
printf 'old\n' > "$dst/plugin.md"
old=$(shasum -a 256 "$dst/plugin.md" | cut -d' ' -f1)
sed -i.bak "s/\"plugin.md\": \"[0-9a-f]*\"/\"plugin.md\": \"$old\"/" "$dst/.hm-manifest.json" && rm -f "$dst/.hm-manifest.json.bak"
out=$(d --check); echo "$out" | grep -q '^drifted plugin.md' || fail "want drifted plugin.md: $out"
d >/dev/null || fail "drift must deploy without --force"
d --check >/dev/null || fail "in sync after redeploy"

# --plugin hm-eval is plugin.md alone; an unknown name exits 2 and writes nothing
e() { d --plugin hm-eval "$@"; }
edst="$town/plugins/hm-eval"
[ "$(e --check)" = "missing plugin.md" ] || fail "hm-eval fresh: want missing plugin.md"
e --check >/dev/null; [ $? -eq 1 ] || fail "hm-eval fresh: --check must exit 1"
e >/dev/null || fail "hm-eval deploy from a clean checkout on origin/main"
[ "$(e --check)" = "in-sync plugin.md" ] || fail "hm-eval after deploy: want in-sync plugin.md"
[ ! -e "$edst/run.sh" ] || fail "hm-eval must not install run.sh"
grep -q "\"plugin.md\": \"$(shasum -a 256 "$edst/plugin.md" | cut -d' ' -f1)\"" "$edst/.hm-manifest.json" || fail "hm-eval manifest must record plugin.md"
! grep -q run.sh "$edst/.hm-manifest.json" || fail "hm-eval manifest must not list run.sh"
[ "$(d --check | grep -c '^in-sync')" -eq 2 ] || fail "hm-eval deploy must leave hm-sync in sync"
# a fresh town, named directly: hm-eval lands at <dir>/plugins/hm-eval/, never elsewhere
t2="$tmp/town2"; mkdir -p "$t2"
"$repo/contrib/gastown/deploy.sh" --plugin hm-eval --town "$t2" >/dev/null || fail "hm-eval --town <dir> deploy"
[ -f "$t2/plugins/hm-eval/plugin.md" ] || fail "--plugin hm-eval --town <dir> must write <dir>/plugins/hm-eval/plugin.md"
[ ! -e "$t2/plugins/hm-sync" ] || fail "--plugin hm-eval must not install hm-sync"
snap() { find "$town" -type f | sort | xargs shasum -a 256; }
before=$(snap)
for bad in hm-bogus ../hm-sync ""; do d --plugin "$bad" >/dev/null 2>&1; [ $? -eq 2 ] || fail "--plugin '$bad' must exit 2"; done
d --plugin >/dev/null 2>&1; [ $? -eq 2 ] || fail "--plugin with no name must exit 2"
[ "$(snap)" = "$before" ] || fail "an unknown --plugin wrote to the town"

# a failed copy is an error and leaves no manifest claiming success
rm -rf "$dst"; mkdir -p "$dst"; chmod 500 "$dst"
d >/dev/null 2>&1; rc=$?; chmod 700 "$dst"
[ "$rc" -eq 2 ] || fail "unwritable plugin dir must exit 2 (got $rc)"
[ ! -f "$dst/.hm-manifest.json" ] || fail "manifest written after a failed copy"
echo "PASS deploy.sh"
