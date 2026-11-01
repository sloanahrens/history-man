#!/usr/bin/env bash
# Tests loadtest.sh against a fake hm and a scratch repository: query mode over
# a fixture golden file, context mode over that repository's merges. Nothing
# here needs a GPU, Docker or a database.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*"; exit 1; }

# The fake hm records its argv and answers from a file named for the call's
# input (the query, or the diff's basename); FAKE_DEFAULT_ANSWER covers the
# rest. FAKE_HM_SLEEP is how long a call takes. With FAKE_RV_READY and
# FAKE_RV_GO set (two FIFOs the test holds open), a call announces itself on
# the ready FIFO and then blocks reading the go FIFO until the test releases
# it; it records that it was released in FAKE_RV_DIR/saw.<pid>. The read's -t
# is a deadline for a call that is never released, not a poll.
mkdir -p "$tmp/bin" "$tmp/answers"
cat > "$tmp/bin/hm" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_HM_LOG"
sleep "${FAKE_HM_SLEEP:-0}"
if [ -n "${FAKE_RV_READY:-}" ]; then
  echo x > "$FAKE_RV_READY"
  read -t 10 -r _ < "$FAKE_RV_GO" || exit 1
  echo released > "$FAKE_RV_DIR/saw.$$"
fi
if [ "$1" = context ]; then
  while [ $# -gt 0 ]; do
    case $1 in --diff) d=$2; cp "$2" "$FAKE_DIFF_DIR/$(basename "$2")";; esac
    shift
  done
  a="$FAKE_ANSWER_DIR/$(basename "$d")"
else
  for a in "$@"; do :; done   # the query is the last argument
  a="$FAKE_ANSWER_DIR/$a"
fi
[ -f "$a" ] && cat "$a" || cat "$FAKE_DEFAULT_ANSWER"
exit "${FAKE_HM_EXIT:-0}"
FAKE
chmod +x "$tmp/bin/hm"

export FAKE_HM_LOG="$tmp/log" FAKE_DIFF_DIR="$tmp/diffs" FAKE_ANSWER_DIR="$tmp/answers"
export FAKE_DEFAULT_ANSWER="$tmp/answers/default" HM_BIN="$tmp/bin/hm"

# A scratch repository: main, then three landings — the newest names a bead,
# the one under it carries a diff bigger than the cap the last test sets.
repo=$tmp/repo
mkdir -p "$repo/eval"
printf '%s\n' '{"query": "alpha"}' '{"query": "beta"}' > "$repo/eval/golden.jsonl"
cd "$repo" || fail "cd $repo"
git init -q .
git symbolic-ref HEAD refs/heads/main
git config user.email loadtest@example.com
git config user.name loadtest
git config commit.gpgsign false
echo base > base.txt; git add base.txt; git commit -qm "base"
git checkout -q -b one; echo one > one.txt; git add one.txt; git commit -qm "add one"
git checkout -q main; git merge -q --no-ff -m "land: pause the embedder onto main" one
git checkout -q -b two; for i in $(seq 1 40); do echo "line $i"; done > big.txt
git add big.txt; git commit -qm "add big"
git checkout -q main; git merge -q --no-ff -m "land: drop the unused slot onto main" two
git checkout -q -b three; echo three > three.txt; git add three.txt; git commit -qm "add three (hm-e2r)"
git checkout -q main
git merge -q --no-ff -m "land: polecat/furiosa/hm-e2r+muv1 (d8ce8f6e) onto main (9977ed3f)" three

run() { : > "$FAKE_HM_LOG"; rm -rf "$FAKE_DIFF_DIR"; mkdir -p "$FAKE_DIFF_DIR"
        bash "$here/loadtest.sh" "$@" > "$tmp/out" 2> "$tmp/err"; }

# Answers: in.1 came back unreranked (degraded), in.2 pinned a ref instead
# (synthetic, never a rerank candidate — not a degraded answer).
cat > "$FAKE_DEFAULT_ANSWER" <<'JSON'
{"query": {"text": "x"}, "hits": [{"rank": 1, "reranked": true, "synthetic": false}]}
JSON
cat > "$tmp/answers/in.1" <<'JSON'
{"query": {"text": "x"}, "hits": [{"rank": 1, "reranked": false, "synthetic": false}]}
JSON
cat > "$tmp/answers/in.2" <<'JSON'
{"query": {"text": "x"}, "hits": [{"rank": 1, "reranked": false, "synthetic": true}]}
JSON

# context mode: one diff per landing, distinct, and a real diff
run 2 1 context; rc=$?
[ "$rc" -eq 0 ] || fail "context run exit $rc: $(cat "$tmp/err")"
[ "$(grep -c '^context --diff ' "$FAKE_HM_LOG")" -eq 2 ] || fail "want 2 context calls, got: $(cat "$FAKE_HM_LOG")"
grep -qE -- '--diff .*/in\.1 --bead hm-e2r --range [0-9a-f]+\^1\.\.[0-9a-f]+ --json$' "$FAKE_HM_LOG" \
  || fail "a landing that names a bead must send its id and range: $(cat "$FAKE_HM_LOG")"
