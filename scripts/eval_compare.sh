#!/usr/bin/env bash
# eval_compare.sh — run `hm eval` twice over the golden file, once reranking with
# jev alone and once with llamacpp alone, and print both recall lines plus the
# cases where they differ. The weekly check that jev is still the better
# reranker.
#
#   HM_BIN=bin/hm GOLDEN=eval/golden.jsonl K=6 scripts/eval_compare.sh
#
# Each run reads the user's config (HM_CONFIG, else ~/.config/hm/config.json)
# with only its rerank block replaced, so the database and embedder stay the
# same. jev needs its key file (~/.config/gt/jev.env); the key is read by hm and
# never passes through here. Exit 0 when both runs finish, 1 when either fails,
# 2 on a usage or setup error.
set -uo pipefail
HM=${HM_BIN:-bin/hm}; GOLDEN=${GOLDEN:-eval/golden.jsonl}; K=${K:-6}
command -v jq >/dev/null || { echo "eval-compare: jq is required" >&2; exit 2; }
[ -x "$HM" ] || command -v "$HM" >/dev/null || { echo "eval-compare: $HM not found (make build)" >&2; exit 2; }

base=${HM_CONFIG:-$HOME/.config/hm/config.json}
[ -f "$base" ] || { base=$(mktemp); echo '{}' > "$base"; own_base=$base; }
tmp=$(mktemp -d); trap 'rm -rf "$tmp" ${own_base:+"$own_base"}' EXIT

# run NAME RERANK_JSON: the eval's stdout in $tmp/NAME.out, its status in $tmp/NAME.rc.
run() {
  jq --argjson r "$2" '.rerank = $r' "$base" > "$tmp/$1.json" || { echo "eval-compare: $base is not valid JSON" >&2; exit 2; }
  HM_CONFIG="$tmp/$1.json" "$HM" eval --golden "$GOLDEN" --k "$K" > "$tmp/$1.out" 2> "$tmp/$1.err"
  echo $? > "$tmp/$1.rc"
}
run jev '{"provider":"jev","model":"jev-1.13.0"}'
run llamacpp '{"provider":"llamacpp"}'

status=0
for name in jev llamacpp; do
  rc=$(cat "$tmp/$name.rc")
  if [ "$rc" != 0 ]; then
    echo "eval-compare: $name run failed (exit $rc):" >&2
    tail -n 5 "$tmp/$name.err" >&2
    status=1
  fi
done
[ "$status" = 0 ] || exit 1

for name in jev llamacpp; do
  echo "== $name"
  grep -Ev '^(✓|✗) recall=' "$tmp/$name.out"
done

# The per-case lines are "<mark> recall=<r>  <query>" (or "change <type>"), so
# the text after the recall is the case's identity. Pair the two runs on that
# text, not on line number: a run that prints its cases in another order, or
# drops one, must still pair the right cases and say what is missing.
grep -E '^(✓|✗) recall=' "$tmp/jev.out" > "$tmp/jev.cases"
grep -E '^(✓|✗) recall=' "$tmp/llamacpp.out" > "$tmp/llamacpp.cases"
echo "== per case (jev vs llamacpp)"
awk '
  function rec(l) { sub(/^[^ ]+ recall=/, "", l); return l + 0 }
  function txt(l) { sub(/^[^ ]+ recall=[0-9.]+  /, "", l); return l }
  # A repeated label is numbered in the order it appears, so duplicates still
  # pair one for one.
  NR == FNR { t = txt($0); seenj[t]++; k = t SUBSEP seenj[t]; a[k] = $0; o[n++] = k; next }
  { t = txt($0); seenl[t]++; k = t SUBSEP seenl[t]; b[k] = $0 }
  END {
    for (i = 0; i < n; i++) {
      k = o[i]
      if (!(k in b)) { printf "eval-compare: llamacpp scores no \"%s\"\n", txt(a[k]) > "/dev/stderr"; bad = 1 }
    }
    for (k in b) if (!(k in a)) { printf "eval-compare: jev scores no \"%s\"\n", txt(b[k]) > "/dev/stderr"; bad = 1 }
    if (bad) exit 1
    for (i = 0; i < n; i++) {
      k = o[i]; ra = rec(a[k]); rb = rec(b[k]); t = txt(a[k])
      if (ra > rb) { win++; printf "win   jev %.2f  llamacpp %.2f  %s\n", ra, rb, t }
      else if (ra < rb) { loss++; printf "loss  jev %.2f  llamacpp %.2f  %s\n", ra, rb, t }
      else tie++
    }
    printf "jev wins %d, loses %d, ties %d of %d\n", win, loss, tie, n
  }' "$tmp/jev.cases" "$tmp/llamacpp.cases" || exit 1
