#!/usr/bin/env bash
# Tests eval_compare.sh against a fake hm whose eval answers by the rerank
# provider in the config it is given. Nothing here needs a GPU, a key or a
# database.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*"; exit 1; }

mkdir -p "$tmp/bin"
cat > "$tmp/bin/hm" <<'FAKE'
#!/usr/bin/env bash
p=$(jq -r .rerank.provider "$HM_CONFIG")
echo "$p $*" >> "$FAKE_HM_LOG"
[ "$p" = "$FAKE_FAIL" ] && { echo "boom: $p" >&2; exit 2; }
cat "$FAKE_ANSWER_DIR/$p"
FAKE
chmod +x "$tmp/bin/hm"
mkdir -p "$tmp/answers"
printf '%s\n' '✓ recall=1.00  alpha' '✗ recall=0.00  beta' '✗ recall=0.00  gamma' '✓ recall=1.00  delta' \
  'mean recall@6 = 0.50 (n=4)' > "$tmp/answers/jev"
printf '%s\n' '✗ recall=0.00  alpha' '✓ recall=1.00  beta' '✗ recall=0.00  gamma' '✓ recall=1.00  delta' \
  'mean recall@6 = 0.50 (n=4)' > "$tmp/answers/llamacpp"
export FAKE_HM_LOG="$tmp/log" FAKE_ANSWER_DIR="$tmp/answers" HM_BIN="$tmp/bin/hm" FAKE_FAIL=none
export GOLDEN=golden.jsonl K=6
printf '%s\n' '{"database_url": "postgres://x/y", "rerank": {"provider": "stub"}}' > "$tmp/config.json"
export HM_CONFIG="$tmp/config.json"

out=$(bash "$here/eval_compare.sh" 2>&1) || fail "exit $? with both runs good: $out"
grep -q '^jev wins 1, loses 1, ties 2 of 4$' <<<"$out" || fail "no tally: $out"
grep -q '^win   jev 1.00  llamacpp 0.00  alpha$' <<<"$out" || fail "no win line: $out"
grep -q '^loss  jev 0.00  llamacpp 1.00  beta$' <<<"$out" || fail "no loss line: $out"
[ "$(grep -c '^mean recall@6 = 0.50 (n=4)$' <<<"$out")" = 2 ] || fail "want one recall line per run: $out"
grep -qx 'jev eval --golden golden.jsonl --k 6' "$tmp/log" || fail "jev run: $(cat "$tmp/log")"
grep -qx 'llamacpp eval --golden golden.jsonl --k 6' "$tmp/log" || fail "llamacpp run: $(cat "$tmp/log")"
[ "$(jq -r .database_url "$HM_CONFIG")" = postgres://x/y ] || fail "the user's config was changed"

# Cases pair by their text, not their line: a run that prints them in another
# order gives the same wins and losses.
mkdir -p "$tmp/reordered"
cp "$tmp/answers/jev" "$tmp/reordered/jev"
printf '%s\n' '✓ recall=1.00  delta' '✗ recall=0.00  gamma' '✓ recall=1.00  beta' '✗ recall=0.00  alpha' \
  'mean recall@6 = 0.50 (n=4)' > "$tmp/reordered/llamacpp"
out=$(FAKE_ANSWER_DIR=$tmp/reordered bash "$here/eval_compare.sh" 2>&1) || fail "reordered run failed: $out"
grep -q '^jev wins 1, loses 1, ties 2 of 4$' <<<"$out" || fail "reordered tally wrong: $out"
grep -q '^win   jev 1.00  llamacpp 0.00  alpha$' <<<"$out" || fail "reordered win wrong: $out"
grep -q '^loss  jev 0.00  llamacpp 1.00  beta$' <<<"$out" || fail "reordered loss wrong: $out"

# A case one run does not score is named, and the comparison fails rather than
# pairing the remaining lines up wrong.
mkdir -p "$tmp/short"
cp "$tmp/answers/jev" "$tmp/short/jev"
printf '%s\n' '✗ recall=0.00  alpha' '✓ recall=1.00  beta' '✓ recall=1.00  delta' \
  'mean recall@6 = 0.50 (n=3)' > "$tmp/short/llamacpp"
out=$(FAKE_ANSWER_DIR=$tmp/short bash "$here/eval_compare.sh" 2>&1); rc=$?
[ "$rc" = 1 ] || fail "a case missing from one run: exit $rc, want 1: $out"
grep -q 'llamacpp scores no "gamma"' <<<"$out" || fail "missing case named nowhere: $out"
grep -q '^jev wins' <<<"$out" && fail "tally printed for runs that do not agree: $out"

# Either run failing fails the target, and the other still runs.
for bad in jev llamacpp; do
  : > "$tmp/log"
  out=$(FAKE_FAIL=$bad bash "$here/eval_compare.sh" 2>&1); rc=$?
  [ "$rc" = 1 ] || fail "$bad failing: exit $rc, want 1: $out"
  grep -q "$bad run failed (exit 2)" <<<"$out" || fail "$bad failing named nowhere: $out"
  [ "$(grep -c . "$tmp/log")" = 2 ] || fail "$bad failing: want both runs attempted: $(cat "$tmp/log")"
done

echo "eval_compare_test: ok"