grep -qE -- '--diff .*/in\.2 --json$' "$FAKE_HM_LOG" || fail "a landing with no bead id sends no --bead"
[ "$(ls "$FAKE_DIFF_DIR" | wc -l | tr -d ' ')" -eq 2 ] || fail "each call must get its own diff"
for f in "$FAKE_DIFF_DIR"/*; do head -1 "$f" | grep -q '^diff --git' || fail "$f is not a diff"; done
grep -q '^calls 2 ' "$tmp/out" || fail "want a 2-call report, got: $(cat "$tmp/out")"
grep -q 'degraded answers: 1' "$tmp/out" || fail "a pinned ref is not a degraded answer: $(cat "$tmp/out")"

# the diff hm is handed is capped like om caps what it sends
LOADTEST_DIFF_MAX_CHARS=200 run 2 1 context
[ "$(wc -c < "$FAKE_DIFF_DIR/in.2" | tr -d ' ')" -eq 200 ] || fail "the cap must truncate a longer diff"
[ "$(wc -c < "$FAKE_DIFF_DIR/in.1" | tr -d ' ')" -lt 200 ] || fail "a short diff must be sent whole"

# LOADTEST_MODE=context selects the same mode without the third argument
LOADTEST_MODE=context run 2 1
grep -q '^context --diff ' "$FAKE_HM_LOG" || fail "LOADTEST_MODE=context must drive hm context"

# 3 calls must be in flight together, by construction and not by the clock:
# each call announces itself on a FIFO and blocks on a second one until the
# test has seen all three announcements and releases them. The test holds both
# FIFOs open read-write so no open blocks. A call that never arrives fails the
# test naming how many did; the 10 s read deadline is the margin for a loaded
# host and is spent only when a call is missing.
rv=$tmp/rendezvous; rm -rf "$rv"; mkdir -p "$rv"
mkfifo "$rv/ready" "$rv/go"
exec 7<> "$rv/ready" 8<> "$rv/go"
FAKE_RV_DIR=$rv FAKE_RV_READY=$rv/ready FAKE_RV_GO=$rv/go run 3 1 context &
runpid=$!
arrived=0
for _ in 1 2 3; do
  read -t 10 -r _ <&7 || break
  arrived=$((arrived + 1))
done
[ "$arrived" -eq 3 ] || { kill "$runpid" 2> /dev/null; fail "3 calls must run at once, but only $arrived arrived at the barrier"; }
printf 'x\nx\nx\n' >&8
wait "$runpid" || fail "the barrier run exited non-zero"
exec 7<&- 8<&-
released=0
for f in "$rv"/saw.*; do [ -e "$f" ] && released=$((released + 1)); done
[ "$released" -eq 3 ] || fail "3 calls must run at once: want 3 released calls, got $released"
grep -q '^calls 3 ' "$tmp/out" || fail "want a 3-call report, got: $(cat "$tmp/out")"

# query mode is unchanged: the golden queries, and a degraded answer counts
cat > "$tmp/answers/alpha" <<'JSON'
{"query": {"text": "alpha"}, "hits": [{"rank": 1, "reranked": false, "synthetic": false}]}
JSON
cat > "$tmp/answers/beta" <<'JSON'
{"query": {"text": "beta"}, "hits": [{"rank": 1, "reranked": true, "synthetic": false}]}
JSON
run 2 1; rc=$?
[ "$rc" -eq 0 ] || fail "query run exit $rc: $(cat "$tmp/err")"
grep -qx 'query --json alpha' "$FAKE_HM_LOG" || fail "want the golden queries, got: $(cat "$FAKE_HM_LOG")"
grep -qx 'query --json beta' "$FAKE_HM_LOG" || fail "want both golden queries, got: $(cat "$FAKE_HM_LOG")"
grep -q '^calls 2 ' "$tmp/out" || fail "want a 2-call report, got: $(cat "$tmp/out")"
grep -q 'degraded answers: 1' "$tmp/out" || fail "one of the two answers is degraded: $(cat "$tmp/out")"
[ "$(grep -c '^context ' "$FAKE_HM_LOG")" -eq 0 ] || fail "query mode must not call hm context"

# a golden file with no query in it measured nothing either: exit 1
empty=$tmp/empty; mkdir -p "$empty/eval"; : > "$empty/eval/golden.jsonl"
( cd "$empty" && run 2 1 ); rc=$?
[ "$rc" -eq 1 ] || fail "a query run that measured nothing must exit 1 (got $rc)"
grep -q 'no timing rows' "$tmp/err" || fail "must say nothing was measured, got: $(cat "$tmp/err")"

# a repository with no merge on main measured nothing: exit 1
plain=$tmp/plain; mkdir -p "$plain"; ( cd "$plain" || exit 1
  git init -q .; git symbolic-ref HEAD refs/heads/main
  git config user.email loadtest@example.com; git config user.name loadtest
  echo x > x.txt; git add x.txt; git commit -qm base )
( cd "$plain" && run 2 1 context ); rc=$?
[ "$rc" -eq 1 ] || fail "a run that measured nothing must exit 1 (got $rc)"
grep -q 'nothing to measure' "$tmp/err" || fail "must say nothing was measured, got: $(cat "$tmp/err")"

# a mode that is neither measures nothing either, and says so
run 2 1 bogus; rc=$?
[ "$rc" -eq 2 ] || fail "an unknown mode must exit 2 (got $rc)"
grep -q 'mode is query or context' "$tmp/err" || fail "must name the modes, got: $(cat "$tmp/err")"

echo "PASS loadtest.sh"
