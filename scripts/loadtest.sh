#!/usr/bin/env bash
# loadtest.sh [concurrency] [rounds] [mode] — fire N concurrent `hm` calls, R
# rounds; print per-call wall times, then p50/p95 and exit-code counts. Run
# with no hm sync going (check: pgrep -f 'hm sync').
#
# mode (or LOADTEST_MODE) picks the call:
#   query    (default) — N golden queries from eval/golden.jsonl
#   context  — N landed changes: the diff of each of the most recent first-parent
#              merges on main, the way om feeds a change under review.
set -uo pipefail
N=${1:-12}; R=${2:-3}; MODE=${3:-${LOADTEST_MODE:-query}}; HM=${HM_BIN:-hm}
case $MODE in
  query|context) ;;
  *) echo "loadtest: mode is query or context, got '$MODE'" >&2; exit 2;;
esac
# What om sends hm is bounded by its history_man.max_chars; the same bound here
# keeps a landing's diff the size a reviewer's call would carry.
diff_cap=${LOADTEST_DIFF_MAX_CHARS:-12000}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT

# One input per call, in.1..in.N: a query for query mode, a diff for context
# mode (which reads its extra flags from args.1..).
if [ "$MODE" = query ]; then
  [ -f eval/golden.jsonl ] || { echo "loadtest: eval/golden.jsonl not found — run from the repository root" >&2; exit 1; }
  n=$(python3 - "$N" "$tmp" <<'EOF'
import json, sys
n, tmp = int(sys.argv[1]), sys.argv[2]
qs = [json.loads(l)["query"] for l in open("eval/golden.jsonl") if l.startswith('{"query"')]
for i, q in enumerate(qs[:n], 1): open("%s/in.%d" % (tmp, i), "w").write(q)
print(len(qs[:n]))
EOF
)
else
  repo=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "loadtest: context mode needs a git checkout" >&2; exit 1; }
  cd "$repo" || { echo "loadtest: cannot enter $repo" >&2; exit 1; }
  git log --first-parent --merges --format=%H -n "$N" main > "$tmp/shas" 2> "$tmp/git-err" || {
    echo "loadtest: git log main: $(cat "$tmp/git-err")" >&2; exit 1; }
  n=0
  while read -r sha; do
    [ -n "$sha" ] || continue
    i=$((n+1))
    git diff --no-color "$sha^1" "$sha" -- > "$tmp/raw" 2>/dev/null
    head -c "$diff_cap" "$tmp/raw" > "$tmp/in.$i"
    [ -s "$tmp/in.$i" ] || continue   # a landing with an empty diff measures nothing
    n=$i
    # The id and range the landing's own subject names, the shape hm's
    # beadIDRe matches: what a reviewer answering that landing would send.
    bead=$(git log -1 --format=%s "$sha" | grep -oE '[a-z]{2,10}-[a-z0-9]{1,8}' | head -1)
    : > "$tmp/args.$i"
    [ -n "$bead" ] && printf -- '--bead\n%s\n--range\n%s^1..%s\n' "$bead" "$sha" "$sha" > "$tmp/args.$i"
  done < "$tmp/shas"
  [ "$n" -gt 0 ] || { echo "loadtest: no first-parent merges on main — nothing to measure" >&2; exit 1; }
  [ "$n" -eq "$N" ] || echo "loadtest: main holds $n merges, measuring $n of $N" >&2
  echo "loadtest: context over $n landed changes, $R rounds" >&2
fi

fire() { # $1 round, $2 call; writes that call's timing to t.$1.$2
  local r=$1 i=$2 s e c
  s=$(python3 -c 'import time;print(time.time())')
  if [ "$MODE" = query ]; then
    HM_CALLER=loadtest "$HM" query --json "$(cat "$tmp/in.$i")" > "$tmp/out.$r.$i" 2>/dev/null
  else
    set -- "$HM" context --diff "$tmp/in.$i"
    while IFS= read -r a; do set -- "$@" "$a"; done < "$tmp/args.$i"
    HM_CALLER=loadtest "$@" --json > "$tmp/out.$r.$i" 2>/dev/null
  fi
  c=$?
  e=$(python3 -c 'import time;print(time.time())')
  echo "$c $(python3 -c "print(round($e-$s,3))")" > "$tmp/t.$r.$i"
}

for r in $(seq 1 "$R"); do
  i=0
  while [ "$i" -lt "$n" ]; do
    i=$((i+1)); fire "$r" "$i" &
  done
  wait
done
cat "$tmp"/t.* | python3 -c '
import sys
rows=[l.split() for l in sys.stdin]
ts=sorted(float(t) for _,t in rows)
codes={}
for c,_ in rows: codes[c]=codes.get(c,0)+1
p=lambda q: ts[min(len(ts)-1,int(q*len(ts)))]
print("calls %d  p50 %.2fs  p95 %.2fs  max %.2fs  exit codes %s" % (len(ts), p(0.5), p(0.95), ts[-1], codes))' || {
  echo "loadtest: no timing rows collected — nothing was measured" >&2; exit 1; }
# An answer is degraded when a hit that reached the reranker came back
# unscored, so where a context answer may also pin a ref — synthetic, never a
# rerank candidate — both flags must say false. Query answers never pin one,
# so there the marker alone counts, as it always has.
# grep exits 1 when nothing is degraded: that is the clean case, not a failure,
# so its status must not reach the script's (pipefail). Count via a file instead.
if [ "$MODE" = query ]; then
  grep -l '"reranked": false' "$tmp"/out.* 2>/dev/null > "$tmp/degraded" || true
else
  python3 - "$tmp" > "$tmp/degraded" <<'EOF'
import glob, json, sys
for f in sorted(glob.glob(sys.argv[1] + "/out.*")):
    try:
        hits = json.load(open(f)).get("hits") or []
    except ValueError:  # not an answer at all: the call failed
        continue
    if any(not h.get("reranked") and not h.get("synthetic") for h in hits):
        print(f)
EOF
fi
wc -l < "$tmp/degraded" | xargs echo "degraded answers:"
