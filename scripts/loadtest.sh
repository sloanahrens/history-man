#!/usr/bin/env bash
# loadtest.sh [concurrency] [rounds] — fire N concurrent `hm query` calls over
# golden queries, R rounds; print per-call wall times, then p50/p95 and
# exit-code counts. Run with no hm sync going (check: pgrep -f 'hm sync').
set -uo pipefail
N=${1:-12}; R=${2:-3}; HM=${HM_BIN:-hm}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
python3 - "$N" > "$tmp/q" <<'EOF'
import json, sys
n = int(sys.argv[1])
qs = [json.loads(l)["query"] for l in open("eval/golden.jsonl") if l.startswith('{"query"')]
for q in qs[:n]: print(q)
EOF
for r in $(seq 1 "$R"); do
  i=0
  while IFS= read -r q; do
    i=$((i+1))
    ( s=$(python3 -c 'import time;print(time.time())')
      HM_CALLER=loadtest "$HM" query --json "$q" > "$tmp/out.$r.$i" 2>/dev/null; c=$?
      e=$(python3 -c 'import time;print(time.time())')
      echo "$c $(python3 -c "print(round($e-$s,3))")" > "$tmp/t.$r.$i" ) &
  done < "$tmp/q"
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
# grep exits 1 when nothing is unreranked: that is the clean case, not a failure,
# so its status must not reach the script's (pipefail). Count via a file instead.
grep -l '"reranked": false' "$tmp"/out.* 2>/dev/null > "$tmp/degraded" || true
wc -l < "$tmp/degraded" | xargs echo "degraded answers:"
