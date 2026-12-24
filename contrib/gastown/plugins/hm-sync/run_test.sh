#!/usr/bin/env bash
# Tests run.sh against a fake hm that records argv and returns scripted
# exit codes.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
cat > "$tmp/bin/hm" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_HM_LOG"
case "$1" in
  status) echo '{"db":"ok","healthy":false}'; exit "${FAKE_STATUS_EXIT:-0}";;
  sync)   echo '{"embedded":1}'
          if [ -n "${HM_SUMMARY_FILE:-}" ] && [ "${FAKE_NO_SUMMARY:-0}" != "1" ]; then
            echo "hm-sync summary: changed=2 embedded=3 embed_failed=0 old=1 reused=1 pending=0" > "$HM_SUMMARY_FILE"
          fi
          exit "${FAKE_SYNC_EXIT:-0}";;
  *)      exit 99;;
esac
FAKE
chmod +x "$tmp/bin/hm"
export FAKE_HM_LOG="$tmp/log"
fail() { echo "FAIL: $*"; exit 1; }
export HM_PAUSE_FILE="$tmp/paused"
export HM_SYNC_STATE_DIR="$tmp/state" # not the script's own .state, which the deployed plugin uses
run() { : > "$FAKE_HM_LOG"; HM_BIN="$tmp/bin/hm" "$here/run.sh" >/dev/null 2>&1; }
run_out() { : > "$FAKE_HM_LOG"; HM_BIN="$tmp/bin/hm" "$here/run.sh" 2>&1; }
last_line() { printf '%s\n' "$1" | tail -n 1; }

# paused (services-down): no hm calls at all, exit 0
date > "$HM_PAUSE_FILE"
run; rc=$?
[ "$rc" -eq 0 ] || fail "paused run exit $rc"
[ -s "$FAKE_HM_LOG" ] && fail "paused run must not call hm, got: $(cat "$FAKE_HM_LOG")"
rm -f "$HM_PAUSE_FILE"

# healthy: sync then status, exit 0
run; rc=$?
[ "$rc" -eq 0 ] || fail "healthy run exit $rc"
[ "$(sed -n 1p "$FAKE_HM_LOG")" = "sync --json --budget 8m" ] && [ "$(sed -n 2p "$FAKE_HM_LOG")" = "status --json" ] || fail "want sync then status, got: $(cat "$FAKE_HM_LOG")"

# unhealthy/stale status must NOT stop the sync, nor fail the run
FAKE_STATUS_EXIT=1 run; rc=$?
[ "$rc" -eq 0 ] || fail "status exit 1 after a good sync must not fail the run (got $rc)"
grep -q '^sync --json --budget 8m' "$FAKE_HM_LOG" || fail "must sync even when status is unhealthy"

# sync failure propagates (Postgres down, embedder down, bd down everywhere)
FAKE_SYNC_EXIT=2 run; rc=$?
[ "$rc" -eq 2 ] || fail "sync exit 2 must propagate (got $rc)"
grep -q '^status --json' "$FAKE_HM_LOG" || fail "status must still be reported after a failed sync"

# never hm up
FAKE_SYNC_EXIT=2 FAKE_STATUS_EXIT=1 run
grep -q '^up' "$FAKE_HM_LOG" && fail "must never run hm up"

# two consecutive unhealthy statuses notify (exit 1); a healthy one clears it
rm -rf "$HM_SYNC_STATE_DIR"
FAKE_STATUS_EXIT=1 run; rc=$?
[ "$rc" -eq 0 ] || fail "first unhealthy status must not fail the run (got $rc)"
err=$(FAKE_STATUS_EXIT=1 HM_BIN="$tmp/bin/hm" "$here/run.sh" 2>&1 >/dev/null); rc=$?
[ "$rc" -eq 1 ] || fail "second consecutive unhealthy status must exit 1 (got $rc)"
case "$err" in *"two consecutive runs"*) ;; *) fail "second unhealthy run must say why, got: $err";; esac
run; rc=$?
[ "$rc" -eq 0 ] || fail "a healthy status must clear the marker (got $rc)"
FAKE_STATUS_EXIT=1 run; rc=$?
[ "$rc" -eq 0 ] || fail "marker cleared: this unhealthy run is a first (got $rc)"

# the summary file hm writes is printed as the last output line
summary_want="hm-sync summary: changed=2 embedded=3 embed_failed=0 old=1 reused=1 pending=0"
for sync_exit in 0 2; do
  out=$(FAKE_SYNC_EXIT=$sync_exit run_out); rc=$?
  [ "$rc" -eq "$sync_exit" ] || fail "sync exit $sync_exit run exit $rc"
  [ "$(last_line "$out")" = "$summary_want" ] || fail "sync exit $sync_exit last line: $(last_line "$out")"
done
install -d "$HM_SYNC_STATE_DIR" && touch "$HM_SYNC_STATE_DIR/status-unhealthy"
out=$(FAKE_STATUS_EXIT=1 run_out); rc=$?
[ "$rc" -eq 1 ] || fail "second unhealthy summary run exit $rc"
[ "$(last_line "$out")" = "$summary_want" ] || fail "second unhealthy last line: $(last_line "$out")"
case "$out" in *"two consecutive runs"*) ;; *) fail "second unhealthy run must say why: $out";; esac

# an older hm that writes nothing exits as before and never prints a stale line
echo "hm-sync summary: stale=1" > "$HM_SYNC_STATE_DIR/summary"
out=$(FAKE_NO_SUMMARY=1 run_out); rc=$?
[ "$rc" -eq 0 ] || fail "no-summary fake exit $rc"
case "$out" in *"hm-sync summary"*) fail "no-summary fake printed a summary: $out";; esac
[ -f "$HM_SYNC_STATE_DIR/summary" ] && fail "stale summary file must be removed before the sync"

# hm missing: exit 2
HM_BIN="$tmp/nope" "$here/run.sh" >/dev/null 2>&1; rc=$?
[ "$rc" -eq 2 ] || fail "missing hm must exit 2 (got $rc)"

echo "PASS run.sh"
