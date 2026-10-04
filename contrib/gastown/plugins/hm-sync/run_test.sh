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
  sync)   echo '{"embedded":1}'; exit "${FAKE_SYNC_EXIT:-0}";;
  *)      exit 99;;
esac
FAKE
chmod +x "$tmp/bin/hm"
export FAKE_HM_LOG="$tmp/log"
fail() { echo "FAIL: $*"; exit 1; }
export HM_PAUSE_FILE="$tmp/paused"
export HM_SYNC_STATE_DIR="$tmp/state" # not the script's own .state, which the deployed plugin uses
run() { : > "$FAKE_HM_LOG"; HM_BIN="$tmp/bin/hm" "$here/run.sh" >/dev/null 2>&1; }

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

# hm missing: exit 2
HM_BIN="$tmp/nope" "$here/run.sh" >/dev/null 2>&1; rc=$?
[ "$rc" -eq 2 ] || fail "missing hm must exit 2 (got $rc)"

echo "PASS run.sh"
