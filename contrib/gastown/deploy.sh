#!/usr/bin/env bash
# deploy.sh — install, update, or check a gastown plugin: hm-sync or hm-eval.
#
# Copies contrib/gastown/plugins/<name>/ to <town>/plugins/<name>/ and writes
# .hm-manifest.json there: the source commit and each file's sha256. --check
# compares the installed plugin with this checkout and prints one line per file:
#
#   in-sync      installed == source
#   drifted      installed != source, and == what the last deploy wrote
#   hand-edited  installed != what the last deploy wrote (someone changed it)
#   missing      not installed
#
# A deploy overwrites drifted and missing files; a hand-edited file blocks
# the deploy unless --force. gt plugin sync does not touch this plugin: it
# lives only in the runtime copy, which gt reports as "extra", not drift.
#
# Guards, on the write path only (never --check), because source_commit
# must name content that is on mainline: refuse (exit 2) when this script
# runs from a polecat worktree, when there is no origin/main to check
# against, when HEAD is not on the local origin/main (fetch first if it may
# be stale), or when the checkout has uncommitted changes.
#
# A plugin installed before this script (no manifest) reads as hand-edited:
# adopting it is a deliberate --force.
#
# Usage: deploy.sh [--plugin hm-sync|hm-eval] [--town <path>] [--check] [--force]
# Exit:  0 in sync / deployed; 1 drift (--check) or a hand-edit blocked the
#        deploy; 2 usage error or a guard refused.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
plugin=hm-sync
town=${GT_TOWN_ROOT:-$HOME/gt}
check=0
force=0
while [ $# -gt 0 ]; do
  case "$1" in
    --plugin) [ $# -ge 2 ] || { echo "deploy.sh: --plugin needs a name" >&2; exit 2; }; plugin=$2; shift 2;;
    --town) town=${2:?--town needs a path}; shift 2;;
    --check) check=1; shift;;
    --force) force=1; shift;;
    -h|--help) awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; exit 0;;
    *) echo "deploy.sh: unknown argument $1" >&2; exit 2;;
  esac
done
case "$plugin" in
  hm-sync) files=(plugin.md run.sh);;
  hm-eval) files=(plugin.md);;
  *) echo "deploy.sh: unknown plugin '$plugin' (hm-sync or hm-eval)" >&2; exit 2;;
esac
src="$here/plugins/$plugin"
[ -d "$town" ] || { echo "deploy.sh: town $town is not a directory" >&2; exit 2; }
dst="$town/plugins/$plugin"
manifest="$dst/.hm-manifest.json"

sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
# manifest_files: the "files" entries for every file in files=, comma-separated.
manifest_files() {
  local f sep=
  for f in "${files[@]}"; do printf '%s    "%s": "%s"' "$sep" "$f" "$(sha "$dst/$f")"; sep=$',\n'; done
  echo
}
# recorded <file>: the sha256 the last deploy wrote for it, or empty.
recorded() {
  [ -f "$manifest" ] || return 0
  sed -n "s/^[[:space:]]*\"$1\"[[:space:]]*:[[:space:]]*\"\\([0-9a-f]\\{64\\}\\)\".*/\\1/p" "$manifest"
}

classify() {
  local f=$1
  if [ ! -f "$dst/$f" ]; then echo missing; return; fi
  local have want rec
  have=$(sha "$dst/$f"); want=$(sha "$src/$f"); rec=$(recorded "$f")
  if [ "$have" = "$want" ]; then echo in-sync
  elif [ -n "$rec" ] && [ "$have" != "$rec" ]; then echo hand-edited
  elif [ -z "$rec" ]; then echo hand-edited # installed without a manifest: unexplained content
  else echo drifted
  fi
}

for f in "${files[@]}"; do
  [ -f "$src/$f" ] || { echo "deploy.sh: source $src/$f missing" >&2; exit 2; }
done

if [ "$check" -eq 1 ]; then
  bad=0
  for f in "${files[@]}"; do
    s=$(classify "$f"); echo "$s $f"
    [ "$s" = in-sync ] || bad=1
  done
  exit "$bad"
fi

case "$here" in */polecats/*) echo "deploy.sh: refusing to deploy from a polecat worktree ($here)" >&2; exit 2;; esac
git -C "$here" rev-parse --verify -q origin/main >/dev/null || {
  echo "deploy.sh: no origin/main in $here to check HEAD against; fetch first" >&2; exit 2; }
git -C "$here" merge-base --is-ancestor HEAD origin/main || {
  echo "deploy.sh: HEAD $(git -C "$here" rev-parse --short HEAD) is not on origin/main; land it first" >&2; exit 2; }
if [ -n "$(git -C "$here" status --porcelain -- "$src")" ]; then
  echo "deploy.sh: uncommitted changes under $src; commit them first" >&2; exit 2
fi
commit=$(git -C "$here" rev-parse HEAD)

blocked=0
for f in "${files[@]}"; do
  if [ "$(classify "$f")" = hand-edited ] && [ "$force" -eq 0 ]; then
    echo "hand-edited $f (blocked; --force to overwrite)"; blocked=1
  fi
done
[ "$blocked" -eq 0 ] || exit 1

mkdir -p "$dst" || { echo "deploy.sh: cannot create $dst" >&2; exit 2; }
for f in "${files[@]}"; do
  s=$(classify "$f")
  if [ "$s" != in-sync ]; then
    if ! cp "$src/$f" "$dst/$f.tmp.$$" || ! mv "$dst/$f.tmp.$$" "$dst/$f"; then
      rm -f "$dst/$f.tmp.$$"
      echo "deploy.sh: copying $f failed; manifest not written" >&2; exit 2
    fi
  fi
  [ "$(sha "$dst/$f")" = "$(sha "$src/$f")" ] || { echo "deploy.sh: $f does not match source after copy" >&2; exit 2; }
  echo "$s -> deployed $f"
done
for f in "${files[@]}"; do case $f in *.sh) chmod +x "$dst/$f" || exit 2;; esac; done
{
  echo "{"
  echo "  \"source_commit\": \"$commit\","
  echo "  \"deployed_at\": \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\","
  echo "  \"files\": {"
  manifest_files
  echo "  }"
  echo "}"
} > "$manifest.tmp.$$" && mv "$manifest.tmp.$$" "$manifest"
echo "deployed $plugin @ ${commit:0:7} to $dst"
